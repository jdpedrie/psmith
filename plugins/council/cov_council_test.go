package council

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
)

func TestConfig_RejectsMalformedJSONAndBlankIDs(t *testing.T) {
	cases := map[string]struct{ cfg, wantErr string }{
		"malformed": {`{"members":`, "bad config"},
		"blank id":  {`{"members":[{"id":"a","name":"A"},{"id":"  ","name":"B"}]}`, "member 1 has no id"},
	}
	for name, tc := range cases {
		if _, err := newCouncil(json.RawMessage(tc.cfg)); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v, want containing %q", name, err, tc.wantErr)
		}
	}
}

func TestDescribe_CouncilSurface(t *testing.T) {
	d, err := pluginapi.Describe(Name)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if d.Name != Name || d.DisplayName != "Council" || !strings.Contains(d.Description, "panel of personas") {
		t.Errorf("identity = %q / %q / %q", d.Name, d.DisplayName, d.Description)
	}
	byName := map[string]pluginapi.ConfigField{}
	for _, f := range d.ConfigFields {
		byName[f.Name] = f
	}
	members, ok := byName["members"]
	if !ok || members.Type != pluginapi.ConfigFieldList {
		t.Fatalf("members field = %+v", members)
	}
	items := map[string]pluginapi.ConfigFieldType{}
	for _, f := range members.ItemFields {
		items[f.Name] = f.Type
	}
	// The id is an auto id so the ledger survives renames; the profile is a
	// picker so a member can't point at a profile that does not exist.
	if items["id"] != pluginapi.ConfigFieldAutoID || items["profile_id"] != pluginapi.ConfigFieldProfilePicker {
		t.Errorf("member item fields = %v", items)
	}
	if byName["moderator_model"].Type != pluginapi.ConfigFieldModelPicker {
		t.Errorf("moderator_model type = %q", byName["moderator_model"].Type)
	}
	// The form's defaults must be the ones the router actually uses.
	for field, want := range map[string]int{
		"max_exchanges":     defaultMaxExchanges,
		"opening_tokens":    defaultOpeningTokens,
		"discussion_tokens": defaultDiscussionTokens,
	} {
		if byName[field].Default != want {
			t.Errorf("%s default = %v, want %d", field, byName[field].Default, want)
		}
	}
}

func TestSystemPrompt_NothingIsPrepended(t *testing.T) {
	if got := build(t, threeMembers).PrependSystemMessage(); got != "" {
		t.Errorf("PrependSystemMessage = %q", got)
	}
}

func TestRoute_UsesConfiguredTokenBudgets(t *testing.T) {
	c := build(t, `{"members":[{"id":"a","name":"A"},{"id":"b","name":"B"}],"opening_tokens":900,"discussion_tokens":45}`)
	d := &discussion{}
	if got := c.route(d).MaxTokens; got != 900 {
		t.Errorf("opener budget = %d, want 900", got)
	}
	d.Hops = append(d.Hops, hop{MemberID: "a"})
	if got := c.route(d).MaxTokens; got != 45 {
		t.Errorf("discussion budget = %d, want 45", got)
	}
}

func TestConfig_ModeratorModelAccessors(t *testing.T) {
	var none config
	if none.moderatorProviderID() != "" || none.moderatorModelID() != "" {
		t.Error("an unset moderator model must read as empty ids")
	}
	set := build(t, moderated).cfg
	if set.moderatorProviderID() != "prov-1" || set.moderatorModelID() != "cheap-1" {
		t.Errorf("ids = %q / %q", set.moderatorProviderID(), set.moderatorModelID())
	}
}

func TestMemberByID(t *testing.T) {
	c := build(t, threeMembers)
	m, idx, ok := c.memberByID("b")
	if !ok || idx != 1 || m.Name != "Optimist" {
		t.Errorf("b = %+v, %d, %v", m, idx, ok)
	}
	if m, idx, ok := c.memberByID("zz"); ok || idx != 0 || m != (member{}) {
		t.Errorf("unknown id = %+v, %d, %v", m, idx, ok)
	}
}

func TestDiscussion_LastMember(t *testing.T) {
	d := &discussion{}
	if got := d.lastMember(); got != "" {
		t.Errorf("empty discussion: %q", got)
	}
	d.Hops = []hop{{MemberID: "a"}, {MemberID: "c"}}
	if got := d.lastMember(); got != "c" {
		t.Errorf("last = %q, want c", got)
	}
}

// With a moderator wired, RouteTurn takes its pick over roster order, and the
// hop it records for persistence is the moderator's, not round-robin's.
func TestRouteTurn_ModeratorPickWins(t *testing.T) {
	c := build(t, moderated)
	comp := &fakeCompleter{reply: `{"speaker":"Historian","length":"long","end":false}`}
	ctx := host.WithCompleter(host.WithPluginStateStore(t.Context(), &fakeStore{}), comp)

	route, ok := c.RouteTurn(ctx)
	if !ok {
		t.Fatal("router declined")
	}
	if route.ProfileID != "p-c" || route.Persona != "Historian" || route.PersonaIndex != 2 {
		t.Errorf("route = %+v, want Historian (round-robin would pick Skeptic)", route)
	}
	if route.MaxOutputTokens != defaultOpeningTokens || !strings.Contains(route.Direction, "Historian, your turn. Answer at length.") {
		t.Errorf("route budget/direction = %d / %q", route.MaxOutputTokens, route.Direction)
	}
	if comp.calls != 1 || comp.gotModel != "cheap-1" {
		t.Errorf("completer calls = %d, model = %q", comp.calls, comp.gotModel)
	}

	raw, version, has := c.PendingPluginState()
	if !has || version != stateVersion {
		t.Fatalf("pending = %v, v%d", has, version)
	}
	var d discussion
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Hops) != 1 || d.Hops[0].MemberID != "c" || d.Hops[0].Direction != route.Direction {
		t.Errorf("persisted hops = %+v", d.Hops)
	}
}

func TestRouteTurn_ModeratorCanEndBeforeAnyHop(t *testing.T) {
	c := build(t, moderated)
	comp := &fakeCompleter{reply: `{"end":true}`}
	ctx := host.WithCompleter(host.WithPluginStateStore(t.Context(), &fakeStore{}), comp)
	if route, ok := c.RouteTurn(ctx); ok {
		t.Errorf("moderator ended the discussion but a hop was routed: %+v", route)
	}
	if _, _, has := c.PendingPluginState(); has {
		t.Error("an ended discussion left a pending hop to persist")
	}
}

func TestPendingState_HopWithoutALoadedDiscussion(t *testing.T) {
	c := build(t, threeMembers)
	c.pendingHop = &hop{MemberID: "b", Direction: "[panel] Optimist, your turn."}
	raw, _, has := c.PendingPluginState()
	if !has {
		t.Fatal("no pending state")
	}
	var d discussion
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Hops) != 1 || d.Hops[0].MemberID != "b" || d.Closed {
		t.Errorf("state = %+v, want one open hop", d)
	}
}

func TestModeratorBrief_IncludesStances(t *testing.T) {
	brief := build(t, threeMembers).moderatorBrief(&discussion{})
	for _, want := range []string{"- Skeptic: looks for what breaks\n", "- Historian: remembers the last time\n"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief is missing %q:\n%s", want, brief)
		}
	}
	// No stance, no dangling colon.
	plain := build(t, moderated).moderatorBrief(&discussion{})
	if !strings.Contains(plain, "- Skeptic\n") {
		t.Errorf("stance-less member rendered wrong:\n%s", plain)
	}
}
