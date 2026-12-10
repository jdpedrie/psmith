package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/elicit"
	"github.com/jdpedrie/psmith/server/store"
)

const missingUUID = "0190a000-0000-7000-8000-000000000001"

// --- list_profiles / get_profile ---------------------------------------------

func TestListProfiles_OnlyTheCallersProfiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")

	createProfile(t, f, f.ctx, map[string]any{"name": "Mine", "description": "d", "parent_only": true})
	createProfile(t, f, bobCtx, map[string]any{"name": "Bob's"})

	mine := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "list_profiles", nil))["profiles"])
	if len(mine) != 1 {
		t.Fatalf("expected 1 profile for the caller, got %d: %v", len(mine), mine)
	}
	p := mine[0]
	if p["name"] != "Mine" || p["description"] != "d" || p["parent_only"] != true || p["favorite"] != false {
		t.Errorf("summary fields wrong: %v", p)
	}
	if _, ok := p["system_message"]; ok {
		t.Errorf("summary must stay lean, got detail fields: %v", p)
	}

	bobs := objects(t, decodeOK(t, callTool(t, f.server, bobCtx, "list_profiles", nil))["profiles"])
	if len(bobs) != 1 || bobs[0]["name"] != "Bob's" {
		t.Errorf("bob should see only his own profile, got %v", bobs)
	}
}

func TestGetProfile_Validation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	wantToolError(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{"id": 7}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{}), "id is required")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{"id": "not-a-uuid"}), "invalid id")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{"id": missingUUID}), "not_found")
}

func TestGetProfile_CrossUserLooksLikeNotFound(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	id := createProfile(t, f, f.ctx, map[string]any{"name": "Private", "system_message": "top secret"})

	res := callTool(t, f.server, bobCtx, "get_profile", map[string]any{"id": id, "resolve": true})
	wantToolError(t, res, "not_found")
	if strings.Contains(resultText(t, res), "top secret") {
		t.Errorf("another user's system message leaked: %s", resultText(t, res))
	}
}

func TestGetProfile_ResolveFillsInheritedFields(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	parent := createProfile(t, f, f.ctx, map[string]any{
		"name":                 "Parent",
		"system_message":       "parent system",
		"default_user_message": "parent hello",
		"compression_guide":    "parent guide",
	})
	child := createProfile(t, f, f.ctx, map[string]any{"name": "Child", "parent_profile_id": parent})

	// Without resolve: the literal row, inherited fields absent.
	body := decodeOK(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{"id": child}))
	literal := body["profile"].(map[string]any)
	if literal["parent_profile_id"] != parent {
		t.Errorf("parent_profile_id = %v, want %s", literal["parent_profile_id"], parent)
	}
	if _, ok := literal["system_message"]; ok {
		t.Errorf("literal child must not carry the inherited system message: %v", literal)
	}
	if _, ok := body["resolved"]; ok {
		t.Errorf("resolved view returned without resolve:true: %v", body)
	}

	body = decodeOK(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{"id": child, "resolve": true}))
	resolved, ok := body["resolved"].(map[string]any)
	if !ok {
		t.Fatalf("resolve:true returned no resolved view: %v", body)
	}
	if resolved["system_message"] != "parent system" ||
		resolved["default_user_message"] != "parent hello" ||
		resolved["compression_guide"] != "parent guide" {
		t.Errorf("resolved view did not inherit from the parent: %v", resolved)
	}
	if resolved["name"] != "Child" {
		t.Errorf("resolved name = %v, want the child's own", resolved["name"])
	}
}

func TestGetProfile_DefaultSettings(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	prov := makeProvider(t, f, f.user.ID, registerFakeDriver(t, nil, nil), "main")
	provID, model, thinking := prov.ID.String(), "alpha-1", true

	created, err := f.server.profilesSvc.CreateProfile(f.ctx, connect.NewRequest(&psmithv1.CreateProfileRequest{
		Name: "With defaults",
		DefaultSettings: &psmithv1.ProfileDefaults{
			DefaultProviderId:        &provID,
			DefaultModelId:           &model,
			IncludeThinkingInHistory: &thinking,
		},
	}))
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	bare := createProfile(t, f, f.ctx, map[string]any{"name": "Bare"})

	body := decodeOK(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{"id": created.Msg.GetProfile().GetId()}))
	ds, ok := body["profile"].(map[string]any)["default_settings"].(map[string]any)
	if !ok {
		t.Fatalf("default_settings missing: %v", body)
	}
	if ds["default_provider_id"] != provID || ds["default_model_id"] != model || ds["include_thinking_in_history"] != true {
		t.Errorf("default_settings = %v", ds)
	}

	body = decodeOK(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{"id": bare}))
	if _, ok := body["profile"].(map[string]any)["default_settings"]; ok {
		t.Errorf("a profile with no defaults must omit default_settings: %v", body)
	}
}

// --- create_profile ----------------------------------------------------------

func TestCreateProfile_Validation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	wantToolError(t, callTool(t, f.server, f.ctx, "create_profile", map[string]any{"name": []string{"x"}}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "create_profile", map[string]any{"description": "no name"}), "name is required")
	wantToolError(t, callTool(t, f.server, f.ctx, "create_profile", map[string]any{"name": "x", "parent_profile_id": "nope"}), "parent_profile_id")

	listed := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "list_profiles", nil))["profiles"])
	if len(listed) != 0 {
		t.Errorf("rejected creates must not persist anything, found %v", listed)
	}
}

func TestCreateProfile_PersistsEveryField(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	parent := createProfile(t, f, f.ctx, map[string]any{"name": "Parent"})
	id := createProfile(t, f, f.ctx, map[string]any{
		"name":                 "Full",
		"description":          "everything set",
		"parent_profile_id":    parent,
		"system_message":       "sys",
		"default_user_message": "hello",
		"compression_guide":    "guide",
		"favorite":             true,
		"parent_only":          true,
	})

	p := getProfileProto(t, f, f.ctx, id)
	if p.GetName() != "Full" || p.GetDescription() != "everything set" ||
		p.GetParentProfileId() != parent || p.GetSystemMessage() != "sys" ||
		p.GetDefaultUserMessage() != "hello" || p.GetCompressionGuide() != "guide" ||
		!p.GetFavorite() || !p.GetParentOnly() {
		t.Errorf("stored profile does not match the arguments: %+v", p)
	}
}

func TestCreateProfile_CannotParentOntoAnotherUsersProfile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	alices := createProfile(t, f, f.ctx, map[string]any{"name": "Alice's", "system_message": "alice only"})

	res := callTool(t, f.server, bobCtx, "create_profile", map[string]any{"name": "Leech", "parent_profile_id": alices})
	if !res.IsError {
		t.Fatalf("parenting onto a foreign profile must be refused, got %s", resultText(t, res))
	}
	bobs := objects(t, decodeOK(t, callTool(t, f.server, bobCtx, "list_profiles", nil))["profiles"])
	if len(bobs) != 0 {
		t.Errorf("refused create still left a row: %v", bobs)
	}
}

// --- update_profile ----------------------------------------------------------

func TestUpdateProfile_Validation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	wantToolError(t, callTool(t, f.server, f.ctx, "update_profile", map[string]any{"id": "x", "favorite": "yes"}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "update_profile", map[string]any{"name": "x"}), "id is required")
	wantToolError(t, callTool(t, f.server, f.ctx, "update_profile", map[string]any{"id": "nope", "name": "x"}), "invalid id")
	wantToolError(t, callTool(t, f.server, f.ctx, "update_profile", map[string]any{"id": missingUUID, "name": "x"}), "not_found")
}

func TestUpdateProfile_ChangesOnlyNamedFields(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	parent := createProfile(t, f, f.ctx, map[string]any{"name": "Parent"})
	id := createProfile(t, f, f.ctx, map[string]any{
		"name":              "Before",
		"system_message":    "keep me",
		"compression_guide": "old guide",
	})

	body := decodeOK(t, callTool(t, f.server, f.ctx, "update_profile", map[string]any{
		"id":                   id,
		"name":                 "After",
		"description":          "now described",
		"parent_profile_id":    parent,
		"default_user_message": "hi",
		"compression_guide":    "new guide",
		"favorite":             true,
		"parent_only":          true,
	}))
	if got := body["profile"].(map[string]any)["name"]; got != "After" {
		t.Errorf("returned name = %v", got)
	}

	p := getProfileProto(t, f, f.ctx, id)
	if p.GetName() != "After" || p.GetDescription() != "now described" ||
		p.GetParentProfileId() != parent || p.GetDefaultUserMessage() != "hi" ||
		p.GetCompressionGuide() != "new guide" || !p.GetFavorite() || !p.GetParentOnly() {
		t.Errorf("update not persisted: %+v", p)
	}
	if p.GetSystemMessage() != "keep me" {
		t.Errorf("unnamed field was changed: system_message = %q", p.GetSystemMessage())
	}
}

func TestUpdateProfile_ClearFieldsRevertsToInherited(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	parent := createProfile(t, f, f.ctx, map[string]any{"name": "Parent"})
	id := createProfile(t, f, f.ctx, map[string]any{
		"name":              "Child",
		"parent_profile_id": parent,
		"system_message":    "own",
	})

	decodeOK(t, callTool(t, f.server, f.ctx, "update_profile", map[string]any{
		"id":           id,
		"clear_fields": []string{"system_message", "parent_profile_id"},
	}))

	p := getProfileProto(t, f, f.ctx, id)
	if p.SystemMessage != nil {
		t.Errorf("system_message should be cleared, got %q", p.GetSystemMessage())
	}
	if p.ParentProfileId != nil {
		t.Errorf("parent should be detached, got %q", p.GetParentProfileId())
	}
}

func TestUpdateProfile_CrossUserRefusedAndUnchanged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	id := createProfile(t, f, f.ctx, map[string]any{"name": "Alice's", "system_message": "original"})

	wantToolError(t, callTool(t, f.server, bobCtx, "update_profile", map[string]any{
		"id":             id,
		"name":           "Hijacked",
		"system_message": "pwned",
	}), "not_found")

	p := getProfileProto(t, f, f.ctx, id)
	if p.GetName() != "Alice's" || p.GetSystemMessage() != "original" {
		t.Errorf("another user's update landed: %+v", p)
	}
}

// --- registered_plugins ------------------------------------------------------

func TestRegisteredPlugins_DescribesConfigSchema(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	types := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "registered_plugins", nil))["plugin_types"])

	var brave map[string]any
	for _, pt := range types {
		if pt["name"] == "brave_search" {
			brave = pt
		}
	}
	if brave == nil {
		t.Fatalf("brave_search not listed among %d plugin types", len(types))
	}
	if brave["display_name"] != "Brave Search" || brave["description"] == "" {
		t.Errorf("display fields: %v", brave)
	}
	caps, ok := brave["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("capabilities missing: %v", brave)
	}
	if caps["tool_provider"] != true || caps["configurable"] != true || caps["system_prompter"] != false {
		t.Errorf("capabilities = %v", caps)
	}

	fields := map[string]map[string]any{}
	for _, cf := range objects(t, brave["config_fields"]) {
		fields[cf["name"].(string)] = cf
	}
	key := fields["api_key"]
	if key == nil || key["global"] != true || key["required"] != true {
		t.Errorf("api_key must be advertised as a required global: %v", key)
	}
	if _, ok := key["options"]; ok {
		t.Errorf("a text field must not carry options: %v", key)
	}
	safe := fields["safesearch"]
	if safe == nil {
		t.Fatalf("safesearch field missing: %v", fields)
	}
	if safe["default_json"] != `"moderate"` {
		t.Errorf("safesearch default_json = %v", safe["default_json"])
	}
	var values []string
	for _, o := range objects(t, safe["options"]) {
		values = append(values, o["value"].(string)+"="+o["label"].(string))
	}
	if strings.Join(values, ",") != "off=Off,moderate=Moderate,strict=Strict" {
		t.Errorf("safesearch options = %v", values)
	}
	if safe["global"] != false || safe["type"] == "" {
		t.Errorf("safesearch flags: %v", safe)
	}
}

// --- get_profile_plugins / set_profile_plugins -------------------------------

func TestProfilePlugins_Validation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P"})

	wantToolError(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{"profile_id": 1}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{}), "profile_id is required")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{"profile_id": "nope"}), "invalid profile_id")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{"profile_id": missingUUID}), "not_found")

	set := func(args map[string]any) ToolResult { return callTool(t, f.server, f.ctx, "set_profile_plugins", args) }
	wantToolError(t, set(map[string]any{"profile_id": id, "plugins": "all of them"}), "invalid arguments")
	wantToolError(t, set(map[string]any{"plugins": []any{}}), "profile_id is required")
	wantToolError(t, set(map[string]any{"profile_id": missingUUID, "plugins": []any{}}), "not_found")
	wantToolError(t, set(map[string]any{"profile_id": id, "plugins": []any{
		map[string]any{"plugin_name": "text_injector", "config_json": "{}"},
		map[string]any{"config_json": "{}"},
	}}), "plugins[1].plugin_name is required")
	wantToolError(t, set(map[string]any{"profile_id": id, "plugins": []any{
		map[string]any{"plugin_name": "text_injector", "config_json": "{not json"},
	}}), `plugins[0].config_json is not valid JSON: "{not json"`)
	wantToolError(t, set(map[string]any{"profile_id": id, "plugins": []any{
		map[string]any{"plugin_name": "no_such_plugin", "config_json": "{}"},
	}}), "no_such_plugin")
	wantToolError(t, set(map[string]any{"profile_id": id, "plugins": []any{
		map[string]any{"plugin_name": "lettered_choices", "config_json": `{"keep_last_n":-1}`},
	}}), "keep_last_n must be >= 0")

	rows, err := f.queries.ListProfilePlugins(f.ctx, uuid.MustParse(id))
	if err != nil {
		t.Fatalf("ListProfilePlugins: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("rejected calls must not attach anything, found %d rows", len(rows))
	}
}

func TestSetProfilePlugins_ReplacesPipelineInOrder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P"})

	empty := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{"profile_id": id}))["plugins"])
	if len(empty) != 0 {
		t.Fatalf("new profile should have no plugins, got %v", empty)
	}

	set := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "set_profile_plugins", map[string]any{
		"profile_id": id,
		"plugins": []any{
			map[string]any{"plugin_name": "text_injector", "config_json": `{"system_prefix":"FIRST"}`},
			// An omitted config_json stands for "{}".
			map[string]any{"plugin_name": "lettered_choices"},
		},
	}))["plugins"])
	if len(set) != 2 {
		t.Fatalf("expected 2 plugins echoed, got %v", set)
	}

	got := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{"profile_id": id}))["plugins"])
	if len(got) != 2 {
		t.Fatalf("expected 2 stored plugins, got %v", got)
	}
	if got[0]["plugin_name"] != "text_injector" || got[1]["plugin_name"] != "lettered_choices" {
		t.Errorf("execution order not preserved: %v", got)
	}
	if got[0]["ordinal"].(float64) >= got[1]["ordinal"].(float64) {
		t.Errorf("ordinals must increase with position: %v", got)
	}
	if cfg, _ := got[0]["config"].(map[string]any); cfg["system_prefix"] != "FIRST" {
		t.Errorf("config not decoded to an object: %v", got[0])
	}
	if cfg, ok := got[1]["config"].(map[string]any); !ok || len(cfg) != 0 {
		t.Errorf("omitted config_json should store {}: %v", got[1])
	}

	// A second call replaces rather than appends; an empty list clears.
	decodeOK(t, callTool(t, f.server, f.ctx, "set_profile_plugins", map[string]any{
		"profile_id": id,
		"plugins":    []any{map[string]any{"plugin_name": "basic_grounding", "config_json": "{}"}},
	}))
	rows, err := f.queries.ListProfilePlugins(f.ctx, uuid.MustParse(id))
	if err != nil {
		t.Fatalf("ListProfilePlugins: %v", err)
	}
	if len(rows) != 1 || rows[0].PluginName != "basic_grounding" {
		t.Errorf("replace left %+v", rows)
	}
	decodeOK(t, callTool(t, f.server, f.ctx, "set_profile_plugins", map[string]any{"profile_id": id, "plugins": []any{}}))
	rows, err = f.queries.ListProfilePlugins(f.ctx, uuid.MustParse(id))
	if err != nil {
		t.Fatalf("ListProfilePlugins: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("empty list should clear the pipeline, left %+v", rows)
	}
}

func TestProfilePlugins_CrossUserRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	id := createProfile(t, f, f.ctx, map[string]any{"name": "Alice's"})
	decodeOK(t, callTool(t, f.server, f.ctx, "set_profile_plugins", map[string]any{
		"profile_id": id,
		"plugins":    []any{map[string]any{"plugin_name": "text_injector", "config_json": `{"system_prefix":"alice"}`}},
	}))

	wantToolError(t, callTool(t, f.server, bobCtx, "get_profile_plugins", map[string]any{"profile_id": id}), "not_found")
	wantToolError(t, callTool(t, f.server, bobCtx, "set_profile_plugins", map[string]any{
		"profile_id": id,
		"plugins":    []any{},
	}), "not_found")

	rows, err := f.queries.ListProfilePlugins(f.ctx, uuid.MustParse(id))
	if err != nil {
		t.Fatalf("ListProfilePlugins: %v", err)
	}
	if len(rows) != 1 || rows[0].PluginName != "text_injector" {
		t.Errorf("another user's set_profile_plugins changed the pipeline: %+v", rows)
	}
}

func TestGetProfilePlugins_NonJSONAndEmptyConfig(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P"})
	pid := uuid.MustParse(id)
	for i, cfg := range [][]byte{[]byte("not json at all"), nil} {
		if _, err := f.queries.InsertProfilePlugin(f.ctx, store.InsertProfilePluginParams{
			ProfileID:       pid,
			Ordinal:         int32(i),
			PluginName:      "text_injector",
			ConfigEncrypted: cfg,
		}); err != nil {
			t.Fatalf("InsertProfilePlugin: %v", err)
		}
	}

	got := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{"profile_id": id}))["plugins"])
	if len(got) != 2 {
		t.Fatalf("expected 2 plugins, got %v", got)
	}
	if got[0]["config_raw"] != "not json at all" {
		t.Errorf("non-JSON config should surface as config_raw: %v", got[0])
	}
	if _, ok := got[0]["config"]; ok {
		t.Errorf("non-JSON config must not also claim a decoded config: %v", got[0])
	}
	if cfg, ok := got[1]["config"].(map[string]any); !ok || len(cfg) != 0 {
		t.Errorf("empty config should read as {}: %v", got[1])
	}
}

// --- user plugin settings ----------------------------------------------------

func storedPluginSettings(t *testing.T, f *fixture, userID uuid.UUID, plugin string) map[string]any {
	t.Helper()
	row, err := f.queries.GetUserPluginSettings(f.ctx, store.GetUserPluginSettingsParams{UserID: userID, PluginName: plugin})
	if err != nil {
		t.Fatalf("GetUserPluginSettings: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(row.ConfigEncrypted, &out); err != nil {
		t.Fatalf("stored settings are not JSON: %v (%s)", err, row.ConfigEncrypted)
	}
	return out
}

func TestGetUserPluginSettings(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")

	wantToolError(t, callTool(t, f.server, f.ctx, "get_user_plugin_settings", map[string]any{"plugin_name": 3}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_user_plugin_settings", map[string]any{}), "plugin_name is required")

	body := decodeOK(t, callTool(t, f.server, f.ctx, "get_user_plugin_settings", map[string]any{"plugin_name": "text_injector"}))
	if cfg, ok := body["config"].(map[string]any); !ok || len(cfg) != 0 || body["plugin_name"] != "text_injector" {
		t.Errorf("unset settings should read as {}: %v", body)
	}

	decodeOK(t, callTool(t, f.server, f.ctx, "upsert_user_plugin_settings", map[string]any{
		"plugin_name": "text_injector",
		"config_json": `{"system_suffix":"alice-wide"}`,
	}))
	body = decodeOK(t, callTool(t, f.server, f.ctx, "get_user_plugin_settings", map[string]any{"plugin_name": "text_injector"}))
	if cfg, _ := body["config"].(map[string]any); cfg["system_suffix"] != "alice-wide" {
		t.Errorf("stored settings not returned: %v", body)
	}

	// Settings are per user: bob sees nothing of alice's.
	body = decodeOK(t, callTool(t, f.server, bobCtx, "get_user_plugin_settings", map[string]any{"plugin_name": "text_injector"}))
	if cfg, ok := body["config"].(map[string]any); !ok || len(cfg) != 0 {
		t.Errorf("bob read alice's plugin settings: %v", body)
	}
}

func TestUpsertUserPluginSettings_Validation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	call := func(ctx context.Context, args map[string]any) ToolResult {
		return callTool(t, f.server, ctx, "upsert_user_plugin_settings", args)
	}
	secret := []any{map[string]any{"field": "api_key", "prompt": "Brave key"}}

	wantToolError(t, call(f.ctx, map[string]any{"plugin_name": "brave_search", "secret_field_names": "api_key"}), "invalid arguments")
	wantToolError(t, call(f.ctx, map[string]any{"config_json": "{}"}), "plugin_name is required")
	wantToolError(t, call(f.ctx, map[string]any{"plugin_name": "brave_search", "config_json": "{oops"}), "config_json is not valid JSON")
	wantToolError(t, call(f.ctx, map[string]any{"plugin_name": "brave_search", "config_json": "[1,2]"}), "config_json must be a JSON object")
	wantToolError(t, call(f.ctx, map[string]any{"plugin_name": "no_such_plugin", "config_json": "{}"}), "no_such_plugin")
	wantToolError(t, call(f.ctx, map[string]any{"plugin_name": "brave_search", "secret_field_names": secret}),
		"requires elicitation support")

	ctx, _ := withElicit(f.ctx)
	wantToolError(t, call(ctx, map[string]any{
		"plugin_name":        "brave_search",
		"secret_field_names": []any{map[string]any{"prompt": "no field"}},
	}), "secret_field_names[*].field is required")

	ctx, _ = withElicit(f.ctx, elicitStep{err: errors.New("stream closed")})
	wantToolError(t, call(ctx, map[string]any{"plugin_name": "brave_search", "secret_field_names": secret}),
		"elicitation failed: stream closed")

	ctx, _ = withElicit(f.ctx, elicitStep{resp: elicit.Response{Action: elicit.ActionDecline}})
	wantToolError(t, call(ctx, map[string]any{"plugin_name": "brave_search", "secret_field_names": secret}),
		"user declined the secret prompt — settings not saved")

	ctx, _ = withElicit(f.ctx, elicitStep{resp: elicit.Response{Action: elicit.ActionCancel}})
	wantToolError(t, call(ctx, map[string]any{"plugin_name": "brave_search", "secret_field_names": secret}),
		"user cancelled the secret prompt — settings not saved")

	ctx, _ = withElicit(f.ctx, elicitStep{resp: elicit.Response{Action: elicit.Action("timeout")}})
	wantToolError(t, call(ctx, map[string]any{"plugin_name": "brave_search", "secret_field_names": secret}),
		"user did not accept the secret prompt — settings not saved")

	ctx, _ = withElicit(f.ctx, accept(`["not","an","object"]`))
	wantToolError(t, call(ctx, map[string]any{"plugin_name": "brave_search", "secret_field_names": secret}),
		"decode elicit response")

	ctx, _ = withElicit(f.ctx, accept(`{"api_key":""}`))
	wantToolError(t, call(ctx, map[string]any{"plugin_name": "brave_search", "secret_field_names": secret}),
		"elicited value for api_key was empty")

	if _, err := f.queries.GetUserPluginSettings(f.ctx, store.GetUserPluginSettingsParams{UserID: f.user.ID, PluginName: "brave_search"}); err == nil {
		t.Error("a failed upsert must not leave a settings row behind")
	}
}

func TestUpsertUserPluginSettings_ElicitsSecretsAndNeverEchoesThem(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const secretValue = "BSA-super-secret-token"

	ctx, ec := withElicit(f.ctx, accept(`{"api_key":"`+secretValue+`"}`))
	res := callTool(t, f.server, ctx, "upsert_user_plugin_settings", map[string]any{
		"plugin_name":        "brave_search",
		"config_json":        `{"default_count":7}`,
		"secret_field_names": []any{map[string]any{"field": "api_key", "prompt": `Brave "Search" key`}},
	})
	body := decodeOK(t, res)
	if strings.Contains(resultText(t, res), secretValue) {
		t.Fatalf("secret value echoed to the model: %s", resultText(t, res))
	}
	var stored []string
	for _, v := range body["stored_fields"].([]any) {
		stored = append(stored, v.(string))
	}
	sort.Strings(stored)
	if strings.Join(stored, ",") != "api_key,default_count" || body["plugin_name"] != "brave_search" {
		t.Errorf("stored_fields = %v, plugin_name = %v", stored, body["plugin_name"])
	}

	got := storedPluginSettings(t, f, f.user.ID, "brave_search")
	if got["api_key"] != secretValue || got["default_count"] != float64(7) {
		t.Errorf("stored config = %v", got)
	}

	if len(ec.seen) != 1 {
		t.Fatalf("expected exactly one elicitation, got %d", len(ec.seen))
	}
	req := ec.seen[0]
	if !strings.HasPrefix(req.Message, `Brave "Search" key`) {
		t.Errorf("prompt message = %q", req.Message)
	}
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type        string `json:"type"`
			Format      string `json:"format"`
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(req.RequestedSchema, &schema); err != nil {
		t.Fatalf("requested schema is not valid JSON (quotes in the prompt must be escaped): %v\n%s", err, req.RequestedSchema)
	}
	prop := schema.Properties["api_key"]
	if prop.Format != "password" || prop.Type != "string" || prop.Description != `Brave "Search" key` {
		t.Errorf("schema property = %+v", prop)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "api_key" {
		t.Errorf("schema required = %v", schema.Required)
	}
}

func TestUpsertUserPluginSettings_PromptDefaultsToFieldName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx, ec := withElicit(f.ctx, accept(`{"api_key":"k"}`))
	// "null" is valid JSON that decodes to a nil map; the secret still needs
	// somewhere to land.
	decodeOK(t, callTool(t, f.server, ctx, "upsert_user_plugin_settings", map[string]any{
		"plugin_name":        "brave_search",
		"config_json":        "null",
		"secret_field_names": []any{map[string]any{"field": "api_key"}},
	}))
	if len(ec.seen) != 1 || !strings.HasPrefix(ec.seen[0].Message, "api_key ") {
		t.Errorf("prompt should fall back to the field name, got %+v", ec.seen)
	}
	if got := storedPluginSettings(t, f, f.user.ID, "brave_search"); got["api_key"] != "k" || len(got) != 1 {
		t.Errorf("stored config = %v", got)
	}
}

func TestUpsertUserPluginSettings_NoSecretsNeedsNoElicitation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	body := decodeOK(t, callTool(t, f.server, f.ctx, "upsert_user_plugin_settings", map[string]any{
		"plugin_name": "text_injector",
	}))
	if fields := body["stored_fields"].([]any); len(fields) != 0 {
		t.Errorf("stored_fields = %v, want none", fields)
	}
	if got := storedPluginSettings(t, f, f.user.ID, "text_injector"); len(got) != 0 {
		t.Errorf("omitted config_json should store {}, got %v", got)
	}
}

func TestJSONEscape(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"plain":       "plain",
		`say "hi"`:    `say \"hi\"`,
		`back\slash`:  `back\\slash`,
		"line\nbreak": `line\nbreak`,
		"":            "",
	} {
		if got := jsonEscape(in); got != want {
			t.Errorf("jsonEscape(%q) = %q, want %q", in, got, want)
		}
	}
}
