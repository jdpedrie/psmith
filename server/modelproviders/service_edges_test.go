package modelproviders

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/events"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

// stubCatalog is an offline catalog whose contents and failures a test
// sets directly. Every provider id answers with the same models.
type stubCatalog struct {
	fakeCatalog
	models    []modelmeta.Model
	lookupErr error
	listErr   error
	statusErr error
}

func (c *stubCatalog) LookupModel(_ context.Context, _, modelID string) (*modelmeta.Model, error) {
	if c.lookupErr != nil {
		return nil, c.lookupErr
	}
	for i := range c.models {
		if c.models[i].ID == modelID {
			return &c.models[i], nil
		}
	}
	return nil, modelmeta.ErrNotFound
}

func (c *stubCatalog) ListModelsByProvider(_ context.Context, _ string) ([]modelmeta.Model, error) {
	return c.models, c.listErr
}

func (c *stubCatalog) Status(_ context.Context) (modelmeta.Status, error) {
	return c.status, c.statusErr
}

func newStubService(t *testing.T) (*Service, *store.Queries, *stubCatalog, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	cat := &stubCatalog{}
	return NewService(q, cat, crypto.Nop{}, nil), q, cat, pool
}

// brokenCipher passes bytes through except where told to fail.
type brokenCipher struct {
	encryptErr error
	decryptErr error
}

func (c brokenCipher) Encrypt(p []byte) ([]byte, error) {
	if c.encryptErr != nil {
		return nil, c.encryptErr
	}
	return p, nil
}

func (c brokenCipher) Decrypt(p []byte) ([]byte, error) {
	if c.decryptErr != nil {
		return nil, c.decryptErr
	}
	return p, nil
}

func storedProvider(t *testing.T, q *store.Queries, id uuid.UUID) store.UserModelProvider {
	t.Helper()
	row, err := q.GetUserModelProvider(context.Background(), id)
	if err != nil {
		t.Fatalf("GetUserModelProvider: %v", err)
	}
	return row
}

func storedModel(t *testing.T, q *store.Queries, providerID uuid.UUID, modelID string) store.UserModel {
	t.Helper()
	row, err := q.GetUserModel(context.Background(), store.GetUserModelParams{UserModelProviderID: providerID, ModelID: modelID})
	if err != nil {
		t.Fatalf("GetUserModel(%s): %v", modelID, err)
	}
	return row
}

func seedModel(t *testing.T, q *store.Queries, params store.UpsertUserModelParams) {
	t.Helper()
	if params.DisplayName == "" {
		params.DisplayName = params.ModelID
	}
	if params.MetadataSource == "" {
		params.MetadataSource = string(modelmeta.SourceCatalog)
	}
	params.MetadataSnapshotAt = time.Now().UTC()
	if _, err := q.UpsertUserModel(context.Background(), params); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
}

// invalidUTF8Settings cannot be serialized: protojson refuses a string field
// that is not UTF-8.
func invalidUTF8Settings() *psmithv1.CallSettings {
	return &psmithv1.CallSettings{StopSequences: []string{"\xff"}}
}

// --- NewService ---

func TestNewService_NilCipherStoresConfigUnsealed(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	svc := NewService(q, &stubCatalog{}, nil, nil)
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "nilcipher", nil, nil)

	resp, err := svc.CreateUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.CreateUserModelProviderRequest{
		Type: typeName, Label: "main", Config: []byte(`{"api_key":"sk-plain"}`),
	}))
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	row := storedProvider(t, q, uuid.MustParse(resp.Msg.Provider.Id))
	if string(row.ConfigEncrypted) != `{"api_key":"sk-plain"}` {
		t.Errorf("stored config = %s", row.ConfigEncrypted)
	}
	if string(resp.Msg.Provider.Config) != `{"api_key":"sk-plain"}` {
		t.Errorf("returned config = %s", resp.Msg.Provider.Config)
	}
}

// --- CreateUserModelProvider ---

func TestCreateUserModelProvider_RegisteredTypeStillNeedsALabel(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "nolabel", nil, nil)

	_, err := svc.CreateUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.CreateUserModelProviderRequest{Type: typeName}))
	assertCode(t, err, connect.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "label is required") {
		t.Errorf("err = %v, want it to name the label", err)
	}
	rows, _ := q.ListUserModelProvidersByUser(context.Background(), user.ID)
	if len(rows) != 0 {
		t.Errorf("a rejected create left %d rows", len(rows))
	}
}

func TestCreateUserModelProvider_DuplicateLabelIsRefused(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "duplabel", nil, nil)
	req := connect.NewRequest(&psmithv1.CreateUserModelProviderRequest{Type: typeName, Label: "main"})

	if _, err := svc.CreateUserModelProvider(ctxAs(user), req); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if _, err := svc.CreateUserModelProvider(ctxAs(user), req); err == nil {
		t.Fatal("a second provider with the same type and label was accepted")
	}
	rows, _ := q.ListUserModelProvidersByUser(context.Background(), user.ID)
	if len(rows) != 1 {
		t.Errorf("got %d rows, want the original only", len(rows))
	}
}

func TestCreateUserModelProvider_EncryptFailureStoresNothing(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	svc.cipher = brokenCipher{encryptErr: errors.New("hsm offline")}
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "noencrypt", nil, nil)

	_, err := svc.CreateUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.CreateUserModelProviderRequest{
		Type: typeName, Label: "main", Config: []byte(`{"api_key":"sk-secret"}`),
	}))
	assertCode(t, err, connect.CodeInternal)
	rows, _ := q.ListUserModelProvidersByUser(context.Background(), user.ID)
	if len(rows) != 0 {
		t.Errorf("a provider whose config could not be sealed was stored: %+v", rows)
	}
}

// --- UpdateUserModelProvider ---

func TestUpdateUserModelProvider_RenameOntoAnExistingLabelIsRefused(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	makeProvider(t, q, user.ID, "fake", "work", nil)
	personal := makeProvider(t, q, user.ID, "fake", "personal", nil)

	_, err := svc.UpdateUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.UpdateUserModelProviderRequest{
		Id: personal.ID.String(), Label: ptr("work"),
	}))
	if err == nil {
		t.Fatal("renaming onto another provider's label was accepted")
	}
	if got := storedProvider(t, q, personal.ID).Label; got != "personal" {
		t.Errorf("label = %q, want it unchanged", got)
	}
}

func TestUpdateUserModelProvider_ConfigPatchMustBeAnObject(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", []byte(`{"api_key":"sk-1"}`))

	_, err := svc.UpdateUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.UpdateUserModelProviderRequest{
		Id: prov.ID.String(), Config: []byte(`["api_key","sk-2"]`),
	}))
	if err == nil {
		t.Fatal("a JSON array was accepted as a config patch")
	}
	if got := string(storedProvider(t, q, prov.ID).ConfigEncrypted); got != `{"api_key":"sk-1"}` {
		t.Errorf("config = %s, want it unchanged", got)
	}
}

func TestUpdateUserModelProvider_EncryptFailureKeepsTheOldConfig(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	svc.cipher = brokenCipher{encryptErr: errors.New("hsm offline")}
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", []byte(`{"api_key":"sk-1"}`))

	_, err := svc.UpdateUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.UpdateUserModelProviderRequest{
		Id: prov.ID.String(), Config: []byte(`{"api_key":"sk-2"}`),
	}))
	assertCode(t, err, connect.CodeInternal)
	if got := string(storedProvider(t, q, prov.ID).ConfigEncrypted); got != `{"api_key":"sk-1"}` {
		t.Errorf("config = %s, want it unchanged", got)
	}
}

func TestUpdateUserModelProvider_UnserializableDefaultSettings(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", nil)

	_, err := svc.UpdateUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.UpdateUserModelProviderRequest{
		Id: prov.ID.String(), DefaultSettings: invalidUTF8Settings(),
	}))
	assertCode(t, err, connect.CodeInvalidArgument)
	if got := storedProvider(t, q, prov.ID).DefaultSettings; len(got) != 0 {
		t.Errorf("default_settings = %s, want it untouched", got)
	}
}

// A provider whose config can't be decrypted (wrong master key) still lists,
// with its config withheld, so the user can see and delete it.
func TestGetUserModelProvider_UndecryptableConfigStillRenders(t *testing.T) {
	t.Parallel()
	svc, q, _ := newEncryptedTestService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", []byte("sealed with some other key"))

	resp, err := svc.GetUserModelProvider(ctxAs(user), connect.NewRequest(&psmithv1.GetUserModelProviderRequest{Id: prov.ID.String()}))
	if err != nil {
		t.Fatalf("GetUserModelProvider: %v", err)
	}
	p := resp.Msg.Provider
	if p.Id != prov.ID.String() || p.Label != "main" {
		t.Errorf("provider = %+v", p)
	}
	if len(p.Config) != 0 || p.SignIn != nil {
		t.Errorf("config = %q, sign_in = %+v; want both withheld", p.Config, p.SignIn)
	}
}

// --- DiscoverModels ---

func TestDiscoverModels_UndecryptableConfig(t *testing.T) {
	t.Parallel()
	svc, q, _ := newEncryptedTestService(t)
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "disc-sealed", []providers.Model{{ID: "m1"}}, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", []byte("sealed with some other key"))

	_, err := svc.DiscoverModels(ctxAs(user), connect.NewRequest(&psmithv1.DiscoverModelsRequest{UserModelProviderId: prov.ID.String()}))
	assertCode(t, err, connect.CodeInternal)
}

func TestDiscoverModels_CatalogFailure(t *testing.T) {
	t.Parallel()
	svc, q, cat, _ := newStubService(t)
	cat.listErr = errors.New("catalog unreachable")
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "disc-cat-err", []providers.Model{{ID: "m1"}}, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", []byte(`{"catalog_provider_id":"acme"}`))

	_, err := svc.DiscoverModels(ctxAs(user), connect.NewRequest(&psmithv1.DiscoverModelsRequest{UserModelProviderId: prov.ID.String()}))
	assertCode(t, err, connect.CodeInternal)
	if got := storedProvider(t, q, prov.ID).LastDiscoveredModelIds; len(got) != 0 {
		t.Errorf("a failed discovery recorded %v", got)
	}
}

func TestDiscoverModels_UnbuildableDriver(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "never-registered", "main", nil)

	_, err := svc.DiscoverModels(ctxAs(user), connect.NewRequest(&psmithv1.DiscoverModelsRequest{UserModelProviderId: prov.ID.String()}))
	assertCode(t, err, connect.CodeFailedPrecondition)
}

// The live half of a union is optional: a driver that can't even be built
// must not take the catalog listing down with it.
func TestDiscoverModels_UnionWithUnbuildableDriverServesCatalog(t *testing.T) {
	t.Parallel()
	svc, q, cat, _ := newStubService(t)
	cat.models = []modelmeta.Model{{ID: "cat-b"}, {ID: "cat-a"}}
	user := mustUser(t, q, "alice", false)
	typeName := uniqueTypeName(t, "union-nobuild")
	providers.Register(typeName, func(_ providers.Deps, _ json.RawMessage) (providers.Provider, error) {
		return nil, errors.New("api_key is required")
	})
	svc.liveUnion = map[string]bool{typeName: true}
	prov := makeProvider(t, q, user.ID, typeName, "main", []byte(`{"catalog_provider_id":"acme"}`))

	resp, err := svc.DiscoverModels(ctxAs(user), connect.NewRequest(&psmithv1.DiscoverModelsRequest{UserModelProviderId: prov.ID.String()}))
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(resp.Msg.Models) != 2 || resp.Msg.Models[0].ModelId != "cat-a" || resp.Msg.Models[1].ModelId != "cat-b" {
		t.Errorf("models = %+v, want the catalog's two, sorted", resp.Msg.Models)
	}
	if got := storedProvider(t, q, prov.ID).LastDiscoveredModelIds; len(got) != 2 {
		t.Errorf("recorded discovery = %v", got)
	}
}

// --- EnableModels ---

func TestEnableModels_NoIDsIsANoOp(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	bus := events.New(nil)
	svc = svc.WithBus(bus)
	user := mustUser(t, q, "alice", false)
	ch, cancel := bus.Subscribe(user.ID)
	defer cancel()
	// A type that can't be built: proof the driver is never consulted.
	prov := makeProvider(t, q, user.ID, "never-registered", "main", nil)

	resp, err := svc.EnableModels(ctxAs(user), connect.NewRequest(&psmithv1.EnableModelsRequest{UserModelProviderId: prov.ID.String()}))
	if err != nil {
		t.Fatalf("EnableModels: %v", err)
	}
	if len(resp.Msg.Enabled) != 0 {
		t.Errorf("enabled = %+v", resp.Msg.Enabled)
	}
	// Nothing changed, so other clients have nothing to reload.
	select {
	case ev := <-ch:
		t.Errorf("published %+v for a request that changed nothing", ev)
	default:
	}
}

func TestEnableModels_BlankIDRejectsTheRequest(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "enable-blank", []providers.Model{{ID: "m1"}}, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", nil)

	_, err := svc.EnableModels(ctxAs(user), connect.NewRequest(&psmithv1.EnableModelsRequest{
		UserModelProviderId: prov.ID.String(), ModelIds: []string{""},
	}))
	assertCode(t, err, connect.CodeInvalidArgument)
}

type countingDriver struct {
	fakeDriver
	discoveries *atomic.Int32
}

func (d *countingDriver) DiscoverModels(ctx context.Context) ([]providers.Model, error) {
	d.discoveries.Add(1)
	return d.fakeDriver.DiscoverModels(ctx)
}

// Listing a provider's models is a network call on the user's key, so
// enabling several models at once must pay for it once.
func TestEnableModels_ListsTheDriverOnceForSeveralModels(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	var discoveries atomic.Int32
	typeName := uniqueTypeName(t, "enable-once")
	providers.Register(typeName, func(_ providers.Deps, _ json.RawMessage) (providers.Provider, error) {
		return &countingDriver{
			fakeDriver:  fakeDriver{typeName: typeName, models: []providers.Model{{ID: "a", DisplayName: "A"}, {ID: "b", DisplayName: "B"}, {ID: "c", DisplayName: "C"}}},
			discoveries: &discoveries,
		}, nil
	})
	prov := makeProvider(t, q, user.ID, typeName, "main", nil)

	resp, err := svc.EnableModels(ctxAs(user), connect.NewRequest(&psmithv1.EnableModelsRequest{
		UserModelProviderId: prov.ID.String(), ModelIds: []string{"a", "c"},
	}))
	if err != nil {
		t.Fatalf("EnableModels: %v", err)
	}
	if len(resp.Msg.Enabled) != 2 || resp.Msg.Enabled[0].ModelId != "a" || resp.Msg.Enabled[1].ModelId != "c" {
		t.Fatalf("enabled = %+v", resp.Msg.Enabled)
	}
	if got := discoveries.Load(); got != 1 {
		t.Errorf("the driver was listed %d times, want 1", got)
	}
	for _, id := range []string{"a", "c"} {
		if m := storedModel(t, q, prov.ID, id); m.MetadataSource != string(modelmeta.SourceDriver) || !m.Enabled {
			t.Errorf("model %s = source %q enabled %v", id, m.MetadataSource, m.Enabled)
		}
	}
}

func TestEnableModels_DriverFailures(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	failing := registerFakeDriver(t, "enable-disc-err", nil, errors.New("401 unauthorized"))

	cases := map[string]store.UserModelProvider{
		"driver cannot be built":  makeProvider(t, q, user.ID, "never-registered", "main", nil),
		"driver listing is down":  makeProvider(t, q, user.ID, failing, "main", nil),
		"catalog misses, no list": makeProvider(t, q, user.ID, failing, "with-catalog", []byte(`{"catalog_provider_id":"acme"}`)),
	}
	for name, prov := range cases {
		_, err := svc.EnableModels(ctxAs(user), connect.NewRequest(&psmithv1.EnableModelsRequest{
			UserModelProviderId: prov.ID.String(), ModelIds: []string{"m1"},
		}))
		if connect.CodeOf(err) != connect.CodeInternal {
			t.Errorf("%s: err = %v, want Internal", name, err)
		}
		if _, gerr := q.GetUserModel(context.Background(), store.GetUserModelParams{UserModelProviderID: prov.ID, ModelID: "m1"}); gerr == nil {
			t.Errorf("%s: the model was enabled anyway", name)
		}
	}
}

// A catalog outage is not "the catalog doesn't have it": falling through to
// the driver would snapshot a model without its pricing.
func TestEnableModels_CatalogOutageDoesNotFallBackToTheDriver(t *testing.T) {
	t.Parallel()
	svc, q, cat, _ := newStubService(t)
	cat.lookupErr = errors.New("catalog unreachable")
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "enable-cat-err", []providers.Model{{ID: "m1", DisplayName: "M1"}}, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", []byte(`{"catalog_provider_id":"acme"}`))

	_, err := svc.EnableModels(ctxAs(user), connect.NewRequest(&psmithv1.EnableModelsRequest{
		UserModelProviderId: prov.ID.String(), ModelIds: []string{"m1"},
	}))
	assertCode(t, err, connect.CodeInternal)
	if _, gerr := q.GetUserModel(context.Background(), store.GetUserModelParams{UserModelProviderID: prov.ID, ModelID: "m1"}); gerr == nil {
		t.Error("the model was enabled from the driver listing")
	}
}

func TestEnableModels_UndecryptableConfig(t *testing.T) {
	t.Parallel()
	svc, q, _ := newEncryptedTestService(t)
	user := mustUser(t, q, "alice", false)
	typeName := registerFakeDriver(t, "enable-sealed", []providers.Model{{ID: "m1"}}, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", []byte("sealed with some other key"))

	_, err := svc.EnableModels(ctxAs(user), connect.NewRequest(&psmithv1.EnableModelsRequest{
		UserModelProviderId: prov.ID.String(), ModelIds: []string{"m1"},
	}))
	assertCode(t, err, connect.CodeInternal)
}

// --- DisableModels ---

func TestDisableModels_BlankIDsAreSkipped(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", nil)
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "keep"})
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "drop"})

	if _, err := svc.DisableModels(ctxAs(user), connect.NewRequest(&psmithv1.DisableModelsRequest{
		UserModelProviderId: prov.ID.String(), ModelIds: []string{"", "drop"},
	})); err != nil {
		t.Fatalf("DisableModels: %v", err)
	}
	left, _ := q.ListUserModelsByProvider(context.Background(), prov.ID)
	if len(left) != 1 || left[0].ModelID != "keep" {
		t.Errorf("remaining models = %+v, want only keep", left)
	}
}

// --- UpdateUserModel ---

func TestUpdateUserModel_ClearFlagsBeatValues(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", nil)
	seedModel(t, q, store.UpsertUserModelParams{
		UserModelProviderID: prov.ID,
		ModelID:             "m1",
		ContextWindow:       ptr(int32(100_000)),
		MaxOutputTokens:     ptr(int32(4096)),
		KnowledgeCutoff:     pgtype.Date{Time: time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), Valid: true},
	})

	resp, err := svc.UpdateUserModel(ctxAs(user), connect.NewRequest(&psmithv1.UpdateUserModelRequest{
		UserModelProviderId:  prov.ID.String(),
		ModelId:              "m1",
		ContextWindow:        ptr(int32(50_000)),
		ClearContextWindow:   true,
		MaxOutputTokens:      ptr(int32(1024)),
		ClearMaxOutputTokens: true,
		KnowledgeCutoff:      ptr("2025-01-01"),
		ClearKnowledgeCutoff: true,
	}))
	if err != nil {
		t.Fatalf("UpdateUserModel: %v", err)
	}
	m := resp.Msg.UserModel
	if m.ContextWindow != nil || m.MaxOutputTokens != nil || m.KnowledgeCutoff != nil {
		t.Errorf("response = window %v, max %v, cutoff %v; want all cleared", m.ContextWindow, m.MaxOutputTokens, m.KnowledgeCutoff)
	}
	row := storedModel(t, q, prov.ID, "m1")
	if row.ContextWindow != nil || row.MaxOutputTokens != nil || row.KnowledgeCutoff.Valid {
		t.Errorf("stored = window %v, max %v, cutoff %+v; want all NULL", row.ContextWindow, row.MaxOutputTokens, row.KnowledgeCutoff)
	}
}

func TestUpdateUserModel_UnserializableDefaultSettingsChangeNothing(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", nil)
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "m1", DisplayName: "Before"})

	_, err := svc.UpdateUserModel(ctxAs(user), connect.NewRequest(&psmithv1.UpdateUserModelRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "m1",
		DisplayName: ptr("After"), DefaultSettings: invalidUTF8Settings(),
	}))
	assertCode(t, err, connect.CodeInvalidArgument)
	if got := storedModel(t, q, prov.ID, "m1").DisplayName; got != "Before" {
		t.Errorf("display_name = %q; a rejected request was half applied", got)
	}
}

// --- RefreshUserModelMetadata ---

func TestRefreshUserModelMetadata_RequestValidation(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	alice, bob := mustUser(t, q, "alice", false), mustUser(t, q, "bob", false)
	prov := makeProvider(t, q, alice.ID, "fake", "main", nil)
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "m1"})

	call := func(u store.User, modelID string) error {
		_, err := svc.RefreshUserModelMetadata(ctxAs(u), connect.NewRequest(&psmithv1.RefreshUserModelMetadataRequest{
			UserModelProviderId: prov.ID.String(), ModelId: modelID,
		}))
		return err
	}
	assertCode(t, call(bob, "m1"), connect.CodeNotFound)
	assertCode(t, call(alice, ""), connect.CodeInvalidArgument)
	assertCode(t, call(alice, "never-enabled"), connect.CodeNotFound)
}

func TestRefreshUserModelMetadata_ModelGoneFromCatalogLeavesRowUntouched(t *testing.T) {
	t.Parallel()
	svc, q, cat, _ := newStubService(t)
	cat.models = []modelmeta.Model{{ID: "still-listed", DisplayName: "Still Listed"}}
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", []byte(`{"catalog_provider_id":"acme"}`))
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "delisted", DisplayName: "My Name For It"})

	resp, err := svc.RefreshUserModelMetadata(ctxAs(user), connect.NewRequest(&psmithv1.RefreshUserModelMetadataRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "delisted",
	}))
	if err != nil {
		t.Fatalf("RefreshUserModelMetadata: %v", err)
	}
	if resp.Msg.Refreshed || resp.Msg.UserModel.GetDisplayName() != "My Name For It" {
		t.Errorf("refreshed = %v, model = %+v", resp.Msg.Refreshed, resp.Msg.UserModel)
	}
	if got := storedModel(t, q, prov.ID, "delisted").DisplayName; got != "My Name For It" {
		t.Errorf("stored display_name = %q", got)
	}
}

func TestRefreshUserModelMetadata_CatalogOutage(t *testing.T) {
	t.Parallel()
	svc, q, cat, _ := newStubService(t)
	cat.lookupErr = errors.New("catalog unreachable")
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", []byte(`{"catalog_provider_id":"acme"}`))
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "m1", DisplayName: "Edited"})

	_, err := svc.RefreshUserModelMetadata(ctxAs(user), connect.NewRequest(&psmithv1.RefreshUserModelMetadataRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "m1",
	}))
	assertCode(t, err, connect.CodeInternal)
	if got := storedModel(t, q, prov.ID, "m1").DisplayName; got != "Edited" {
		t.Errorf("stored display_name = %q, want it untouched", got)
	}
}

func TestRefreshUserModelMetadata_UndecryptableConfig(t *testing.T) {
	t.Parallel()
	svc, q, _ := newEncryptedTestService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", []byte("sealed with some other key"))
	seedModel(t, q, store.UpsertUserModelParams{UserModelProviderID: prov.ID, ModelID: "m1"})

	_, err := svc.RefreshUserModelMetadata(ctxAs(user), connect.NewRequest(&psmithv1.RefreshUserModelMetadataRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "m1",
	}))
	assertCode(t, err, connect.CodeInternal)
}

// Google providers carry no catalog hint in their config; the driver type
// alone names the catalog.
func TestRefreshUserModelMetadata_GoogleUsesItsOwnCatalog(t *testing.T) {
	t.Parallel()
	svc, q, cat, _ := newStubService(t)
	cat.models = []modelmeta.Model{{ID: "gemini-x", DisplayName: "Gemini X", ContextWindow: 1_000_000}}
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "google", "main", []byte(`{"api_key":"k"}`))
	seedModel(t, q, store.UpsertUserModelParams{
		UserModelProviderID: prov.ID, ModelID: "gemini-x", DisplayName: "Hand Edited",
		DefaultSettings: []byte(`{"temperature":0.2}`),
	})

	resp, err := svc.RefreshUserModelMetadata(ctxAs(user), connect.NewRequest(&psmithv1.RefreshUserModelMetadataRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "gemini-x",
	}))
	if err != nil {
		t.Fatalf("RefreshUserModelMetadata: %v", err)
	}
	m := resp.Msg.UserModel
	if !resp.Msg.Refreshed || m.DisplayName != "Gemini X" || m.GetContextWindow() != 1_000_000 {
		t.Errorf("refreshed = %v, model = %+v", resp.Msg.Refreshed, m)
	}
	if m.DefaultSettings.GetTemperature() != 0.2 {
		t.Errorf("the user's default settings were lost: %+v", m.DefaultSettings)
	}
}

// --- AddManualModel ---

func TestAddManualModel_UnserializableDefaultSettings(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "fake", "main", nil)

	_, err := svc.AddManualModel(ctxAs(user), connect.NewRequest(&psmithv1.AddManualModelRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "m1", DisplayName: "M1",
		DefaultSettings: invalidUTF8Settings(),
	}))
	assertCode(t, err, connect.CodeInvalidArgument)
	if _, gerr := q.GetUserModel(context.Background(), store.GetUserModelParams{UserModelProviderID: prov.ID, ModelID: "m1"}); gerr == nil {
		t.Error("the model was added anyway")
	}
}

// --- Catalog ---

func TestRefreshModelCatalog_Failures(t *testing.T) {
	t.Parallel()
	svc, q, cat, _ := newStubService(t)
	admin := mustUser(t, q, "admin", true)

	cat.refreshErr = errors.New("models.dev is down")
	_, err := svc.RefreshModelCatalog(ctxAs(admin), connect.NewRequest(&psmithv1.RefreshModelCatalogRequest{}))
	assertCode(t, err, connect.CodeInternal)

	cat.refreshErr, cat.statusErr = nil, errors.New("status unavailable")
	_, err = svc.RefreshModelCatalog(ctxAs(admin), connect.NewRequest(&psmithv1.RefreshModelCatalogRequest{}))
	assertCode(t, err, connect.CodeInternal)

	_, err = svc.GetCatalogStatus(ctxAs(admin), connect.NewRequest(&psmithv1.GetCatalogStatusRequest{}))
	assertCode(t, err, connect.CodeInternal)
}

func TestRefreshModelCatalog_ReportsWhenItWasFetched(t *testing.T) {
	t.Parallel()
	svc, q, cat, _ := newStubService(t)
	admin := mustUser(t, q, "admin", true)
	fetched := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	cat.status = modelmeta.Status{ProvidersCount: 3, ModelsCount: 9, LastRefreshAt: &fetched}

	resp, err := svc.RefreshModelCatalog(ctxAs(admin), connect.NewRequest(&psmithv1.RefreshModelCatalogRequest{}))
	if err != nil {
		t.Fatalf("RefreshModelCatalog: %v", err)
	}
	if !cat.refreshed || resp.Msg.ProvidersCount != 3 || resp.Msg.ModelsCount != 9 {
		t.Errorf("refreshed = %v, counts = %d/%d", cat.refreshed, resp.Msg.ProvidersCount, resp.Msg.ModelsCount)
	}
	if resp.Msg.FetchedAt == nil || !resp.Msg.FetchedAt.AsTime().Equal(fetched) {
		t.Errorf("fetched_at = %v, want %v", resp.Msg.FetchedAt, fetched)
	}
}

// --- TestUserModel ---

func TestTestUserModel_UnbuildableDriver(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	prov := makeProvider(t, q, user.ID, "never-registered", "main", nil)

	_, err := svc.TestUserModel(ctxAs(user), connect.NewRequest(&psmithv1.TestUserModelRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "m1",
	}))
	assertCode(t, err, connect.CodeFailedPrecondition)
}

func TestTestUserModel_ErrorChunkWithoutAMessageIsShownRaw(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	chunks := []providers.Chunk{
		textChunkP("partial"),
		{Type: providers.ChunkError, Payload: []byte(`{"code":529}`)},
	}
	typeName := registerStatelessFakeDriver(t, "test-raw-err", nil, nil, chunks, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", nil)

	resp, err := svc.TestUserModel(ctxAs(user), connect.NewRequest(&psmithv1.TestUserModelRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "m1",
	}))
	if err != nil {
		t.Fatalf("TestUserModel: %v", err)
	}
	if resp.Msg.Ok || resp.Msg.ErrorMessage != `{"code":529}` {
		t.Errorf("ok = %v, error_message = %q", resp.Msg.Ok, resp.Msg.ErrorMessage)
	}
	if resp.Msg.SampleText != "partial" {
		t.Errorf("sample_text = %q, want what arrived before the error", resp.Msg.SampleText)
	}
}

// A model that won't stop talking is cut off after modelTestMaxChunks; what
// arrived by then is still a passing test.
func TestTestUserModel_StopsReadingARunawayStream(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	chunks := make([]providers.Chunk, 0, modelTestMaxChunks+10)
	for range modelTestMaxChunks {
		chunks = append(chunks, textChunkP("a"))
	}
	for range 9 {
		chunks = append(chunks, textChunkP("b"))
	}
	chunks = append(chunks, errorChunkP("arrived after the cut-off"))
	typeName := registerStatelessFakeDriver(t, "test-runaway", nil, nil, chunks, nil)
	prov := makeProvider(t, q, user.ID, typeName, "main", nil)

	resp, err := svc.TestUserModel(ctxAs(user), connect.NewRequest(&psmithv1.TestUserModelRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "m1",
	}))
	if err != nil {
		t.Fatalf("TestUserModel: %v", err)
	}
	if !resp.Msg.Ok || resp.Msg.ErrorMessage != "" {
		t.Errorf("ok = %v, error_message = %q", resp.Msg.Ok, resp.Msg.ErrorMessage)
	}
	if want := strings.Repeat("a", modelTestMaxChunks); resp.Msg.SampleText != want {
		t.Errorf("sample_text = %q, want the first %d chunks only", resp.Msg.SampleText, modelTestMaxChunks)
	}
}

// --- ProbeUserModel ---

func TestProbeUserModel_CannotStart(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	alice, bob := mustUser(t, q, "alice", false), mustUser(t, q, "bob", false)
	statefulOnly := registerFakeDriver(t, "probe-no-send", nil, nil)
	probing := registerProbingDriver(t, "probe-cannot-start", &probingDriver{})

	ok := makeProvider(t, q, alice.ID, probing, "ok", nil)
	seedProbeModel(t, q, ok.ID, modelmeta.Capabilities{})
	unbuildable := makeProvider(t, q, alice.ID, "never-registered", "unbuildable", nil)
	seedProbeModel(t, q, unbuildable.ID, modelmeta.Capabilities{})
	noSend := makeProvider(t, q, alice.ID, statefulOnly, "no-send", nil)
	seedProbeModel(t, q, noSend.ID, modelmeta.Capabilities{})

	cases := []struct {
		name    string
		user    store.User
		prov    store.UserModelProvider
		modelID string
		want    connect.Code
	}{
		{"someone else's provider", bob, ok, "probe-me", connect.CodeNotFound},
		{"blank model id", alice, ok, "   ", connect.CodeInvalidArgument},
		{"driver cannot be built", alice, unbuildable, "probe-me", connect.CodeFailedPrecondition},
		{"driver has no session-less send", alice, noSend, "probe-me", connect.CodeFailedPrecondition},
	}
	for _, tc := range cases {
		_, err := svc.ProbeUserModel(ctxAs(tc.user), connect.NewRequest(&psmithv1.ProbeUserModelRequest{
			UserModelProviderId: tc.prov.ID.String(), ModelId: tc.modelID, Apply: true,
		}))
		if connect.CodeOf(err) != tc.want {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	if err := func() error {
		_, err := svc.ProbeUserModel(ctxAs(alice), connect.NewRequest(&psmithv1.ProbeUserModelRequest{
			UserModelProviderId: noSend.ID.String(), ModelId: "probe-me",
		}))
		return err
	}(); !errors.Is(err, errNotStateless) {
		t.Errorf("err = %v, want it to say probing needs a stateless provider", err)
	}
}

// The id is trimmed before it is looked up, so a padded id finds its model.
func TestProbeUserModel_TrimsTheModelID(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newStubService(t)
	user := mustUser(t, q, "alice", false)
	typeName := registerProbingDriver(t, "probe-trim", &probingDriver{})
	prov := makeProvider(t, q, user.ID, typeName, "main", nil)
	seedProbeModel(t, q, prov.ID, modelmeta.Capabilities{})

	resp, err := svc.ProbeUserModel(ctxAs(user), connect.NewRequest(&psmithv1.ProbeUserModelRequest{
		UserModelProviderId: prov.ID.String(), ModelId: "  probe-me\n", Apply: true,
	}))
	if err != nil {
		t.Fatalf("ProbeUserModel: %v", err)
	}
	if !resp.Msg.Capabilities.ToolUse {
		t.Errorf("capabilities = %+v", resp.Msg.Capabilities)
	}
	var stored modelmeta.Capabilities
	_ = json.Unmarshal(storedModel(t, q, prov.ID, "probe-me").Capabilities, &stored)
	if !stored.ToolUse || !stored.Streaming {
		t.Errorf("stored capabilities = %+v, want what the probe demonstrated", stored)
	}
}
