package modelproviders

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/events"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

// refuseWrites makes the named kinds of write to a table fail (ops is a
// trigger event list such as "UPDATE" or "INSERT OR DELETE") while reads keep
// working. when, if given, narrows it to rows matching a trigger WHEN clause.
func refuseWrites(t *testing.T, pool *pgxpool.Pool, table, ops, when string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE OR REPLACE FUNCTION refuse_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'write refused by test'; END $$`); err != nil {
		t.Fatalf("create trigger function: %v", err)
	}
	clause := ""
	if when != "" {
		clause = "WHEN (" + when + ")"
	}
	stmt := fmt.Sprintf(`CREATE TRIGGER refuse_writes BEFORE %s ON %s FOR EACH ROW %s EXECUTE FUNCTION refuse_write()`, ops, table, clause)
	if _, err := pool.Exec(ctx, stmt); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
}

func dropTable(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "DROP TABLE "+table+" CASCADE"); err != nil {
		t.Fatalf("drop %s: %v", table, err)
	}
}

func assertNoEvent(t *testing.T, ch <-chan events.Event) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Errorf("a failed call published %+v", ev)
	default:
	}
}

func TestQueries_CancelledRequestIsInternal(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", nil)
	ctx, cancel := context.WithCancel(ctxAs(user))
	cancel()

	calls := map[string]func() error{
		"ListUserModelProviders": func() error {
			_, err := svc.ListUserModelProviders(ctx, connect.NewRequest(&psmithv1.ListUserModelProvidersRequest{}))
			return err
		},
		"GetUserModelProvider": func() error {
			_, err := svc.GetUserModelProvider(ctx, connect.NewRequest(&psmithv1.GetUserModelProviderRequest{Id: prov.ID.String()}))
			return err
		},
		"ListAllUserModels": func() error {
			_, err := svc.ListAllUserModels(ctx, connect.NewRequest(&psmithv1.ListAllUserModelsRequest{}))
			return err
		},
		"ListProviderCosts": func() error {
			_, err := svc.ListProviderCosts(ctx, connect.NewRequest(&psmithv1.ListProviderCostsRequest{}))
			return err
		},
	}
	for name, call := range calls {
		if err := call(); connect.CodeOf(err) != connect.CodeInternal {
			t.Errorf("%s: err = %v, want Internal", name, err)
		}
	}
}

// With the provider row readable and the model table gone, every model RPC
// must say Internal: NotFound here would tell a client its models are gone.
func TestModelRPCs_ModelStoreFailureIsInternal(t *testing.T) {
	t.Parallel()
	svc, q, cat, pool := newStubService(t)
	cat.models = []modelmeta.Model{{ID: "m1", DisplayName: "M1"}}
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "store-down", []providers.Model{{ID: "m1"}}, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", []byte(`{"catalog_provider_id":"acme"}`))
	id := prov.ID.String()
	ctx := ctxAs(user)
	dropTable(t, pool, "user_models")

	calls := map[string]func() error{
		"GetUserModelProvider": func() error {
			_, err := svc.GetUserModelProvider(ctx, connect.NewRequest(&psmithv1.GetUserModelProviderRequest{Id: id}))
			return err
		},
		"DiscoverModels": func() error {
			_, err := svc.DiscoverModels(ctx, connect.NewRequest(&psmithv1.DiscoverModelsRequest{UserModelProviderId: id}))
			return err
		},
		"EnableModels": func() error {
			_, err := svc.EnableModels(ctx, connect.NewRequest(&psmithv1.EnableModelsRequest{UserModelProviderId: id, ModelIds: []string{"m1"}}))
			return err
		},
		"DisableModels": func() error {
			_, err := svc.DisableModels(ctx, connect.NewRequest(&psmithv1.DisableModelsRequest{UserModelProviderId: id, ModelIds: []string{"m1"}}))
			return err
		},
		"ListUserModels": func() error {
			_, err := svc.ListUserModels(ctx, connect.NewRequest(&psmithv1.ListUserModelsRequest{UserModelProviderId: id}))
			return err
		},
		"ListAllUserModels": func() error {
			_, err := svc.ListAllUserModels(ctx, connect.NewRequest(&psmithv1.ListAllUserModelsRequest{}))
			return err
		},
		"ToggleUserModelFavorite": func() error {
			_, err := svc.ToggleUserModelFavorite(ctx, connect.NewRequest(&psmithv1.ToggleUserModelFavoriteRequest{UserModelProviderId: id, ModelId: "m1", Favorite: true}))
			return err
		},
		"UpdateUserModel": func() error {
			_, err := svc.UpdateUserModel(ctx, connect.NewRequest(&psmithv1.UpdateUserModelRequest{UserModelProviderId: id, ModelId: "m1", DisplayName: ptr("x")}))
			return err
		},
		"RefreshUserModelMetadata": func() error {
			_, err := svc.RefreshUserModelMetadata(ctx, connect.NewRequest(&psmithv1.RefreshUserModelMetadataRequest{UserModelProviderId: id, ModelId: "m1"}))
			return err
		},
		"AddManualModel": func() error {
			_, err := svc.AddManualModel(ctx, connect.NewRequest(&psmithv1.AddManualModelRequest{UserModelProviderId: id, ModelId: "m1", DisplayName: "M1"}))
			return err
		},
	}
	for name, call := range calls {
		if err := call(); connect.CodeOf(err) != connect.CodeInternal {
			t.Errorf("%s: err = %v, want Internal", name, err)
		}
	}
}

func TestUpdateUserModelProvider_FailedWriteChangesNothing(t *testing.T) {
	t.Parallel()
	svc, q, _, pool := newStubService(t)
	bus := events.New(nil)
	svc = svc.WithBus(bus)
	user := mustUser(t, q, "alice", false)
	ch, cancel := bus.Subscribe(user.ID)
	defer cancel()
	prov := makeProvider(t, q, user.ID, "fake", "main", []byte(`{"api_key":"sk-1"}`))
	refuseWrites(t, pool, "user_model_providers", "UPDATE", "")

	patches := map[string]*psmithv1.UpdateUserModelProviderRequest{
		"label":            {Id: prov.ID.String(), Label: ptr("renamed")},
		"config":           {Id: prov.ID.String(), Config: []byte(`{"api_key":"sk-2"}`)},
		"default settings": {Id: prov.ID.String(), DefaultSettings: &psmithv1.CallSettings{Temperature: ptr(0.3)}},
	}
	for name, patch := range patches {
		_, err := svc.UpdateUserModelProvider(ctxAs(user), connect.NewRequest(patch))
		if connect.CodeOf(err) != connect.CodeInternal {
			t.Errorf("%s: err = %v, want Internal", name, err)
		}
	}
	row := storedProvider(t, q, prov.ID)
	if row.Label != "main" || string(row.ConfigEncrypted) != `{"api_key":"sk-1"}` || len(row.DefaultSettings) != 0 {
		t.Errorf("row changed: label %q, config %s, settings %s", row.Label, row.ConfigEncrypted, row.DefaultSettings)
	}
	assertNoEvent(t, ch)
}

func TestDeleteUserModelProvider_FailedDeleteKeepsTheRowAndStaysQuiet(t *testing.T) {
	t.Parallel()
	svc, q, _, pool := newStubService(t)
	bus := events.New(nil)
	svc = svc.WithBus(bus)
	user := mustUser(t, q, "alice", false)
	ch, cancel := bus.Subscribe(user.ID)
	defer cancel()
	prov := makeProvider(t, q, user.ID, "fake", "main", nil)
	refuseWrites(t, pool, "user_model_providers", "DELETE", "")

	_, err := svc.DeleteUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.DeleteUserModelProviderRequest{Id: prov.ID.String()}))
	assertCode(t, err, connect.CodeInternal)
	storedProvider(t, q, prov.ID)
	assertNoEvent(t, ch)
}

// Recording what a discovery or a connection test found is bookkeeping for
// the settings screen. Losing it must not lose the answer.
func TestProviderBookkeepingFailureDoesNotFailTheCall(t *testing.T) {
	t.Parallel()
	svc, q, _, pool := newStubService(t)
	user := mustUser(t, q, "alice", false)
	typeName := registerStatelessFakeDriver(t, "bookkeeping", []providers.Model{{ID: "m1"}, {ID: "m2"}}, nil, nil, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", nil)
	refuseWrites(t, pool, "user_model_providers", "UPDATE", "")

	disc, err := svc.DiscoverModels(ctxAs(user), connect.NewRequest(&psmithv1.DiscoverModelsRequest{UserModelProviderId: prov.ID.String()}))
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(disc.Msg.Models) != 2 {
		t.Errorf("models = %+v", disc.Msg.Models)
	}
	tested, err := svc.TestUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.TestUserModelProviderRequest{UserModelProviderId: prov.ID.String()}))
	if err != nil {
		t.Fatalf("TestUserModelProvider: %v", err)
	}
	if !tested.Msg.Ok || tested.Msg.ModelCount != 2 {
		t.Errorf("test = %+v", tested.Msg)
	}
	row := storedProvider(t, q, prov.ID)
	if len(row.LastDiscoveredModelIds) != 0 || row.LastTestAt != nil {
		t.Errorf("the refused writes landed anyway: %v, %v", row.LastDiscoveredModelIds, row.LastTestAt)
	}
}

func TestModelRPCs_RefusedInsertIsInternal(t *testing.T) {
	t.Parallel()
	svc, q, cat, pool := newStubService(t)
	cat.models = []modelmeta.Model{{ID: "existing", DisplayName: "From Catalog"}}
	bus := events.New(nil)
	svc = svc.WithBus(bus)
	user := mustUser(t, q, "alice", false)
	ch, cancel := bus.Subscribe(user.ID)
	defer cancel()
	typeName := registerFakeDriver(t, "insert-refused", []providers.Model{{ID: "from-driver", DisplayName: "D"}}, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", []byte(`{"catalog_provider_id":"acme"}`))
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "existing", DisplayName: "Hand Edited"})
	id := prov.ID.String()
	ctx := ctxAs(user)
	// An upsert is an INSERT first, so this refuses updates made through it too.
	refuseWrites(t, pool, "user_models", "INSERT", "")

	calls := map[string]func() error{
		"EnableModels": func() error {
			_, err := svc.EnableModels(ctx, connect.NewRequest(&psmithv1.EnableModelsRequest{UserModelProviderId: id, ModelIds: []string{"from-driver"}}))
			return err
		},
		"AddManualModel": func() error {
			_, err := svc.AddManualModel(ctx, connect.NewRequest(&psmithv1.AddManualModelRequest{UserModelProviderId: id, ModelId: "manual", DisplayName: "Manual"}))
			return err
		},
		"UpdateUserModel": func() error {
			_, err := svc.UpdateUserModel(ctx, connect.NewRequest(&psmithv1.UpdateUserModelRequest{UserModelProviderId: id, ModelId: "existing", DisplayName: ptr("Renamed")}))
			return err
		},
		"RefreshUserModelMetadata": func() error {
			_, err := svc.RefreshUserModelMetadata(ctx, connect.NewRequest(&psmithv1.RefreshUserModelMetadataRequest{UserModelProviderId: id, ModelId: "existing"}))
			return err
		},
	}
	for name, call := range calls {
		if err := call(); connect.CodeOf(err) != connect.CodeInternal {
			t.Errorf("%s: err = %v, want Internal", name, err)
		}
	}
	rows, _ := q.ListUserModelsByProvider(context.Background(), prov.ID)
	if len(rows) != 1 || rows[0].DisplayName != "Hand Edited" {
		t.Errorf("models = %+v, want the seeded row untouched", rows)
	}
	assertNoEvent(t, ch)
}

func TestModelRPCs_RefusedUpdateIsInternal(t *testing.T) {
	t.Parallel()
	svc, q, _, pool := newStubService(t)
	bus := events.New(nil)
	svc = svc.WithBus(bus)
	user := mustUser(t, q, "alice", false)
	ch, cancel := bus.Subscribe(user.ID)
	defer cancel()
	typeName := registerProbingDriver(t, "update-refused", &probingDriver{})
	prov := makeProvider(t, q, user.ID, typeName, "main", nil)
	seedProbeModel(t, q, prov.ID, modelmeta.Capabilities{})
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "manual-on", MetadataSource: string(modelmeta.SourceManual)})
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "manual-off", MetadataSource: string(modelmeta.SourceManual)})
	if _, err := q.SetUserModelEnabled(context.Background(), store.SetUserModelEnabledParams{UserModelProviderID: prov.ID, ModelID: "manual-off", Enabled: false}); err != nil {
		t.Fatalf("SetUserModelEnabled: %v", err)
	}
	id := prov.ID.String()
	ctx := ctxAs(user)
	refuseWrites(t, pool, "user_models", "UPDATE", "")

	calls := map[string]func() error{
		"EnableModels on a switched-off manual model": func() error {
			_, err := svc.EnableModels(ctx, connect.NewRequest(&psmithv1.EnableModelsRequest{UserModelProviderId: id, ModelIds: []string{"manual-off"}}))
			return err
		},
		"DisableModels on a manual model": func() error {
			_, err := svc.DisableModels(ctx, connect.NewRequest(&psmithv1.DisableModelsRequest{UserModelProviderId: id, ModelIds: []string{"manual-on"}}))
			return err
		},
		"ToggleUserModelFavorite": func() error {
			_, err := svc.ToggleUserModelFavorite(ctx, connect.NewRequest(&psmithv1.ToggleUserModelFavoriteRequest{UserModelProviderId: id, ModelId: "manual-on", Favorite: true}))
			return err
		},
		"ProbeUserModel with apply": func() error {
			_, err := svc.ProbeUserModel(ctx, connect.NewRequest(&psmithv1.ProbeUserModelRequest{UserModelProviderId: id, ModelId: "probe-me", Apply: true}))
			return err
		},
	}
	for name, call := range calls {
		if err := call(); connect.CodeOf(err) != connect.CodeInternal {
			t.Errorf("%s: err = %v, want Internal", name, err)
		}
	}
	if m := storedModel(t, q, prov.ID, "manual-off"); m.Enabled {
		t.Error("manual-off was switched on")
	}
	if m := storedModel(t, q, prov.ID, "manual-on"); !m.Enabled || m.Favorite {
		t.Errorf("manual-on = enabled %v favorite %v, want it untouched", m.Enabled, m.Favorite)
	}
	var caps modelmeta.Capabilities
	_ = json.Unmarshal(storedModel(t, q, prov.ID, "probe-me").Capabilities, &caps)
	if caps != (modelmeta.Capabilities{}) {
		t.Errorf("probe-me capabilities = %+v, want none", caps)
	}
	assertNoEvent(t, ch)
}

func TestDisableModels_RefusedDeleteKeepsTheModel(t *testing.T) {
	t.Parallel()
	svc, q, _, pool := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", nil)
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "m1"})
	refuseWrites(t, pool, "user_models", "DELETE", "")

	_, err := svc.DisableModels(ctxAs(user), connect.NewRequest(&psmithv1.DisableModelsRequest{
		UserModelProviderId: prov.ID.String(), ModelIds: []string{"m1"},
	}))
	assertCode(t, err, connect.CodeInternal)
	if !storedModel(t, q, prov.ID, "m1").Enabled {
		t.Error("the model is no longer enabled")
	}
}

func TestUpdateUserModel_RefusedCostWarningWriteIsInternal(t *testing.T) {
	t.Parallel()
	svc, q, _, pool := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", nil)
	seedModelForCostWarning(t, q, prov.ID)
	refuseWrites(t, pool, "user_models", "UPDATE", "NEW.cost_warning_usd IS DISTINCT FROM OLD.cost_warning_usd")

	_, err := svc.UpdateUserModel(ctxAs(user), connect.NewRequest(&psmithv1.UpdateUserModelRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "m1", CostWarningUsd: ptr(2.5),
	}))
	assertCode(t, err, connect.CodeInternal)
	if got := storedModel(t, q, prov.ID, "m1").CostWarningUsd; got != nil {
		t.Errorf("cost_warning_usd = %v, want it unset", *got)
	}
}
