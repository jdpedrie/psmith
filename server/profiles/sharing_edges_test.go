package profiles

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/mcpreg"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

func mustProviderOfType(t *testing.T, q *store.Queries, userID uuid.UUID, typ string) store.UserModelProvider {
	t.Helper()
	id := uuid.New()
	p, err := q.CreateUserModelProvider(context.Background(), store.CreateUserModelProviderParams{
		ID:              id,
		UserID:          userID,
		Type:            typ,
		Label:           typ + " " + id.String()[:8],
		ConfigEncrypted: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("CreateUserModelProvider(%s): %v", typ, err)
	}
	return p
}

func mustSetParent(t *testing.T, q *store.Queries, id uuid.UUID, parent uuid.UUID) {
	t.Helper()
	if err := q.UpdateProfileParentProfileID(context.Background(), store.UpdateProfileParentProfileIDParams{ID: id, ParentProfileID: &parent}); err != nil {
		t.Fatalf("set parent: %v", err)
	}
}

func profileNames(t *testing.T, q *store.Queries, userID uuid.UUID) []string {
	t.Helper()
	rows, err := q.ListProfilesByUser(context.Background(), userID)
	if err != nil {
		t.Fatalf("ListProfilesByUser: %v", err)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Name)
	}
	sort.Strings(out)
	return out
}

func exportReq(id string, preserve bool) *connect.Request[psmithv1.ExportProfileRequest] {
	return connect.NewRequest(&psmithv1.ExportProfileRequest{ProfileId: id, PreserveChain: preserve})
}

// --- export ----------------------------------------------------------------

func TestExport_RejectsUnwalkableChains(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "exp-chains")
	ctx := ctxAs(u)

	_, err := svc.ExportProfile(ctx, exportReq("not-a-uuid", false))
	assertCode(t, err, connect.CodeInvalidArgument)

	a := mustProfile(t, q, u.ID, "a", nil)
	b := mustProfile(t, q, u.ID, "b", &a.ID)
	mustSetParent(t, q, a.ID, b.ID)
	for _, preserve := range []bool{false, true} {
		_, err = svc.ExportProfile(ctx, exportReq(b.ID.String(), preserve))
		assertCode(t, err, connect.CodeFailedPrecondition)
		if !errors.Is(err, ErrCycle) {
			t.Errorf("preserve=%v: err = %v, want ErrCycle", preserve, err)
		}
	}

	cur := mustProfile(t, q, u.ID, "depth-0", nil)
	for i := 1; i <= MaxParentDepth+1; i++ {
		cur = mustProfile(t, q, u.ID, fmt.Sprintf("depth-%d", i), &cur.ID)
	}
	_, err = svc.ExportProfile(ctx, exportReq(cur.ID.String(), true))
	assertCode(t, err, connect.CodeFailedPrecondition)
	if !errors.Is(err, ErrTooDeep) {
		t.Errorf("err = %v, want ErrTooDeep", err)
	}
}

// A parent owned by someone else should be impossible, and the chain walk
// exists so that if it happens anyway the other user's profile stays out of
// a chain-preserving bundle.
func TestExport_PreservedChainStopsAtForeignParent(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	owner := mustCreateUser(t, q, "exp-owner")
	other := mustCreateUser(t, q, "exp-other")

	foreign, err := q.CreateProfile(context.Background(), store.CreateProfileParams{
		ID: uuid.New(), UserID: other.ID, Name: "Theirs", SystemMessage: strPtr("the other user's private prompt"),
	})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	mid := mustProfile(t, q, owner.ID, "Mid", nil)
	mustSetParent(t, q, mid.ID, foreign.ID)
	leaf := mustProfile(t, q, owner.ID, "Leaf", &mid.ID)

	bundle := decodeForTest(t, mustExport(t, svc, ctxAs(owner), leaf.ID, true).Payload)
	if len(bundle.Profiles) != 2 {
		t.Fatalf("bundle carries %d profiles, want the two owned ones", len(bundle.Profiles))
	}
	root, child := bundle.Profiles[0], bundle.Profiles[1]
	if root.Name != "Mid" || child.Name != "Leaf" {
		t.Errorf("order = %q, %q; want root first", root.Name, child.Name)
	}
	if root.ParentRef != "" {
		t.Errorf("the owned root points at %q; the foreign parent must not be referenced", root.ParentRef)
	}
	if child.ParentRef != root.Ref {
		t.Errorf("child parent_ref = %q want %q", child.ParentRef, root.Ref)
	}
	for _, bp := range bundle.Profiles {
		if bp.GetSystemMessage() != "" {
			t.Errorf("%s carries a system message it never had: %q", bp.Name, bp.GetSystemMessage())
		}
	}
}

func TestExport_ModelsTravelAsDriverTypeAndModelID(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	sender := mustCreateUser(t, q, "exp-models-src")
	recipient := mustCreateUser(t, q, "exp-models-dst")
	ctx := context.Background()

	anthropic := mustProviderOfType(t, q, sender.ID, "anthropic")
	openai := mustProviderOfType(t, q, sender.ID, "openai")
	mode := compressionModeAppend
	defaults, err := defaultsToJSON(&psmithv1.ProfileDefaults{
		DefaultProviderId:        strPtr(anthropic.ID.String()),
		DefaultModelId:           strPtr("big-model"),
		IncludeThinkingInHistory: boolPtr(true),
		CallSettings:             &psmithv1.CallSettings{Temperature: f64(0.4)},
	})
	if err != nil {
		t.Fatalf("defaultsToJSON: %v", err)
	}
	p, err := q.CreateProfile(ctx, store.CreateProfileParams{
		ID:                    uuid.New(),
		UserID:                sender.ID,
		Name:                  "Modelled",
		CompressionMode:       &mode,
		CompressionProviderID: &openai.ID,
		CompressionModelID:    strPtr("small-model"),
		TitleProviderID:       &openai.ID,
		TitleModelID:          strPtr("title-model"),
		DefaultSettings:       defaults,
	})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}

	payload := mustExport(t, svc, ctxAs(sender), p.ID, false).Payload
	bp := decodeForTest(t, payload).Profiles[0]
	for label, pair := range map[string]struct {
		got          *psmithv1.ModelRef
		typ, modelID string
	}{
		"default":     {bp.DefaultModel, "anthropic", "big-model"},
		"compression": {bp.CompressionModel, "openai", "small-model"},
		"title":       {bp.TitleModel, "openai", "title-model"},
	} {
		if pair.got.GetProviderType() != pair.typ || pair.got.GetModelId() != pair.modelID {
			t.Errorf("%s model = %v want %s/%s", label, pair.got, pair.typ, pair.modelID)
		}
	}
	if strings.Contains(string(payload), anthropic.ID.String()) || strings.Contains(string(payload), openai.ID.String()) {
		t.Error("the bundle carries one of the sender's provider ids")
	}
	if bp.GetCompressionMode() != psmithv1.CompressionMode_COMPRESSION_MODE_APPEND {
		t.Errorf("compression_mode = %v want APPEND", bp.GetCompressionMode())
	}
	if bp.GetCallSettings().GetTemperature() != 0.4 || !bp.GetIncludeThinkingInHistory() {
		t.Errorf("defaults lost: call_settings=%v include_thinking=%v", bp.CallSettings, bp.IncludeThinkingInHistory)
	}

	// The recipient has two anthropic providers and no openai one. The
	// lowest id wins so repeated imports land on the same provider.
	r1 := mustProviderOfType(t, q, recipient.ID, "anthropic")
	r2 := mustProviderOfType(t, q, recipient.ID, "anthropic")
	wantProvider := r1.ID.String()
	if r2.ID.String() < wantProvider {
		wantProvider = r2.ID.String()
	}

	resp, err := svc.ImportProfile(ctxAs(recipient), connect.NewRequest(&psmithv1.ImportProfileRequest{Payload: payload}))
	if err != nil {
		t.Fatalf("ImportProfile: %v", err)
	}
	got := resp.Msg.Profiles[0]
	if got.GetDefaultSettings().GetDefaultProviderId() != wantProvider || got.GetDefaultSettings().GetDefaultModelId() != "big-model" {
		t.Errorf("default model = %v, want provider %s with big-model", got.DefaultSettings, wantProvider)
	}
	if got.GetDefaultSettings().GetCallSettings().GetTemperature() != 0.4 {
		t.Errorf("call settings lost on import: %v", got.DefaultSettings)
	}
	if got.CompressionProviderId != nil || got.CompressionModelId != nil || got.TitleProviderId != nil || got.TitleModelId != nil {
		t.Errorf("models whose driver the recipient lacks must stay unset: %+v", got)
	}
	if got.GetCompressionMode() != psmithv1.CompressionMode_COMPRESSION_MODE_APPEND {
		t.Errorf("imported compression_mode = %v want APPEND", got.GetCompressionMode())
	}
	var missing []string
	for _, w := range resp.Msg.Warnings {
		if w.Kind == psmithv1.ImportWarningKind_IMPORT_WARNING_KIND_PROVIDER_MISSING {
			missing = append(missing, w.Message)
			if w.Subject != "openai" {
				t.Errorf("warning subject = %q want openai", w.Subject)
			}
		}
	}
	if len(missing) != 2 || !sort.StringsAreSorted(missing) {
		t.Errorf("want two sorted provider warnings (compression, title), got %q", missing)
	}

	// With an openai provider in place, those two resolve as well.
	ro := mustProviderOfType(t, q, recipient.ID, "openai")
	again, err := svc.ImportProfile(ctxAs(recipient), connect.NewRequest(&psmithv1.ImportProfileRequest{Payload: payload}))
	if err != nil {
		t.Fatalf("second ImportProfile: %v", err)
	}
	g2 := again.Msg.Profiles[0]
	if g2.GetCompressionProviderId() != ro.ID.String() || g2.GetCompressionModelId() != "small-model" ||
		g2.GetTitleProviderId() != ro.ID.String() || g2.GetTitleModelId() != "title-model" {
		t.Errorf("compression/title models not resolved: %+v", g2)
	}
	if g2.Name != "Modelled (2)" {
		t.Errorf("second import name = %q want Modelled (2)", g2.Name)
	}
}

func TestExport_UnresolvableModelsAreLeftUnset(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "exp-nomodel")
	other := mustCreateUser(t, q, "exp-nomodel-other")
	theirs := mustProviderOfType(t, q, other.ID, "anthropic")

	for name, providerID := range map[string]string{
		"not a uuid":         "garbage",
		"provider deleted":   uuid.NewString(),
		"another user's row": theirs.ID.String(),
	} {
		t.Run(name, func(t *testing.T) {
			defaults, err := defaultsToJSON(&psmithv1.ProfileDefaults{DefaultProviderId: &providerID, DefaultModelId: strPtr("m")})
			if err != nil {
				t.Fatalf("defaultsToJSON: %v", err)
			}
			p, err := q.CreateProfile(context.Background(), store.CreateProfileParams{
				ID: uuid.New(), UserID: u.ID, Name: "p-" + name, DefaultSettings: defaults,
			})
			if err != nil {
				t.Fatalf("CreateProfile: %v", err)
			}
			bp := decodeForTest(t, mustExport(t, svc, ctxAs(u), p.ID, false).Payload).Profiles[0]
			if bp.DefaultModel != nil {
				t.Errorf("default_model = %v, want it unset", bp.DefaultModel)
			}
		})
	}
}

func TestExport_DropsMCPReferencesItCannotName(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "exp-mcp-drop")
	other := mustCreateUser(t, q, "exp-mcp-other")
	theirs, err := q.InsertUserMCPServer(context.Background(), store.InsertUserMCPServerParams{
		ID: uuid.New(), UserID: other.ID, Name: "TheirServer", ConfigEncrypted: []byte(`{"transport":"inproc"}`),
	})
	if err != nil {
		t.Fatalf("InsertUserMCPServer: %v", err)
	}

	p := mustProfile(t, q, u.ID, "p", nil)
	mustAttachPlugin(t, q, p.ID, 0, mcpreg.Prefix+"not-a-uuid", `{}`)
	mustAttachPlugin(t, q, p.ID, 1, mcpreg.RefName(uuid.New()), `{}`)
	mustAttachPlugin(t, q, p.ID, 2, mcpreg.RefName(theirs.ID), `{}`)
	mustAttachPlugin(t, q, p.ID, 3, "text_injector", `{"system_prefix":"kept"}`)

	out := mustExport(t, svc, ctxAs(u), p.ID, false)
	bp := decodeForTest(t, out.Payload).Profiles[0]
	if len(bp.Plugins) != 1 || bp.Plugins[0].PluginName != "text_injector" {
		t.Errorf("plugins = %v, want only text_injector", bp.Plugins)
	}
	if strings.Contains(string(out.Payload), "TheirServer") {
		t.Error("another user's MCP server name reached the bundle")
	}
	if len(out.Notices) != 0 {
		t.Errorf("dropped references should not produce notices: %q", out.Notices)
	}
}

func TestExport_UninspectableConfigIsDroppedWhole(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "exp-unknown")
	p := mustProfile(t, q, u.ID, "p", nil)
	mustAttachPlugin(t, q, p.ID, 0, "plugin_from_another_build", `{"token":"tok-secret"}`)
	mustAttachPlugin(t, q, p.ID, 1, "brave_search", `api_key=BSA-secret`)

	out := mustExport(t, svc, ctxAs(u), p.ID, false)
	if strings.Contains(string(out.Payload), "tok-secret") || strings.Contains(string(out.Payload), "BSA-secret") {
		t.Fatal("a config that could not be inspected was exported")
	}
	bp := decodeForTest(t, out.Payload).Profiles[0]
	for _, pl := range bp.Plugins {
		if len(pl.Config) != 0 {
			t.Errorf("%s config = %q, want it empty", pl.PluginName, pl.Config)
		}
	}
	want := []string{
		"plugin_from_another_build: all settings not included",
		"Brave Search: all settings not included",
	}
	for _, w := range want {
		found := false
		for _, n := range out.Notices {
			found = found || strings.HasPrefix(n, w)
		}
		if !found {
			t.Errorf("no notice starting %q in %q", w, out.Notices)
		}
	}
}

func TestStripNonExportableKeys(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, plugin, config string
		wantConfig           string
		wantRemoved          []string
	}{
		{"no config", "brave_search", "", "", nil},
		{"nothing blocked is present", "brave_search", `{"default_count":3}`, `{"default_count":3}`, nil},
		{"plugin declares nothing blocked", "text_injector", `{"system_prefix":"x"}`, `{"system_prefix":"x"}`, nil},
		{"global key removed", "brave_search", `{"api_key":"k","default_count":3}`, `{"default_count":3}`, []string{"API key"}},
		{"unregistered plugin", "plugin_from_another_build", `{"a":1}`, "", []string{"all settings"}},
		{"unparseable config", "brave_search", `{"api_key":`, "", []string{"all settings"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, removed, err := stripNonExportableKeys(tc.plugin, []byte(tc.config))
			if err != nil {
				t.Fatalf("strip: %v", err)
			}
			if string(got) != tc.wantConfig {
				t.Errorf("config = %q want %q", got, tc.wantConfig)
			}
			if strings.Join(removed, "|") != strings.Join(tc.wantRemoved, "|") {
				t.Errorf("removed = %q want %q", removed, tc.wantRemoved)
			}
		})
	}
}

func TestExport_FlattenedPluginsSortByOrdinalThenName(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "exp-order")
	parent := mustProfile(t, q, u.ID, "parent", nil)
	child := mustProfile(t, q, u.ID, "child", &parent.ID)
	mustAttachPlugin(t, q, parent.ID, 0, "text_injector", `{}`)
	mustAttachPlugin(t, q, child.ID, 0, "lettered_choices", `{}`)
	mustAttachPlugin(t, q, child.ID, 1, "basic_grounding", `{}`)

	bp := decodeForTest(t, mustExport(t, svc, ctxAs(u), child.ID, false).Payload).Profiles[0]
	var got []string
	for _, pl := range bp.Plugins {
		got = append(got, pl.PluginName)
	}
	if want := "lettered_choices,text_injector,basic_grounding"; strings.Join(got, ",") != want {
		t.Errorf("plugin order = %v want %s", got, want)
	}
}

// A disabled row is a subtraction: it removes the plugin for the profile that
// carries it and for everything it would have inherited, and it never travels
// in a flattened bundle itself.
func TestExport_FlattenedDisabledRowSubtractsInheritedPlugin(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "exp-disabled")
	grand := mustProfile(t, q, u.ID, "grand", nil)
	parent := mustProfile(t, q, u.ID, "parent", &grand.ID)
	child := mustProfile(t, q, u.ID, "child", &parent.ID)
	mustAttachPlugin(t, q, grand.ID, 0, "text_injector", `{"system_prefix":"grand"}`)
	mustAttachPlugin(t, q, parent.ID, 0, "text_injector", `{"system_prefix":"parent"}`)
	mustAttachPlugin(t, q, parent.ID, 1, "lettered_choices", `{}`)
	if _, err := q.InsertProfilePlugin(context.Background(), store.InsertProfilePluginParams{
		ProfileID: child.ID, Ordinal: 0, PluginName: "text_injector", Disabled: true,
	}); err != nil {
		t.Fatalf("InsertProfilePlugin: %v", err)
	}

	bp := decodeForTest(t, mustExport(t, svc, ctxAs(u), child.ID, false).Payload).Profiles[0]
	if len(bp.Plugins) != 1 || bp.Plugins[0].PluginName != "lettered_choices" {
		t.Errorf("plugins = %v, want only lettered_choices", bp.Plugins)
	}

	// From the parent's point of view nothing is disabled, and its own row
	// beats the grandparent's.
	pp := decodeForTest(t, mustExport(t, svc, ctxAs(u), parent.ID, false).Payload).Profiles[0]
	ti := pluginByName(pp, "text_injector")
	if ti == nil || string(ti.Config) != `{"system_prefix":"parent"}` {
		t.Errorf("parent's text_injector = %v, want its own config", ti)
	}
}

func TestExport_Failures(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	u := mustCreateUser(t, q, "exp-faults")
	parent := mustProfile(t, q, u.ID, "parent", nil)
	child := mustProfile(t, q, u.ID, "child", &parent.ID)
	mustAttachPlugin(t, q, child.ID, 0, "text_injector", `{"system_prefix":"x"}`)
	ctx := ctxAs(u)

	cases := []struct {
		name, query string
		skip        int
		profile     uuid.UUID
		preserve    bool
	}{
		{"parent load in the chain walk", "GetProfileByID", 1, child.ID, true},
		{"own plugin rows", "ListProfilePlugins", 0, child.ID, true},
		// Reads before the merged walk: ownership fetch, then nothing else
		// for a root profile, so the second read is the walk's own.
		{"profile load in the merged walk", "GetProfileByID", 1, parent.ID, false},
		{"merged plugin rows", "ListProfilePlugins", 0, child.ID, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := faultSvc(pool, tc.query, tc.skip).ExportProfile(ctx, exportReq(tc.profile.String(), tc.preserve))
			assertCode(t, err, connect.CodeInternal)
			assertInjected(t, err)
		})
	}

	for _, preserve := range []bool{false, true} {
		t.Run(fmt.Sprintf("undecryptable config preserve=%v", preserve), func(t *testing.T) {
			svc := NewService(q, pool, brokenCipher{decrypt: true})
			_, err := svc.ExportProfile(ctx, exportReq(child.ID.String(), preserve))
			assertCode(t, err, connect.CodeInternal)
			if !errors.Is(err, errCipher) {
				t.Errorf("err = %v, want the cipher failure", err)
			}
		})
	}
}

func TestBundleTextHelpers(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"My Cool Profile!": "my-cool-profile.psmithprofile",
		"***":              "profile.psmithprofile",
		"":                 "profile.psmithprofile",
	} {
		if got := bundleFilename(in); got != want {
			t.Errorf("bundleFilename(%q) = %q want %q", in, got, want)
		}
	}
	for want, items := range map[string][]string{
		"":            nil,
		"a":           {"a"},
		"a and b":     {"a", "b"},
		"a, b and c":  {"a", "b", "c"},
		"a, b, c and": {"a", "b", "c", ""},
	} {
		if got := strings.TrimSpace(humanList(items)); got != want {
			t.Errorf("humanList(%q) = %q want %q", items, got, want)
		}
	}
	if got := dedupe([]string{"x", "y", "x"}); strings.Join(got, ",") != "x,y" {
		t.Errorf("dedupe = %q", got)
	}
	if dedupe(nil) != nil {
		t.Error("dedupe(nil) should stay nil")
	}
	if got := displayNameOf("plugin_from_another_build"); got != "plugin_from_another_build" {
		t.Errorf("displayNameOf fallback = %q", got)
	}
	if got := displayNameOf("brave_search"); got != "Brave Search" {
		t.Errorf("displayNameOf(brave_search) = %q", got)
	}
}

// --- import ----------------------------------------------------------------

func importReq(payload []byte, dryRun bool) *connect.Request[psmithv1.ImportProfileRequest] {
	return connect.NewRequest(&psmithv1.ImportProfileRequest{Payload: payload, DryRun: dryRun})
}

func TestImport_RejectsUnreadablePayloads(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "imp-bad")

	_, err := svc.ImportProfile(ctxAs(u), importReq([]byte("just some file"), false))
	assertCode(t, err, connect.CodeInvalidArgument)
	if err == nil || !strings.Contains(err.Error(), "bad header") {
		t.Errorf("err = %v, want the bad header message", err)
	}

	truncated := append(append([]byte{}, bundleMagic...), 0x0a, 0x7f, 0x01)
	_, err = svc.ImportProfile(ctxAs(u), importReq(truncated, false))
	assertCode(t, err, connect.CodeInvalidArgument)
	if err == nil || !strings.Contains(err.Error(), "corrupt or truncated") {
		t.Errorf("err = %v, want the corrupt bundle message", err)
	}

	if names := profileNames(t, q, u.ID); len(names) != 0 {
		t.Errorf("unreadable payloads created %v", names)
	}
}

// A dry run never opens a transaction, so it works without a pool; a real
// import does not.
func TestImport_PoolRequirement(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	u := mustCreateUser(t, q, "imp-pool")
	payload := mustPack(t, &psmithv1.ProfileBundle{
		Version:  bundleVersion,
		Profiles: []*psmithv1.BundledProfile{{Ref: "a", Name: "One"}},
	})

	noPool := NewService(q, nil, crypto.Nop{})
	if _, err := noPool.ImportProfile(ctxAs(u), importReq(payload, true)); err != nil {
		t.Errorf("dry run without a pool: %v", err)
	}
	_, err := noPool.ImportProfile(ctxAs(u), importReq(payload, false))
	assertCode(t, err, connect.CodeUnimplemented)

	_, err = NewService(q, closedPool(t, pool), crypto.Nop{}).ImportProfile(ctxAs(u), importReq(payload, false))
	assertCode(t, err, connect.CodeInternal)

	if names := profileNames(t, q, u.ID); len(names) != 0 {
		t.Errorf("failed imports created %v", names)
	}
}

func TestImport_ResolverQueryFaults(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	u := mustCreateUser(t, q, "imp-faults")
	payload := mustPack(t, &psmithv1.ProfileBundle{
		Version:  bundleVersion,
		Profiles: []*psmithv1.BundledProfile{{Ref: "a", Name: "One"}},
	})
	for _, query := range []string{"ListUserModelProvidersByUser", "ListUserMCPServers", "ListProfilesByUser"} {
		t.Run(query, func(t *testing.T) {
			_, err := faultSvc(pool, query, 0).ImportProfile(ctxAs(u), importReq(payload, true))
			assertCode(t, err, connect.CodeInternal)
			assertInjected(t, err)
		})
	}
}

// Each of these fails on the second profile or on a plugin row, after the
// first profile was already inserted inside the transaction.
func TestImport_FailureMidBundleLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	u := mustCreateUser(t, q, "imp-atomic")
	good := &psmithv1.BundledProfile{Ref: "a", Name: "First"}

	cases := []struct {
		name   string
		cipher crypto.Cipher
		second *psmithv1.BundledProfile
		code   connect.Code
	}{
		{
			name:   "unspecified compression mode",
			cipher: crypto.Nop{},
			second: &psmithv1.BundledProfile{Ref: "b", Name: "Second", CompressionMode: modePtr(psmithv1.CompressionMode_COMPRESSION_MODE_UNSPECIFIED)},
			code:   connect.CodeInvalidArgument,
		},
		{
			name:   "plugin config cannot be sealed",
			cipher: brokenCipher{encrypt: true},
			second: &psmithv1.BundledProfile{Ref: "b", Name: "Second", Plugins: []*psmithv1.BundledPlugin{
				{PluginName: "text_injector", Config: []byte(`{"system_prefix":"x"}`)},
			}},
			code: connect.CodeInternal,
		},
		{
			name:   "two plugins claim one ordinal",
			cipher: crypto.Nop{},
			second: &psmithv1.BundledProfile{Ref: "b", Name: "Second", Plugins: []*psmithv1.BundledPlugin{
				{PluginName: "text_injector", Ordinal: 0},
				{PluginName: "lettered_choices", Ordinal: 0},
			}},
			code: connect.CodeInternal,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := mustPack(t, &psmithv1.ProfileBundle{
				Version:  bundleVersion,
				Profiles: []*psmithv1.BundledProfile{good, tc.second},
			})
			_, err := NewService(q, pool, tc.cipher).ImportProfile(ctxAs(u), importReq(payload, false))
			assertCode(t, err, tc.code)
			if names := profileNames(t, q, u.ID); len(names) != 0 {
				t.Errorf("a failed import left %v behind", names)
			}
		})
	}
}

func TestImport_DryRunPreviewsTheSameNamesARealImportAssigns(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "imp-preview")
	mustProfile(t, q, u.ID, "Base", nil)
	mustProfile(t, q, u.ID, "base (2)", nil)

	payload := mustPack(t, &psmithv1.ProfileBundle{
		Version: bundleVersion,
		Profiles: []*psmithv1.BundledProfile{
			{Ref: "a", Name: "Base"},
			{Ref: "b", Name: "Base"},
			{Ref: "c", Name: "Fresh"},
		},
	})

	dry, err := svc.ImportProfile(ctxAs(u), importReq(payload, true))
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	want := "Base (3),Base (4)"
	if got := strings.Join(dry.Msg.Renamed, ","); got != want {
		t.Errorf("dry-run renamed = %q want %q", got, want)
	}
	if len(dry.Msg.Profiles) != 0 {
		t.Errorf("a dry run returned profiles: %v", dry.Msg.Profiles)
	}
	if names := profileNames(t, q, u.ID); strings.Join(names, ",") != "Base,base (2)" {
		t.Errorf("a dry run wrote rows: %v", names)
	}

	// The preview must not have claimed the names it previewed.
	again, err := svc.ImportProfile(ctxAs(u), importReq(payload, true))
	if err != nil {
		t.Fatalf("second dry run: %v", err)
	}
	if got := strings.Join(again.Msg.Renamed, ","); got != want {
		t.Errorf("second dry-run renamed = %q want %q", got, want)
	}

	real, err := svc.ImportProfile(ctxAs(u), importReq(payload, false))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if got := strings.Join(real.Msg.Renamed, ","); got != want {
		t.Errorf("real renamed = %q want %q", got, want)
	}
	if names := profileNames(t, q, u.ID); strings.Join(names, ",") != "Base,Base (3),Base (4),Fresh,base (2)" {
		t.Errorf("profiles after import = %v", names)
	}
}

func TestImport_WarningsAreOrderedAndDeduplicated(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	u := mustCreateUser(t, q, "imp-warn")

	plugins := []*psmithv1.BundledPlugin{
		{PluginName: "zzz_unknown", Ordinal: 0},
		{PluginName: "mcp", Ordinal: 1, McpServerName: strPtr("Ghost")},
		{PluginName: "aaa_unknown", Ordinal: 2},
	}
	payload := mustPack(t, &psmithv1.ProfileBundle{
		Version: bundleVersion,
		Profiles: []*psmithv1.BundledProfile{
			{Ref: "a", Name: "One", Plugins: plugins, DefaultModel: &psmithv1.ModelRef{ProviderType: "anthropic", ModelId: "m"}},
			{Ref: "b", Name: "Two", Plugins: plugins, TitleModel: &psmithv1.ModelRef{ProviderType: "anthropic"}},
		},
	})
	resp, err := svc.ImportProfile(ctxAs(u), importReq(payload, true))
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}

	var got []string
	for _, w := range resp.Msg.Warnings {
		got = append(got, fmt.Sprintf("%s:%s", w.Kind, w.Subject))
	}
	want := []string{
		"IMPORT_WARNING_KIND_PROVIDER_MISSING:anthropic",
		"IMPORT_WARNING_KIND_MCP_SERVER_MISSING:Ghost",
		"IMPORT_WARNING_KIND_PLUGIN_UNKNOWN:aaa_unknown",
		"IMPORT_WARNING_KIND_PLUGIN_UNKNOWN:zzz_unknown",
		// The second profile's title model is a different message, so it is
		// not folded into the first profile's default-model warning.
		"IMPORT_WARNING_KIND_PROVIDER_MISSING:anthropic",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestDecodeBundle_AcceptsCurrentVersion(t *testing.T) {
	t.Parallel()
	in := &psmithv1.ProfileBundle{Version: bundleVersion, ExportedBy: "someone", Profiles: []*psmithv1.BundledProfile{{Name: "n"}}}
	got, err := decodeBundle(mustPack(t, in))
	if err != nil {
		t.Fatalf("decodeBundle: %v", err)
	}
	if !proto.Equal(got, in) {
		t.Errorf("decoded %v want %v", got, in)
	}
}
