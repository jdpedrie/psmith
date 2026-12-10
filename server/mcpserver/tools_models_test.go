package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/server/elicit"
	"github.com/jdpedrie/psmith/server/store"
)

// --- list_providers / list_models --------------------------------------------

func TestListProviders_ScopedAndSecretFree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	bob, bobCtx := addUser(t, f, "bob")
	typeName := registerFakeDriver(t, fakeModels, nil)
	mine := makeProvider(t, f, f.user.ID, typeName, "Alice main")
	makeProvider(t, f, bob.ID, typeName, "Bob main")

	res := callTool(t, f.server, f.ctx, "list_providers", nil)
	got := objects(t, decodeOK(t, res)["providers"])
	if len(got) != 1 {
		t.Fatalf("expected only the caller's provider, got %v", got)
	}
	if got[0]["id"] != mine.ID.String() || got[0]["type"] != typeName || got[0]["label"] != "Alice main" {
		t.Errorf("provider summary = %v", got[0])
	}
	if len(got[0]) != 3 || strings.Contains(resultText(t, res), "sk-stored-secret") {
		t.Errorf("provider summary must carry id/type/label only, never config: %s", resultText(t, res))
	}

	bobs := objects(t, decodeOK(t, callTool(t, f.server, bobCtx, "list_providers", nil))["providers"])
	if len(bobs) != 1 || bobs[0]["label"] != "Bob main" {
		t.Errorf("bob's list = %v", bobs)
	}
}

func TestListModels_EnabledModelsWithTheirProvider(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	prov := makeProvider(t, f, f.user.ID, registerFakeDriver(t, fakeModels, nil), "main")

	none := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "list_models", nil))["models"])
	if len(none) != 0 {
		t.Fatalf("nothing enabled yet, got %v", none)
	}

	decodeOK(t, callTool(t, f.server, f.ctx, "enable_models", map[string]any{
		"user_model_provider_id": prov.ID.String(),
		"model_ids":              []string{"alpha-1"},
	}))

	got := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "list_models", nil))["models"])
	if len(got) != 1 {
		t.Fatalf("expected the one enabled model, got %v", got)
	}
	p, m := got[0]["provider"].(map[string]any), got[0]["model"].(map[string]any)
	if p["id"] != prov.ID.String() || p["label"] != "main" {
		t.Errorf("provider = %v", p)
	}
	if m["model_id"] != "alpha-1" || m["display_name"] != "Alpha One" || m["user_model_provider_id"] != prov.ID.String() {
		t.Errorf("model = %v", m)
	}
	if m["context_window"] != float64(200_000) || m["max_output_tokens"] != float64(8_192) {
		t.Errorf("limits = %v", m)
	}
	caps, _ := m["capabilities"].(map[string]any)
	if caps["streaming"] != true || caps["tool_use"] != true || caps["vision"] != true || caps["thinking"] != false {
		t.Errorf("capabilities = %v", caps)
	}

	if bobs := objects(t, decodeOK(t, callTool(t, f.server, bobCtx, "list_models", nil))["models"]); len(bobs) != 0 {
		t.Errorf("bob sees alice's models: %v", bobs)
	}
}

// --- discover_models ---------------------------------------------------------

func TestDiscoverModels(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	prov := makeProvider(t, f, f.user.ID, registerFakeDriver(t, fakeModels, nil), "main")
	args := map[string]any{"user_model_provider_id": prov.ID.String()}

	wantToolError(t, callTool(t, f.server, f.ctx, "discover_models", map[string]any{"user_model_provider_id": true}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "discover_models", map[string]any{"user_model_provider_id": "nope"}), "invalid")
	wantToolError(t, callTool(t, f.server, f.ctx, "discover_models", map[string]any{"user_model_provider_id": missingUUID}), "not_found")
	wantToolError(t, callTool(t, f.server, bobCtx, "discover_models", args), "not_found")

	byID := func() map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, m := range objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "discover_models", args))["models"]) {
			out[m["model_id"].(string)] = m
		}
		return out
	}
	got := byID()
	if len(got) != 2 {
		t.Fatalf("expected both driver models, got %v", got)
	}
	alpha := got["alpha-1"]
	if alpha["display_name"] != "Alpha One" || alpha["already_enabled"] != false ||
		alpha["context_window"] != float64(200_000) || alpha["max_output_tokens"] != float64(8_192) {
		t.Errorf("alpha-1 = %v", alpha)
	}
	if caps, _ := alpha["capabilities"].(map[string]any); caps["vision"] != true || caps["prompt_caching"] != false {
		t.Errorf("alpha-1 capabilities = %v", alpha["capabilities"])
	}
	if _, ok := got["beta-2"]["context_window"]; ok {
		t.Errorf("unknown limits must be omitted, not zero: %v", got["beta-2"])
	}

	// Discovery is read-only; enabling flips the flag on the next call.
	if _, err := f.queries.GetUserModel(f.ctx, store.GetUserModelParams{UserModelProviderID: prov.ID, ModelID: "alpha-1"}); err == nil {
		t.Fatal("discover_models must not enable anything")
	}
	decodeOK(t, callTool(t, f.server, f.ctx, "enable_models", map[string]any{
		"user_model_provider_id": prov.ID.String(),
		"model_ids":              []string{"alpha-1"},
	}))
	got = byID()
	if got["alpha-1"]["already_enabled"] != true || got["beta-2"]["already_enabled"] != false {
		t.Errorf("already_enabled flags wrong after enabling alpha-1: %v", got)
	}
}

func TestDiscoverModels_DriverFailureIsInBand(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	prov := makeProvider(t, f, f.user.ID, registerFakeDriver(t, nil, errors.New("upstream 503")), "down")
	wantToolError(t, callTool(t, f.server, f.ctx, "discover_models", map[string]any{
		"user_model_provider_id": prov.ID.String(),
	}), "upstream 503")
}

// --- enable_models -----------------------------------------------------------

func TestEnableModels(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	prov := makeProvider(t, f, f.user.ID, registerFakeDriver(t, fakeModels, nil), "main")
	pid := prov.ID.String()

	wantToolError(t, callTool(t, f.server, f.ctx, "enable_models", map[string]any{"user_model_provider_id": pid, "model_ids": "alpha-1"}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "enable_models", map[string]any{"model_ids": []string{"alpha-1"}}), "user_model_provider_id is required")
	wantToolError(t, callTool(t, f.server, f.ctx, "enable_models", map[string]any{"user_model_provider_id": pid}), "model_ids must include at least one entry")
	wantToolError(t, callTool(t, f.server, f.ctx, "enable_models", map[string]any{"user_model_provider_id": missingUUID, "model_ids": []string{"alpha-1"}}), "not_found")
	wantToolError(t, callTool(t, f.server, f.ctx, "enable_models", map[string]any{"user_model_provider_id": pid, "model_ids": []string{"ghost-9"}}), `"ghost-9" is not discoverable`)
	wantToolError(t, callTool(t, f.server, bobCtx, "enable_models", map[string]any{"user_model_provider_id": pid, "model_ids": []string{"alpha-1"}}), "not_found")

	if _, err := f.queries.GetUserModel(f.ctx, store.GetUserModelParams{UserModelProviderID: prov.ID, ModelID: "alpha-1"}); err == nil {
		t.Fatal("a refused enable_models still wrote a row")
	}

	enabled := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "enable_models", map[string]any{
		"user_model_provider_id": pid,
		"model_ids":              []string{"alpha-1", "beta-2"},
	}))["enabled"])
	if len(enabled) != 2 || enabled[0]["model_id"] != "alpha-1" || enabled[1]["model_id"] != "beta-2" {
		t.Fatalf("enabled = %v", enabled)
	}
	if enabled[0]["favorite"] != false || enabled[0]["display_name"] != "Alpha One" {
		t.Errorf("enabled[0] = %v", enabled[0])
	}
	for _, id := range []string{"alpha-1", "beta-2"} {
		row, err := f.queries.GetUserModel(f.ctx, store.GetUserModelParams{UserModelProviderID: prov.ID, ModelID: id})
		if err != nil {
			t.Fatalf("GetUserModel(%s): %v", id, err)
		}
		if !row.Enabled {
			t.Errorf("%s stored but not enabled", id)
		}
	}
}

// --- toggle_user_model_favorite ----------------------------------------------

func TestToggleUserModelFavorite(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	prov := makeProvider(t, f, f.user.ID, registerFakeDriver(t, fakeModels, nil), "main")
	pid := prov.ID.String()
	decodeOK(t, callTool(t, f.server, f.ctx, "enable_models", map[string]any{
		"user_model_provider_id": pid,
		"model_ids":              []string{"alpha-1"},
	}))
	isFavorite := func() bool {
		t.Helper()
		row, err := f.queries.GetUserModel(f.ctx, store.GetUserModelParams{UserModelProviderID: prov.ID, ModelID: "alpha-1"})
		if err != nil {
			t.Fatalf("GetUserModel: %v", err)
		}
		return row.Favorite
	}
	toggle := func(ctx context.Context, args map[string]any) ToolResult {
		return callTool(t, f.server, ctx, "toggle_user_model_favorite", args)
	}

	wantToolError(t, toggle(f.ctx, map[string]any{"user_model_provider_id": pid, "model_id": "alpha-1", "favorite": "yes"}), "invalid arguments")
	wantToolError(t, toggle(f.ctx, map[string]any{"user_model_provider_id": pid, "favorite": true}), "user_model_provider_id and model_id are required")
	wantToolError(t, toggle(f.ctx, map[string]any{"model_id": "alpha-1", "favorite": true}), "user_model_provider_id and model_id are required")
	wantToolError(t, toggle(f.ctx, map[string]any{"user_model_provider_id": pid, "model_id": "beta-2", "favorite": true}), "model not enabled on this provider")
	wantToolError(t, toggle(bobCtx, map[string]any{"user_model_provider_id": pid, "model_id": "alpha-1", "favorite": true}), "not_found")
	if isFavorite() {
		t.Fatal("a refused toggle still set the favorite flag")
	}

	body := decodeOK(t, toggle(f.ctx, map[string]any{"user_model_provider_id": pid, "model_id": "alpha-1", "favorite": true}))
	if m := body["model"].(map[string]any); m["favorite"] != true || m["model_id"] != "alpha-1" {
		t.Errorf("returned model = %v", m)
	}
	if !isFavorite() {
		t.Error("favorite not persisted")
	}

	decodeOK(t, toggle(f.ctx, map[string]any{"user_model_provider_id": pid, "model_id": "alpha-1", "favorite": false}))
	if isFavorite() {
		t.Error("un-favorite not persisted")
	}
}

// --- test_user_model_provider ------------------------------------------------

func TestTestUserModelProvider(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	healthy := makeProvider(t, f, f.user.ID, registerFakeDriver(t, fakeModels, nil), "healthy")
	broken := makeProvider(t, f, f.user.ID, registerFakeDriver(t, nil, errors.New("401 bad key\nsecond line")), "broken")

	wantToolError(t, callTool(t, f.server, f.ctx, "test_user_model_provider", map[string]any{"user_model_provider_id": 1}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "test_user_model_provider", map[string]any{}), "user_model_provider_id is required")
	wantToolError(t, callTool(t, f.server, f.ctx, "test_user_model_provider", map[string]any{"user_model_provider_id": missingUUID}), "not_found")
	wantToolError(t, callTool(t, f.server, bobCtx, "test_user_model_provider", map[string]any{"user_model_provider_id": healthy.ID.String()}), "not_found")

	ok := decodeOK(t, callTool(t, f.server, f.ctx, "test_user_model_provider", map[string]any{"user_model_provider_id": healthy.ID.String()}))
	if ok["ok"] != true || ok["model_count"] != float64(2) {
		t.Errorf("healthy provider result = %v", ok)
	}
	if _, has := ok["error_message"]; has {
		t.Errorf("a passing test must not carry an error_message: %v", ok)
	}
	if _, has := ok["latency_ms"]; !has {
		t.Errorf("latency_ms missing: %v", ok)
	}

	// An unreachable provider is a successful tool call reporting ok=false.
	bad := decodeOK(t, callTool(t, f.server, f.ctx, "test_user_model_provider", map[string]any{"user_model_provider_id": broken.ID.String()}))
	if bad["ok"] != false || bad["error_message"] != "401 bad key" || bad["model_count"] != float64(0) {
		t.Errorf("broken provider result = %v", bad)
	}
}

// --- create_user_model_provider ----------------------------------------------

func TestCreateUserModelProvider_Validation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	typeName := registerFakeDriver(t, nil, nil)
	create := func(ctx context.Context, args map[string]any) ToolResult {
		return callTool(t, f.server, ctx, "create_user_model_provider", args)
	}
	valid := map[string]any{"type": typeName, "label": "Mine"}

	wantToolError(t, create(f.ctx, map[string]any{"type": typeName, "label": 5}), "invalid arguments")
	wantToolError(t, create(f.ctx, map[string]any{"label": "Mine"}), "type is required")
	wantToolError(t, create(f.ctx, map[string]any{"type": typeName}), "label is required")
	wantToolError(t, create(f.ctx, map[string]any{"type": "openai-compatible", "label": "Local"}), "base_url is required for openai-compatible providers")
	wantToolError(t, create(f.ctx, valid), "requires elicitation support")

	ctx, _ := withElicit(f.ctx, elicitStep{err: errors.New("no client attached")})
	wantToolError(t, create(ctx, valid), "elicitation failed: no client attached")

	ctx, _ = withElicit(f.ctx, elicitStep{resp: elicit.Response{Action: elicit.ActionDecline}})
	wantToolError(t, create(ctx, valid), "user declined the secret prompt — provider not created")

	ctx, _ = withElicit(f.ctx, elicitStep{resp: elicit.Response{Action: elicit.ActionCancel}})
	wantToolError(t, create(ctx, valid), "user cancelled the secret prompt — provider not created")

	ctx, _ = withElicit(f.ctx, accept(`"just a string"`))
	wantToolError(t, create(ctx, valid), "decode elicit response")

	ctx, _ = withElicit(f.ctx, accept(`{"api_key":""}`))
	wantToolError(t, create(ctx, valid), "api_key is empty")

	ctx, _ = withElicit(f.ctx, accept(`{"api_key":"sk-x"}`))
	wantToolError(t, create(ctx, map[string]any{"type": "no-such-driver", "label": "Mine"}), "create provider:")

	rows, err := f.queries.ListUserModelProvidersByUser(f.ctx, f.user.ID)
	if err != nil {
		t.Fatalf("ListUserModelProvidersByUser: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("failed creates left %d provider rows", len(rows))
	}
}

func TestCreateUserModelProvider_StoresElicitedKeyWithoutEchoingIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	bob, _ := addUser(t, f, "bob")
	typeName := registerFakeDriver(t, nil, nil)
	const key = "sk-live-do-not-echo"

	ctx, ec := withElicit(f.ctx, accept(`{"api_key":"`+key+`"}`))
	res := callTool(t, f.server, ctx, "create_user_model_provider", map[string]any{
		"type":      typeName,
		"label":     "Work account",
		"base_url":  "https://llm.example.test/v1",
		"preset_id": "groq",
	})
	body := decodeOK(t, res)
	if strings.Contains(resultText(t, res), key) {
		t.Fatalf("API key echoed to the model: %s", resultText(t, res))
	}
	p := body["provider"].(map[string]any)
	if p["type"] != typeName || p["label"] != "Work account" || p["id"] == "" {
		t.Errorf("provider = %v", p)
	}

	rows, err := f.queries.ListUserModelProvidersByUser(f.ctx, f.user.ID)
	if err != nil {
		t.Fatalf("ListUserModelProvidersByUser: %v", err)
	}
	if len(rows) != 1 || rows[0].ID.String() != p["id"] {
		t.Fatalf("expected the one created row, got %+v", rows)
	}
	var cfg map[string]string
	if err := json.Unmarshal(rows[0].ConfigEncrypted, &cfg); err != nil {
		t.Fatalf("stored config: %v", err)
	}
	if cfg["api_key"] != key || cfg["base_url"] != "https://llm.example.test/v1" || cfg["preset_id"] != "groq" || len(cfg) != 3 {
		t.Errorf("stored config = %v", cfg)
	}
	if others, _ := f.queries.ListUserModelProvidersByUser(f.ctx, bob.ID); len(others) != 0 {
		t.Errorf("provider created under the wrong user: %+v", others)
	}

	if len(ec.seen) != 1 {
		t.Fatalf("expected one elicitation, got %d", len(ec.seen))
	}
	if !strings.Contains(ec.seen[0].Message, "Work account") {
		t.Errorf("prompt should name the provider label: %q", ec.seen[0].Message)
	}
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Format string `json:"format"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(ec.seen[0].RequestedSchema, &schema); err != nil {
		t.Fatalf("requested schema: %v", err)
	}
	if schema.Properties["api_key"].Format != "password" || len(schema.Required) != 1 || schema.Required[0] != "api_key" {
		t.Errorf("schema must ask for one password-format api_key: %s", ec.seen[0].RequestedSchema)
	}
}

func TestCreateUserModelProvider_OmitsUnsetOptionalConfig(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx, _ := withElicit(f.ctx, accept(`{"api_key":"sk-min"}`))
	decodeOK(t, callTool(t, f.server, ctx, "create_user_model_provider", map[string]any{
		"type":  registerFakeDriver(t, nil, nil),
		"label": "Minimal",
	}))
	rows, err := f.queries.ListUserModelProvidersByUser(f.ctx, f.user.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v, err = %v", rows, err)
	}
	if got := string(rows[0].ConfigEncrypted); got != `{"api_key":"sk-min"}` {
		t.Errorf("stored config = %s, want only the api_key", got)
	}
}

// --- list_provider_templates -------------------------------------------------

func TestListProviderTemplates_OptionalFields(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	templates := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "list_provider_templates", nil))["templates"])

	var withBase, withoutBase int
	for _, tpl := range templates {
		if tpl["catalog_provider_id"] == "" {
			t.Errorf("template without a catalog id: %v", tpl)
		}
		for _, k := range []string{"api_base", "env_key", "doc_url", "preset_id"} {
			if v, ok := tpl[k]; ok && v == "" {
				t.Errorf("%s present but empty on %v; unset fields must be omitted", k, tpl["name"])
			}
		}
		if _, ok := tpl["api_base"]; ok {
			withBase++
		} else {
			withoutBase++
		}
	}
	if withBase == 0 {
		t.Errorf("expected at least one template with an api_base among %d", len(templates))
	}
	t.Logf("templates: %d with api_base, %d without", withBase, withoutBase)
}

func TestListProviderTypes_IncludesRegisteredDriver(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	typeName := registerFakeDriver(t, nil, nil)
	for _, pt := range objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "list_provider_types", nil))["provider_types"]) {
		if pt["name"] == typeName {
			if pt["stateful"] != false {
				t.Errorf("fake driver reported stateful: %v", pt)
			}
			return
		}
	}
	t.Errorf("registered driver %q missing from list_provider_types", typeName)
}
