package profiles

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/mcpreg"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

func mustMCPServer(t *testing.T, svc *Service, u store.User, req *psmithv1.UpsertMCPServerRequest) *psmithv1.MCPServer {
	t.Helper()
	resp, err := svc.UpsertMCPServer(ctxAs(u), connect.NewRequest(req))
	if err != nil {
		t.Fatalf("UpsertMCPServer(%s): %v", req.Name, err)
	}
	return resp.Msg.Server
}

func mcpServerCount(t *testing.T, q *store.Queries, userID uuid.UUID) int {
	t.Helper()
	rows, err := q.ListUserMCPServers(context.Background(), userID)
	if err != nil {
		t.Fatalf("ListUserMCPServers: %v", err)
	}
	return len(rows)
}

// --- MCP server registry ---------------------------------------------------

func TestMCPServers_UpsertValidation(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	owner := mustCreateUser(t, q, "mcp-val-owner")
	stranger := mustCreateUser(t, q, "mcp-val-stranger")
	existing := mustMCPServer(t, svc, owner, &psmithv1.UpsertMCPServerRequest{Name: "Mine", Transport: "inproc"})

	cases := []struct {
		name   string
		caller store.User
		req    *psmithv1.UpsertMCPServerRequest
		code   connect.Code
	}{
		{"blank name", owner, &psmithv1.UpsertMCPServerRequest{Name: "   ", Transport: "inproc"}, connect.CodeInvalidArgument},
		{"id not a uuid", owner, &psmithv1.UpsertMCPServerRequest{Id: "nope", Name: "x", Transport: "inproc"}, connect.CodeInvalidArgument},
		{"id does not exist", owner, &psmithv1.UpsertMCPServerRequest{Id: uuid.NewString(), Name: "x", Transport: "inproc"}, connect.CodeNotFound},
		{"id belongs to another user", stranger, &psmithv1.UpsertMCPServerRequest{Id: existing.Id, Name: "Stolen", Transport: "inproc"}, connect.CodeNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.UpsertMCPServer(ctxAs(tc.caller), connect.NewRequest(tc.req))
			assertCode(t, err, tc.code)
		})
	}

	rows, err := q.ListUserMCPServers(context.Background(), owner.ID)
	if err != nil {
		t.Fatalf("ListUserMCPServers: %v", err)
	}
	if len(rows) != 1 || rows[0].Name != "Mine" {
		t.Errorf("owner's registry changed: %+v", rows)
	}
	if n := mcpServerCount(t, q, stranger.ID); n != 0 {
		t.Errorf("stranger gained %d servers", n)
	}
}

func TestMCPServers_NameAndFieldsAreTrimmed(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "mcp-trim")
	s := mustMCPServer(t, svc, u, &psmithv1.UpsertMCPServerRequest{
		Name: "  Files  ", Transport: " stdio ", Command: " npx ", Args: "-y\npkg", ToolPrefix: " fs ",
		Env: strPtr("TOKEN=abc"),
	})
	if s.Name != "Files" || s.Transport != "stdio" || s.Command != "npx" || s.ToolPrefix != "fs" {
		t.Errorf("fields not trimmed: %+v", s)
	}
	if !s.HasEnv || s.HasHeaders || s.Args != "-y\npkg" {
		t.Errorf("projection wrong: %+v", s)
	}
	if s.LastTest != nil {
		t.Errorf("a server that was never probed reports a test: %+v", s.LastTest)
	}
}

func TestListPluginTypes_DescribesEachTransport(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "mcp-summary")
	want := map[string]string{
		mustMCPServer(t, svc, u, &psmithv1.UpsertMCPServerRequest{Name: "Local", Transport: "stdio", Command: "npx"}).Id:                  "MCP server · stdio · npx",
		mustMCPServer(t, svc, u, &psmithv1.UpsertMCPServerRequest{Name: "Remote", Transport: "http", Url: "https://mcp.example.test"}).Id: "MCP server · http · https://mcp.example.test",
		mustMCPServer(t, svc, u, &psmithv1.UpsertMCPServerRequest{Name: "Self", Transport: "inproc"}).Id:                                  "MCP server · in-process",
	}

	resp, err := svc.ListPluginTypes(ctxAs(u), connect.NewRequest(&psmithv1.ListPluginTypesRequest{}))
	if err != nil {
		t.Fatalf("ListPluginTypes: %v", err)
	}
	seen := 0
	for _, pt := range resp.Msg.PluginTypes {
		id, ok := strings.CutPrefix(pt.Name, mcpreg.Prefix)
		if !ok {
			continue
		}
		seen++
		if pt.Description != want[id] {
			t.Errorf("%s description = %q want %q", pt.DisplayName, pt.Description, want[id])
		}
		if !pt.GetCapabilities().GetToolProvider() {
			t.Errorf("%s should inherit the mcp plugin's capabilities", pt.DisplayName)
		}
	}
	if seen != len(want) {
		t.Errorf("saw %d registry entries want %d", seen, len(want))
	}
}

func TestMCPServers_Failures(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	svc := NewService(q, pool, crypto.Nop{})
	u := mustCreateUser(t, q, "mcp-faults")
	ctx := ctxAs(u)
	existing := mustMCPServer(t, svc, u, &psmithv1.UpsertMCPServerRequest{Name: "Dead", Transport: "http", Url: "http://127.0.0.1:1/rpc"})
	create := &psmithv1.UpsertMCPServerRequest{Name: "New", Transport: "inproc"}
	update := &psmithv1.UpsertMCPServerRequest{Id: existing.Id, Name: "Renamed", Transport: "inproc"}

	t.Run("list query", func(t *testing.T) {
		_, err := faultSvc(pool, "ListUserMCPServers", 0).ListMCPServers(ctx, connect.NewRequest(&psmithv1.ListMCPServersRequest{}))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	t.Run("insert query", func(t *testing.T) {
		_, err := faultSvc(pool, "InsertUserMCPServer", 0).UpsertMCPServer(ctx, connect.NewRequest(create))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	t.Run("load before update", func(t *testing.T) {
		_, err := faultSvc(pool, "GetUserMCPServer", 0).UpsertMCPServer(ctx, connect.NewRequest(update))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	// The row can be deleted between the load and the write; the write then
	// matches nothing, which the caller should see as not found.
	t.Run("row vanishes before the update lands", func(t *testing.T) {
		gone := NewService(store.New(failOn(pool, "UpdateUserMCPServer", 0, pgx.ErrNoRows)), pool, crypto.Nop{})
		_, err := gone.UpsertMCPServer(ctx, connect.NewRequest(update))
		assertCode(t, err, connect.CodeNotFound)
		if !errors.Is(err, mcpreg.ErrNotFound) {
			t.Errorf("err = %v, want mcpreg.ErrNotFound", err)
		}
	})
	t.Run("encrypt failure stores nothing", func(t *testing.T) {
		_, err := NewService(q, pool, brokenCipher{encrypt: true}).UpsertMCPServer(ctx, connect.NewRequest(create))
		assertCode(t, err, connect.CodeInternal)
		if n := mcpServerCount(t, q, u.ID); n != 1 {
			t.Errorf("registry holds %d rows want 1", n)
		}
	})
	t.Run("delete id not a uuid", func(t *testing.T) {
		_, err := svc.DeleteMCPServer(ctx, connect.NewRequest(&psmithv1.DeleteMCPServerRequest{Id: "nope"}))
		assertCode(t, err, connect.CodeInvalidArgument)
	})
	t.Run("delete query", func(t *testing.T) {
		_, err := faultSvc(pool, "DeleteUserMCPServer", 0).DeleteMCPServer(ctx, connect.NewRequest(&psmithv1.DeleteMCPServerRequest{Id: existing.Id}))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
		if n := mcpServerCount(t, q, u.ID); n != 1 {
			t.Errorf("registry holds %d rows want 1", n)
		}
	})
	t.Run("test id not a uuid", func(t *testing.T) {
		_, err := svc.TestMCPServer(ctx, connect.NewRequest(&psmithv1.TestMCPServerRequest{Id: "nope"}))
		assertCode(t, err, connect.CodeInvalidArgument)
	})
	t.Run("test load query", func(t *testing.T) {
		_, err := faultSvc(pool, "GetUserMCPServer", 0).TestMCPServer(ctx, connect.NewRequest(&psmithv1.TestMCPServerRequest{Id: existing.Id}))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	// Recording the outcome is a convenience for the settings list. Losing
	// it must not turn a completed probe into an RPC failure.
	t.Run("probe result survives a failed record", func(t *testing.T) {
		resp, err := faultSvc(pool, "RecordUserMCPServerTest", 0).TestMCPServer(ctx, connect.NewRequest(&psmithv1.TestMCPServerRequest{Id: existing.Id}))
		if err != nil {
			t.Fatalf("TestMCPServer: %v", err)
		}
		if resp.Msg.Ok || resp.Msg.ErrorMessage == "" {
			t.Errorf("probe of an unreachable server = %+v", resp.Msg)
		}
		row, err := q.GetUserMCPServer(context.Background(), uuid.MustParse(existing.Id))
		if err != nil {
			t.Fatalf("GetUserMCPServer: %v", err)
		}
		if row.LastTestAt != nil {
			t.Error("the record was supposed to fail, yet a test time is stored")
		}
	})

	undecryptable := NewService(q, pool, brokenCipher{decrypt: true})
	t.Run("list decrypt failure", func(t *testing.T) {
		_, err := undecryptable.ListMCPServers(ctx, connect.NewRequest(&psmithv1.ListMCPServersRequest{}))
		assertCode(t, err, connect.CodeInternal)
		if !errors.Is(err, errCipher) {
			t.Errorf("err = %v, want the cipher failure", err)
		}
	})
	t.Run("plugin types decrypt failure", func(t *testing.T) {
		_, err := undecryptable.ListPluginTypes(ctx, connect.NewRequest(&psmithv1.ListPluginTypesRequest{}))
		assertCode(t, err, connect.CodeInternal)
	})
	t.Run("test decrypt failure", func(t *testing.T) {
		_, err := undecryptable.TestMCPServer(ctx, connect.NewRequest(&psmithv1.TestMCPServerRequest{Id: existing.Id}))
		assertCode(t, err, connect.CodeInternal)
	})
}

func TestMCPServers_UndecodableSpec(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "mcp-garbled")
	row, err := q.InsertUserMCPServer(context.Background(), store.InsertUserMCPServerParams{
		ID: uuid.New(), UserID: u.ID, Name: "Garbled", ConfigEncrypted: []byte(`{"transport":`),
	})
	if err != nil {
		t.Fatalf("InsertUserMCPServer: %v", err)
	}

	_, err = svc.ListMCPServers(ctxAs(u), connect.NewRequest(&psmithv1.ListMCPServersRequest{}))
	assertCode(t, err, connect.CodeInternal)
	if err == nil || !strings.Contains(err.Error(), "decode user_mcp_servers."+row.ID.String()) {
		t.Errorf("err = %v, want it to name the row", err)
	}

	// An empty stored spec is not an error: it decodes to the zero spec.
	spec, err := decodeMCPSpec(crypto.Nop{}, store.UserMcpServer{ID: uuid.New(), ConfigEncrypted: []byte{}})
	if err != nil || spec != (mcpreg.SpecConfig{}) {
		t.Errorf("empty spec = (%+v, %v), want the zero value", spec, err)
	}
}

// --- system profile seeding ------------------------------------------------

func templateWithPlugins(t *testing.T) SystemProfileTemplate {
	t.Helper()
	for _, tpl := range SystemProfileTemplates {
		for _, sp := range tpl.Plugins {
			if !isTrivialConfig(sp.Config) && tpl.WelcomeMessage != "" {
				return tpl
			}
		}
	}
	t.Fatal("no shipped template has both a welcome message and a non-trivial plugin config")
	return SystemProfileTemplate{}
}

func pluginConfigs(t *testing.T, q *store.Queries, profileID uuid.UUID) map[string]string {
	t.Helper()
	rows, err := q.ListProfilePlugins(context.Background(), profileID)
	if err != nil {
		t.Fatalf("ListProfilePlugins: %v", err)
	}
	out := map[string]string{}
	for _, r := range rows {
		cfg := r.ConfigEncrypted
		if cfg == nil {
			cfg = r.Config
		}
		out[r.PluginName] = string(cfg)
	}
	return out
}

func TestBackfillSystemProfiles_SeedsEveryUser(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	ctx := context.Background()
	users := []store.User{mustCreateUser(t, q, "backfill-a"), mustCreateUser(t, q, "backfill-b")}

	if err := BackfillSystemProfiles(ctx, pool, q, crypto.Nop{}); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	for _, u := range users {
		if names := profileNames(t, q, u.ID); len(names) != len(SystemProfileTemplates) {
			t.Errorf("%s has %v, want %d templates", u.Username, names, len(SystemProfileTemplates))
		}
		row, err := q.GetUserByID(ctx, u.ID)
		if err != nil {
			t.Fatalf("GetUserByID: %v", err)
		}
		if !row.SystemProfilesSeeded {
			t.Errorf("%s not marked as seeded", u.Username)
		}
	}
}

func TestBackfillSystemProfiles_Failures(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	u := mustCreateUser(t, q, "backfill-fail")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	err := BackfillSystemProfiles(cancelled, pool, q, crypto.Nop{})
	if err == nil || !strings.Contains(err.Error(), "backfill system profiles: list") {
		t.Errorf("err = %v, want the list failure", err)
	}

	// One user failing to seed is logged and skipped so startup continues.
	if err := BackfillSystemProfiles(context.Background(), closedPool(t, pool), q, crypto.Nop{}); err != nil {
		t.Errorf("a per-user failure should not fail the backfill: %v", err)
	}
	if names := profileNames(t, q, u.ID); len(names) != 0 {
		t.Errorf("profiles appeared despite the failed seed: %v", names)
	}
	row, err := q.GetUserByID(context.Background(), u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if row.SystemProfilesSeeded {
		t.Error("user marked seeded although the seed failed")
	}
}

func TestSeedSystemProfiles_Failures(t *testing.T) {
	t.Parallel()
	pool, q, user := newSeedingFixture(t)
	ctx := context.Background()

	err := SeedSystemProfiles(ctx, closedPool(t, pool), q, crypto.Nop{}, user.ID)
	if err == nil || !strings.Contains(err.Error(), "begin tx") {
		t.Errorf("closed pool err = %v, want a begin tx error", err)
	}

	// A user id with no row trips the profile's foreign key on the first
	// template.
	err = SeedSystemProfiles(ctx, pool, q, crypto.Nop{}, uuid.New())
	if err == nil || !strings.Contains(err.Error(), SystemProfileTemplates[0].Name) {
		t.Errorf("unknown user err = %v, want it to name the first template", err)
	}

	// A failure partway through rolls the whole seed back.
	err = SeedSystemProfiles(ctx, pool, q, brokenCipher{encrypt: true}, user.ID)
	if !errors.Is(err, errCipher) {
		t.Errorf("err = %v, want the cipher failure", err)
	}
	if names := profileNames(t, q, user.ID); len(names) != 0 {
		t.Errorf("a failed seed left %v behind", names)
	}
	row, err := q.GetUserByID(ctx, user.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if row.SystemProfilesSeeded {
		t.Error("user marked seeded although the seed failed")
	}
}

func TestSeedSystemProfiles_ExistingProfileGetsWelcomeAndRepairOnly(t *testing.T) {
	t.Parallel()
	pool, q, user := newSeedingFixture(t)
	ctx := context.Background()
	tpl := templateWithPlugins(t)

	// The user already has a profile by the template's name, from before
	// welcome messages existed and with the plugin rows an older seed wrote.
	mine, err := q.CreateProfile(ctx, store.CreateProfileParams{
		ID: uuid.New(), UserID: user.ID, Name: tpl.Name, SystemMessage: strPtr("my own prompt"),
	})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	var repairable, customised string
	for i, sp := range tpl.Plugins {
		if repairable == "" && !isTrivialConfig(sp.Config) {
			repairable = sp.Name
			mustAttachPlugin(t, q, mine.ID, int32(i), sp.Name, `{}`)
			continue
		}
		customised = sp.Name
		mustAttachPlugin(t, q, mine.ID, int32(i), sp.Name, `{"edited_by_user":true}`)
	}
	var wantRepaired string
	for _, sp := range tpl.Plugins {
		if sp.Name == repairable {
			wantRepaired = string(sp.Config)
		}
	}

	if err := SeedSystemProfiles(ctx, pool, q, crypto.Nop{}, user.ID); err != nil {
		t.Fatalf("seed: %v", err)
	}

	rows, err := q.ListProfilesByUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("ListProfilesByUser: %v", err)
	}
	if len(rows) != len(SystemProfileTemplates) {
		t.Errorf("user has %d profiles, want %d: the existing one must not be duplicated", len(rows), len(SystemProfileTemplates))
	}
	got := mustGetProfile(t, q, mine.ID)
	if got.SystemMessage == nil || *got.SystemMessage != "my own prompt" {
		t.Errorf("system message was overwritten: %v", got.SystemMessage)
	}
	if got.WelcomeMessage == nil || *got.WelcomeMessage != tpl.WelcomeMessage {
		t.Errorf("welcome message not backfilled: %v", got.WelcomeMessage)
	}
	cfgs := pluginConfigs(t, q, mine.ID)
	if cfgs[repairable] != wantRepaired {
		t.Errorf("%s config = %q, want the template's %q", repairable, cfgs[repairable], wantRepaired)
	}
	if customised != "" && cfgs[customised] != `{"edited_by_user":true}` {
		t.Errorf("%s config = %q, a config the user edited must be left alone", customised, cfgs[customised])
	}

	// A welcome message the user wrote survives the next pass.
	custom := "my own welcome"
	if err := q.UpdateProfileWelcomeMessage(ctx, store.UpdateProfileWelcomeMessageParams{ID: mine.ID, WelcomeMessage: &custom}); err != nil {
		t.Fatalf("set welcome: %v", err)
	}
	if err := SeedSystemProfiles(ctx, pool, q, crypto.Nop{}, user.ID); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	if got := mustGetProfile(t, q, mine.ID); got.WelcomeMessage == nil || *got.WelcomeMessage != custom {
		t.Errorf("custom welcome message overwritten: %v", got.WelcomeMessage)
	}
}

func TestRepairSystemProfilePluginConfigs(t *testing.T) {
	t.Parallel()
	pool, q, user := newSeedingFixture(t)
	ctx := context.Background()
	want := json.RawMessage(`{"system_prefix":"from template"}`)
	tpl := SystemProfileTemplate{Name: "T", Plugins: []SystemProfilePlugin{
		{Name: "text_injector", Config: want},
		{Name: "lettered_choices", Config: json.RawMessage(`{}`)},
	}}

	setLegacyPlaintext := func(t *testing.T, profileID uuid.UUID, cfg string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`UPDATE profile_plugins SET config = $2::jsonb, config_encrypted = NULL WHERE profile_id = $1 AND plugin_name = 'text_injector'`,
			profileID, cfg); err != nil {
			t.Fatalf("write legacy config: %v", err)
		}
	}
	newProfile := func(t *testing.T, injectorCfg string) uuid.UUID {
		t.Helper()
		p := mustProfile(t, q, user.ID, "repair-"+uuid.NewString()[:8], nil)
		mustAttachPlugin(t, q, p.ID, 0, "text_injector", injectorCfg)
		mustAttachPlugin(t, q, p.ID, 1, "lettered_choices", `{}`)
		mustAttachPlugin(t, q, p.ID, 2, "basic_grounding", `{}`)
		return p.ID
	}

	t.Run("empty config is replaced and other rows are not", func(t *testing.T) {
		id := newProfile(t, "sealed: {} ")
		if err := repairSystemProfilePluginConfigs(ctx, q, markingCipher{}, id, tpl); err != nil {
			t.Fatalf("repair: %v", err)
		}
		cfgs := pluginConfigs(t, q, id)
		if cfgs["text_injector"] != "sealed:"+string(want) {
			t.Errorf("text_injector = %q, want the sealed template config", cfgs["text_injector"])
		}
		if cfgs["lettered_choices"] != `{}` || cfgs["basic_grounding"] != `{}` {
			t.Errorf("rows the template has nothing for were touched: %v", cfgs)
		}
	})
	t.Run("edited config is kept", func(t *testing.T) {
		id := newProfile(t, `{"system_prefix":"mine"}`)
		if err := repairSystemProfilePluginConfigs(ctx, q, crypto.Nop{}, id, tpl); err != nil {
			t.Fatalf("repair: %v", err)
		}
		if got := pluginConfigs(t, q, id)["text_injector"]; got != `{"system_prefix":"mine"}` {
			t.Errorf("text_injector = %q", got)
		}
	})
	t.Run("legacy plaintext empty config is replaced", func(t *testing.T) {
		id := newProfile(t, `{}`)
		setLegacyPlaintext(t, id, `{}`)
		if err := repairSystemProfilePluginConfigs(ctx, q, crypto.Nop{}, id, tpl); err != nil {
			t.Fatalf("repair: %v", err)
		}
		if got := pluginConfigs(t, q, id)["text_injector"]; got != string(want) {
			t.Errorf("text_injector = %q want %q", got, want)
		}
	})
	t.Run("legacy plaintext edited config is kept", func(t *testing.T) {
		id := newProfile(t, `{}`)
		setLegacyPlaintext(t, id, `{"system_prefix": "mine"}`)
		if err := repairSystemProfilePluginConfigs(ctx, q, crypto.Nop{}, id, tpl); err != nil {
			t.Fatalf("repair: %v", err)
		}
		rows, err := q.ListProfilePlugins(ctx, id)
		if err != nil {
			t.Fatalf("ListProfilePlugins: %v", err)
		}
		if rows[0].ConfigEncrypted != nil {
			t.Errorf("an edited legacy config was overwritten with %q", rows[0].ConfigEncrypted)
		}
	})
	t.Run("config that cannot be decrypted is kept", func(t *testing.T) {
		id := newProfile(t, `{}`)
		if err := repairSystemProfilePluginConfigs(ctx, q, brokenCipher{decrypt: true}, id, tpl); err != nil {
			t.Fatalf("repair: %v", err)
		}
		if got := pluginConfigs(t, q, id)["text_injector"]; got != `{}` {
			t.Errorf("text_injector = %q, an unreadable row must not be overwritten", got)
		}
	})
	t.Run("template without configs to apply reads nothing", func(t *testing.T) {
		faulty := store.New(failOn(pool, "ListProfilePlugins", 0, errInjected))
		for name, empty := range map[string]SystemProfileTemplate{
			"no plugins":      {Name: "E"},
			"trivial configs": {Name: "E", Plugins: []SystemProfilePlugin{{Name: "text_injector"}, {Name: "mcp", Config: json.RawMessage(`{}`)}}},
		} {
			if err := repairSystemProfilePluginConfigs(ctx, faulty, crypto.Nop{}, uuid.New(), empty); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	t.Run("failures", func(t *testing.T) {
		id := newProfile(t, `{}`)
		err := repairSystemProfilePluginConfigs(ctx, store.New(failOn(pool, "ListProfilePlugins", 0, errInjected)), crypto.Nop{}, id, tpl)
		assertInjected(t, err)
		err = repairSystemProfilePluginConfigs(ctx, store.New(failOn(pool, "UpdateProfilePluginConfig", 0, errInjected)), crypto.Nop{}, id, tpl)
		assertInjected(t, err)
		err = repairSystemProfilePluginConfigs(ctx, q, brokenCipher{encrypt: true}, id, tpl)
		if !errors.Is(err, errCipher) || !strings.Contains(err.Error(), "text_injector") {
			t.Errorf("err = %v, want the cipher failure naming text_injector", err)
		}
		if got := pluginConfigs(t, q, id)["text_injector"]; got != `{}` {
			t.Errorf("text_injector = %q after three failed repairs", got)
		}
	})
}

func TestIsTrivialConfig(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{
		"":           true,
		" \n\t":      true,
		"{}":         true,
		" { } ":      true,
		`{"a":1}`:    false,
		"[]":         false,
		"not json":   false,
		`{"a":null}`: false,
	} {
		if got := isTrivialConfig([]byte(in)); got != want {
			t.Errorf("isTrivialConfig(%q) = %v want %v", in, got, want)
		}
	}
}

func TestInsertSystemProfile(t *testing.T) {
	t.Parallel()
	pool, q, user := newSeedingFixture(t)
	ctx := context.Background()

	inTx := func(t *testing.T, fn func(qtx *store.Queries) error) error {
		t.Helper()
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return fn(q.WithTx(tx)) })
	}
	tpl := func(name string, plugins ...SystemProfilePlugin) SystemProfileTemplate {
		return SystemProfileTemplate{Name: name, Description: "d", SystemMessage: "s", Plugins: plugins}
	}

	t.Run("no welcome message stores null", func(t *testing.T) {
		err := inTx(t, func(qtx *store.Queries) error {
			return insertSystemProfile(ctx, qtx, markingCipher{}, user.ID, tpl("Plain",
				SystemProfilePlugin{Name: "text_injector", Config: json.RawMessage(`{"system_prefix":"x"}`)},
				SystemProfilePlugin{Name: "lettered_choices"},
			))
		})
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
		rows, err := q.ListProfilesByUser(ctx, user.ID)
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows = %d (err %v)", len(rows), err)
		}
		if rows[0].WelcomeMessage != nil || rows[0].Description != "d" || rows[0].SystemMessage == nil || *rows[0].SystemMessage != "s" {
			t.Errorf("row = %+v", rows[0])
		}
		plugins, err := q.ListProfilePlugins(ctx, rows[0].ID)
		if err != nil || len(plugins) != 2 {
			t.Fatalf("plugins = %d (err %v)", len(plugins), err)
		}
		if string(plugins[0].ConfigEncrypted) != `sealed:{"system_prefix":"x"}` {
			t.Errorf("config stored as %q", plugins[0].ConfigEncrypted)
		}
		if plugins[1].ConfigEncrypted != nil {
			t.Errorf("a plugin with no config stored %q", plugins[1].ConfigEncrypted)
		}
	})

	failures := []struct {
		name string
		q    func(pgx.Tx) *store.Queries
		ciph crypto.Cipher
		tpl  SystemProfileTemplate
		want string
	}{
		{"unknown plugin", nil, crypto.Nop{}, tpl("F1", SystemProfilePlugin{Name: "no_such_plugin"}), "plugin[0] no_such_plugin"},
		{"config the plugin rejects", nil, crypto.Nop{}, tpl("F2", SystemProfilePlugin{Name: "brave_search", Config: json.RawMessage(`{"safesearch":"sometimes"}`)}), "plugin[0] brave_search"},
		{"encrypt", nil, brokenCipher{encrypt: true}, tpl("F3", SystemProfilePlugin{Name: "text_injector", Config: json.RawMessage(`{"system_prefix":"x"}`)}), "encrypt"},
		{"create profile", func(tx pgx.Tx) *store.Queries { return store.New(failOn(tx, "CreateProfile", 0, errInjected)) }, crypto.Nop{}, tpl("F4"), "create profile"},
		{"insert plugin", func(tx pgx.Tx) *store.Queries { return store.New(failOn(tx, "InsertProfilePlugin", 0, errInjected)) }, crypto.Nop{}, tpl("F5", SystemProfilePlugin{Name: "text_injector"}), "insert"},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				qtx := q.WithTx(tx)
				if tc.q != nil {
					qtx = tc.q(tx)
				}
				return insertSystemProfile(ctx, qtx, tc.ciph, user.ID, tc.tpl)
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			if _, lookupErr := findProfileByName(ctx, pool, user.ID, tc.tpl.Name); !errors.Is(lookupErr, pgx.ErrNoRows) {
				t.Errorf("profile %s exists after a failed insert (lookup err %v)", tc.tpl.Name, lookupErr)
			}
		})
	}
}

func findProfileByName(ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID, name string) (uuid.UUID, error) {
	var id uuid.UUID
	err := pool.QueryRow(ctx, `SELECT id FROM profiles WHERE user_id = $1 AND name = $2`, userID, name).Scan(&id)
	return id, err
}
