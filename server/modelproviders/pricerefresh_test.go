package modelproviders

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/store"
)

// setCatalogPrices replaces the offline catalog with one provider's models at
// the given prices. A model with a nil price has none in the catalog.
func setCatalogPrices(cat *modelmeta.LiveCatalog, providerID string, prices map[string]*modelmeta.Pricing) {
	now := time.Now().UTC()
	var models []modelmeta.ModelSnapshot
	for id, p := range prices {
		models = append(models, modelmeta.ModelSnapshot{
			Model: modelmeta.Model{
				ProviderID: providerID, ID: id, DisplayName: "Model " + id,
				ContextWindow: 200_000, Modalities: []string{"text"}, Pricing: p, FetchedAt: now,
			},
			RawJSON: []byte(`{}`),
		})
	}
	cat.LoadSnapshot(modelmeta.Snapshot{
		FetchedAt: now,
		Providers: []modelmeta.ProviderSnapshot{{
			Provider: modelmeta.Provider{ID: providerID, Name: providerID, FetchedAt: now},
			RawJSON:  []byte(`{}`),
			Models:   models,
		}},
	})
}

type priceRig struct {
	svc  *Service
	q    *store.Queries
	cat  *modelmeta.LiveCatalog
	pool *pgxpool.Pool
	user store.User
	prov store.UserModelProvider
	r    *PriceRefresher
}

// newPriceRig enables "sonnet" at $3 in and $15 out on a catalog-backed
// provider and returns a refresher over it.
func newPriceRig(t *testing.T) *priceRig {
	t.Helper()
	svc, q, cat, pool := newTestService(t)
	user := mustUser(t, q, "alice", false)
	setCatalogPrices(cat, "anthropic", map[string]*modelmeta.Pricing{
		"sonnet": {InputPerMillion: 3, OutputPerMillion: 15, CacheReadPerMillion: 0.3, CacheWritePerMillion: 3.75},
	})
	prov := makeProvider(t, q, user.ID, "openai-compatible", "main", []byte(`{"catalog_provider_id":"anthropic"}`))
	rig := &priceRig{svc: svc, q: q, cat: cat, pool: pool, user: user, prov: prov, r: svc.NewPriceRefresher(pool, time.Hour)}
	rig.enable(t, user, prov, "sonnet")
	return rig
}

func (rig *priceRig) enable(t *testing.T, user store.User, prov store.UserModelProvider, ids ...string) {
	t.Helper()
	if _, err := rig.svc.EnableModels(ctxAs(user), connect.NewRequest(&psmithv1.EnableModelsRequest{
		UserModelProviderId: prov.ID.String(), ModelIds: ids,
	})); err != nil {
		t.Fatalf("EnableModels: %v", err)
	}
}

func (rig *priceRig) row(t *testing.T, modelID string) store.UserModel {
	t.Helper()
	m, err := rig.q.GetUserModel(context.Background(), store.GetUserModelParams{UserModelProviderID: rig.prov.ID, ModelID: modelID})
	if err != nil {
		t.Fatalf("GetUserModel: %v", err)
	}
	return m
}

func (rig *priceRig) changes(t *testing.T, userID uuid.UUID) []store.ModelPriceChange {
	t.Helper()
	out, err := rig.q.ListOpenModelPriceChanges(context.Background(), userID)
	if err != nil {
		t.Fatalf("ListOpenModelPriceChanges: %v", err)
	}
	return out
}

func (rig *priceRig) run(t *testing.T) PriceRefreshResult {
	t.Helper()
	res, err := rig.r.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	return res
}

func f(v *float64) float64 {
	if v == nil {
		return -1
	}
	return *v
}

func TestPriceRefresh_UnchangedPricesWriteNothing(t *testing.T) {
	t.Parallel()
	rig := newPriceRig(t)
	before := rig.row(t, "sonnet")
	res := rig.run(t)
	if res.Checked != 1 || res.Changed != 0 {
		t.Errorf("result = %+v, want one checked and none changed", res)
	}
	if after := rig.row(t, "sonnet"); !after.MetadataSnapshotAt.Equal(before.MetadataSnapshotAt) {
		t.Error("an unchanged price rewrote the row")
	}
	if n := len(rig.changes(t, rig.user.ID)); n != 0 {
		t.Errorf("%d notes for no change", n)
	}
}

func TestPriceRefresh_AChangedPriceIsWrittenAndRecorded(t *testing.T) {
	t.Parallel()
	rig := newPriceRig(t)
	setCatalogPrices(rig.cat, "anthropic", map[string]*modelmeta.Pricing{
		"sonnet": {InputPerMillion: 2.5, OutputPerMillion: 12, CacheReadPerMillion: 0.3, CacheWritePerMillion: 3.75},
	})
	res := rig.run(t)
	if res.Changed != 1 {
		t.Fatalf("result = %+v, want one changed", res)
	}
	row := rig.row(t, "sonnet")
	if f(row.InputPricePerMillion) != 2.5 || f(row.OutputPricePerMillion) != 12 || f(row.CacheReadPerMillion) != 0.3 {
		t.Errorf("row prices = %v/%v/%v", f(row.InputPricePerMillion), f(row.OutputPricePerMillion), f(row.CacheReadPerMillion))
	}
	notes := rig.changes(t, rig.user.ID)
	if len(notes) != 1 {
		t.Fatalf("want one note, got %d", len(notes))
	}
	n := notes[0]
	if n.ModelID != "sonnet" || n.UserModelProviderID != rig.prov.ID || n.DisplayName != row.DisplayName ||
		f(n.OldInputPerMillion) != 3 || f(n.NewInputPerMillion) != 2.5 ||
		f(n.OldOutputPerMillion) != 15 || f(n.NewOutputPerMillion) != 12 ||
		f(n.OldCacheReadPerMillion) != 0.3 || f(n.NewCacheReadPerMillion) != 0.3 {
		t.Errorf("note = %+v", n)
	}
	// Running again with nothing new changes nothing and adds no note.
	if res := rig.run(t); res.Changed != 0 || len(rig.changes(t, rig.user.ID)) != 1 {
		t.Errorf("second run: %+v, notes %d", res, len(rig.changes(t, rig.user.ID)))
	}
}

func TestPriceRefresh_ASecondChangeKeepsTheFirstOldPrice(t *testing.T) {
	t.Parallel()
	rig := newPriceRig(t)
	price := func(in float64) {
		setCatalogPrices(rig.cat, "anthropic", map[string]*modelmeta.Pricing{
			"sonnet": {InputPerMillion: in, OutputPerMillion: 15, CacheReadPerMillion: 0.3, CacheWritePerMillion: 3.75},
		})
	}
	price(2.5)
	rig.run(t)
	price(2)
	rig.run(t)
	notes := rig.changes(t, rig.user.ID)
	if len(notes) != 1 || f(notes[0].OldInputPerMillion) != 3 || f(notes[0].NewInputPerMillion) != 2 {
		t.Fatalf("notes = %+v, want one from 3 to 2", notes)
	}
	// Back where it started: there is nothing left to tell.
	price(3)
	rig.run(t)
	if n := len(rig.changes(t, rig.user.ID)); n != 0 {
		t.Errorf("a price back at its start left %d notes", n)
	}
	if got := f(rig.row(t, "sonnet").InputPricePerMillion); got != 3 {
		t.Errorf("row input price = %v, want 3", got)
	}
}

func TestPriceRefresh_ADismissedChangeIsFollowedByANewNote(t *testing.T) {
	t.Parallel()
	rig := newPriceRig(t)
	price := func(in float64) {
		setCatalogPrices(rig.cat, "anthropic", map[string]*modelmeta.Pricing{
			"sonnet": {InputPerMillion: in, OutputPerMillion: 15, CacheReadPerMillion: 0.3, CacheWritePerMillion: 3.75},
		})
	}
	price(2.5)
	rig.run(t)
	first := rig.changes(t, rig.user.ID)[0]
	if n, err := rig.q.DismissModelPriceChange(context.Background(), store.DismissModelPriceChangeParams{ID: first.ID, UserID: rig.user.ID}); err != nil || n != 1 {
		t.Fatalf("dismiss: %d %v", n, err)
	}
	price(2)
	rig.run(t)
	notes := rig.changes(t, rig.user.ID)
	if len(notes) != 1 || notes[0].ID == first.ID || f(notes[0].OldInputPerMillion) != 2.5 || f(notes[0].NewInputPerMillion) != 2 {
		t.Errorf("notes after a dismissed one = %+v, want a new one from 2.5 to 2", notes)
	}
}

// What the refresher leaves alone: a price set by hand, a hand-added model, a
// model the driver discovered, a disabled model, a model the catalog has no
// price for, and one it no longer lists.
func TestPriceRefresh_RowsItLeavesAlone(t *testing.T) {
	t.Parallel()
	rig := newPriceRig(t)
	ctx := context.Background()
	three := ptr(3.0)
	for _, m := range []struct{ id, source string }{{"manual-one", "manual"}, {"driver-one", "driver"}, {"off-one", "catalog"}, {"gone-one", "catalog"}, {"unpriced-one", "catalog"}, {"edited-one", "catalog"}} {
		seedModel(t, rig.q, store.UpsertUserModelParams{
			UserModelProviderID: rig.prov.ID, ModelID: m.id, DisplayName: m.id,
			InputPricePerMillion: three, OutputPricePerMillion: three,
			MetadataSource: m.source, MetadataSnapshotAt: time.Now().UTC(),
		})
	}
	if _, err := rig.q.SetUserModelEnabled(ctx, store.SetUserModelEnabledParams{UserModelProviderID: rig.prov.ID, ModelID: "off-one", Enabled: false}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	// The edit goes through the RPC, which is what stamps the row.
	if _, err := rig.svc.UpdateUserModel(ctxAs(rig.user), connect.NewRequest(&psmithv1.UpdateUserModelRequest{
		UserModelProviderId: rig.prov.ID.String(), ModelId: "edited-one",
		Pricing: &psmithv1.ModelPricing{InputPerMillionTokens: ptr(7.0), OutputPerMillionTokens: ptr(9.0)},
	})); err != nil {
		t.Fatalf("UpdateUserModel: %v", err)
	}
	nine := &modelmeta.Pricing{InputPerMillion: 99, OutputPerMillion: 99}
	setCatalogPrices(rig.cat, "anthropic", map[string]*modelmeta.Pricing{
		"sonnet":     {InputPerMillion: 3, OutputPerMillion: 15, CacheReadPerMillion: 0.3, CacheWritePerMillion: 3.75},
		"manual-one": nine, "driver-one": nine, "off-one": nine, "edited-one": nine,
		"unpriced-one": nil,
	})
	res := rig.run(t)
	if res.Changed != 0 {
		t.Errorf("result = %+v, want nothing changed", res)
	}
	for id, want := range map[string]float64{"manual-one": 3, "driver-one": 3, "off-one": 3, "gone-one": 3, "unpriced-one": 3, "edited-one": 7} {
		if got := f(rig.row(t, id).InputPricePerMillion); got != want {
			t.Errorf("%s input price = %v, want %v", id, got, want)
		}
	}
	if n := len(rig.changes(t, rig.user.ID)); n != 0 {
		t.Errorf("%d notes for rows that were left alone", n)
	}
}

// "Refresh from catalog" on the model's page takes the catalog's price and
// puts the row back under the refresher. A rename doesn't take it out.
func TestPriceRefresh_TheEditedStampFollowsThePrice(t *testing.T) {
	t.Parallel()
	rig := newPriceRig(t)
	ctx := ctxAs(rig.user)
	if _, err := rig.svc.UpdateUserModel(ctx, connect.NewRequest(&psmithv1.UpdateUserModelRequest{
		UserModelProviderId: rig.prov.ID.String(), ModelId: "sonnet", DisplayName: ptr("My Sonnet"),
	})); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if rig.row(t, "sonnet").PricingEditedAt != nil {
		t.Fatal("a rename stamped the price as edited")
	}
	if _, err := rig.svc.UpdateUserModel(ctx, connect.NewRequest(&psmithv1.UpdateUserModelRequest{
		UserModelProviderId: rig.prov.ID.String(), ModelId: "sonnet",
		Pricing: &psmithv1.ModelPricing{InputPerMillionTokens: ptr(1.0), OutputPerMillionTokens: ptr(15.0)},
	})); err != nil {
		t.Fatalf("price edit: %v", err)
	}
	if rig.row(t, "sonnet").PricingEditedAt == nil {
		t.Fatal("a price edit didn't stamp the row")
	}
	if _, err := rig.svc.RefreshUserModelMetadata(ctx, connect.NewRequest(&psmithv1.RefreshUserModelMetadataRequest{
		UserModelProviderId: rig.prov.ID.String(), ModelId: "sonnet",
	})); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	row := rig.row(t, "sonnet")
	if row.PricingEditedAt != nil || f(row.InputPricePerMillion) != 3 {
		t.Errorf("after Refresh from catalog: stamp %v, input %v; want cleared and 3", row.PricingEditedAt, f(row.InputPricePerMillion))
	}
}

func TestPriceRefresh_EachUsersChangesAreTheirOwn(t *testing.T) {
	t.Parallel()
	rig := newPriceRig(t)
	bob := mustUser(t, rig.q, "bob", false)
	bobProv := makeProvider(t, rig.q, bob.ID, "openai-compatible", "bobs", []byte(`{"catalog_provider_id":"anthropic"}`))
	rig.enable(t, bob, bobProv, "sonnet")
	setCatalogPrices(rig.cat, "anthropic", map[string]*modelmeta.Pricing{
		"sonnet": {InputPerMillion: 2, OutputPerMillion: 15, CacheReadPerMillion: 0.3, CacheWritePerMillion: 3.75},
	})
	if res := rig.run(t); res.Changed != 2 {
		t.Fatalf("result = %+v, want both users' rows changed", res)
	}
	mine, theirs := rig.changes(t, rig.user.ID), rig.changes(t, bob.ID)
	if len(mine) != 1 || len(theirs) != 1 || mine[0].UserModelProviderID != rig.prov.ID || theirs[0].UserModelProviderID != bobProv.ID {
		t.Fatalf("notes: mine %+v theirs %+v", mine, theirs)
	}

	list, err := rig.svc.ListModelPriceChanges(ctxAs(rig.user), connect.NewRequest(&psmithv1.ListModelPriceChangesRequest{}))
	if err != nil {
		t.Fatalf("ListModelPriceChanges: %v", err)
	}
	if len(list.Msg.Changes) != 1 || list.Msg.Changes[0].Id != mine[0].ID.String() ||
		list.Msg.Changes[0].GetOldPricing().GetInputPerMillionTokens() != 3 || list.Msg.Changes[0].GetNewPricing().GetInputPerMillionTokens() != 2 {
		t.Errorf("list = %+v", list.Msg.Changes)
	}
	// Dismissing someone else's reads as not found and leaves it up.
	_, err = rig.svc.DismissModelPriceChange(ctxAs(rig.user), connect.NewRequest(&psmithv1.DismissModelPriceChangeRequest{Id: theirs[0].ID.String()}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("dismissing another user's note: %v, want not found", err)
	}
	if len(rig.changes(t, bob.ID)) != 1 {
		t.Error("another user dismissed bob's note")
	}
	if _, err := rig.svc.DismissModelPriceChange(ctxAs(rig.user), connect.NewRequest(&psmithv1.DismissModelPriceChangeRequest{Id: mine[0].ID.String()})); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if n := len(rig.changes(t, rig.user.ID)); n != 0 {
		t.Errorf("%d notes after dismissing", n)
	}
	for _, bad := range []string{"", "not-a-uuid"} {
		if _, err := rig.svc.DismissModelPriceChange(ctxAs(rig.user), connect.NewRequest(&psmithv1.DismissModelPriceChangeRequest{Id: bad})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("dismiss %q: %v, want invalid argument", bad, err)
		}
	}
	if _, err := rig.svc.ListModelPriceChanges(context.Background(), connect.NewRequest(&psmithv1.ListModelPriceChangesRequest{})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("unauthenticated list: %v", err)
	}
}

type failingCatalog struct{ modelmeta.Catalog }

func (failingCatalog) LookupModel(context.Context, string, string) (*modelmeta.Model, error) {
	return nil, errors.New("catalog unreachable")
}

// A catalog that can't answer changes nothing, fails the run, and the failure
// is on record for whoever looks.
func TestPriceRefresh_ACatalogFailureChangesNothingAndIsRecorded(t *testing.T) {
	t.Parallel()
	rig := newPriceRig(t)
	rig.r.catalog = failingCatalog{rig.cat}
	_, err := rig.r.RunOnce(context.Background())
	if err == nil {
		t.Fatal("RunOnce reported success against a catalog that can't answer")
	}
	if got := f(rig.row(t, "sonnet").InputPricePerMillion); got != 3 {
		t.Errorf("row input price = %v after a failed run", got)
	}
	raw, gerr := rig.q.GetServerSetting(context.Background(), priceRefreshLastRunKey)
	if gerr != nil {
		t.Fatalf("no last-run record: %v", gerr)
	}
	var last PriceRefreshLastRun
	if jerr := json.Unmarshal([]byte(raw), &last); jerr != nil || last.Error == "" || last.At.IsZero() {
		t.Errorf("last run = %s (%v), want the error and a time", raw, jerr)
	}

	rig.r.catalog = rig.cat
	rig.run(t)
	raw, _ = rig.q.GetServerSetting(context.Background(), priceRefreshLastRunKey)
	last = PriceRefreshLastRun{}
	if jerr := json.Unmarshal([]byte(raw), &last); jerr != nil || last.Error != "" || last.Checked != 1 {
		t.Errorf("last run after a good one = %s", raw)
	}
}

func TestPriceRefresh_RunStopsWithItsContextAndZeroTurnsItOff(t *testing.T) {
	t.Parallel()
	rig := newPriceRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { rig.r.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't stop when its context was cancelled")
	}

	off := rig.svc.NewPriceRefresher(rig.pool, 0)
	finished := make(chan struct{})
	go func() { off.Run(context.Background()); close(finished) }()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("a refresher with no interval should return at once")
	}
}
