package mcpserver

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/store"
)

type convo struct {
	id        string
	contextID string
	seedLeaf  *uuid.UUID
}

// createConversation makes a conversation through the real service so the
// initial context and seed messages exist exactly as they do in production.
func createConversation(t *testing.T, f *fixture, ctx context.Context, profileID, title string) convo {
	t.Helper()
	resp, err := f.server.conversationsSvc.CreateConversation(ctx, connect.NewRequest(&psmithv1.CreateConversationRequest{
		ProfileId: profileID,
		Title:     &title,
	}))
	if err != nil {
		t.Fatalf("CreateConversation(%s): %v", title, err)
	}
	c := convo{id: resp.Msg.GetConversation().GetId(), contextID: resp.Msg.GetInitialContext().GetId()}
	if seeds := resp.Msg.GetSeedMessages(); len(seeds) > 0 {
		id := uuid.MustParse(seeds[len(seeds)-1].GetId())
		c.seedLeaf = &id
	}
	return c
}

// appendMessage adds a message under parent and moves the context cursor to
// it, so the leaf chain is fixed by the test rather than by insert timing.
func appendMessage(t *testing.T, f *fixture, contextID string, parent *uuid.UUID, p store.CreateMessageParams) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid: %v", err)
	}
	p.ID, p.ContextID, p.ParentID = id, uuid.MustParse(contextID), parent
	if _, err := f.queries.CreateMessage(f.ctx, p); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	if _, err := f.queries.UpdateContextCurrentLeaf(f.ctx, store.UpdateContextCurrentLeafParams{
		ID:                   p.ContextID,
		CurrentLeafMessageID: &id,
	}); err != nil {
		t.Fatalf("UpdateContextCurrentLeaf: %v", err)
	}
	return id
}

func titles(convs []map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, c := range convs {
		out[c["title"].(string)] = true
	}
	return out
}

// --- list_conversations ------------------------------------------------------

func TestListConversations_FiltersAndScoping(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	work := createProfile(t, f, f.ctx, map[string]any{"name": "Work"})
	home := createProfile(t, f, f.ctx, map[string]any{"name": "Home"})
	bobs := createProfile(t, f, bobCtx, map[string]any{"name": "Bob"})

	budget := createConversation(t, f, f.ctx, work, "Quarterly budget")
	createConversation(t, f, f.ctx, work, "Hiring plan")
	createConversation(t, f, f.ctx, home, "Garden budget")
	createConversation(t, f, bobCtx, bobs, "Bob's budget")

	list := func(ctx context.Context, args map[string]any) []map[string]any {
		t.Helper()
		return objects(t, decodeOK(t, callTool(t, f.server, ctx, "list_conversations", args))["conversations"])
	}

	all := list(f.ctx, nil)
	if got := titles(all); len(got) != 3 || !got["Quarterly budget"] || !got["Hiring plan"] || !got["Garden budget"] {
		t.Fatalf("caller should see exactly their three conversations, got %v", got)
	}
	for _, c := range all {
		if c["title"] == "Quarterly budget" {
			if c["id"] != budget.id || c["profile_id"] != work {
				t.Errorf("summary = %v", c)
			}
			if _, err := time.Parse(time.RFC3339, c["last_activity_at"].(string)); err != nil {
				t.Errorf("last_activity_at not RFC 3339: %v", c["last_activity_at"])
			}
		}
	}

	if got := titles(list(f.ctx, map[string]any{"title_query": "BUDGET"})); len(got) != 2 || !got["Quarterly budget"] || !got["Garden budget"] {
		t.Errorf("title_query should match case-insensitively within the caller's rows, got %v", got)
	}
	if got := titles(list(f.ctx, map[string]any{"profile_id": home})); len(got) != 1 || !got["Garden budget"] {
		t.Errorf("profile_id filter, got %v", got)
	}
	if got := list(f.ctx, map[string]any{"profile_id": bobs}); len(got) != 0 {
		t.Errorf("filtering by another user's profile must return nothing, got %v", got)
	}
	if got := titles(list(bobCtx, nil)); len(got) != 1 || !got["Bob's budget"] {
		t.Errorf("bob's list = %v", got)
	}

	wantToolError(t, callTool(t, f.server, f.ctx, "list_conversations", map[string]any{"page_size": "ten"}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "list_conversations", map[string]any{"profile_id": "nope"}), "invalid profile_id")
	wantToolError(t, callTool(t, f.server, f.ctx, "list_conversations", map[string]any{"page_token": "!!!"}), "invalid page_token")
}

func TestListConversations_Paginates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	profile := createProfile(t, f, f.ctx, map[string]any{"name": "P"})
	for i := 0; i < 3; i++ {
		createConversation(t, f, f.ctx, profile, fmt.Sprintf("conv-%d", i))
	}

	seen := map[string]bool{}
	args := map[string]any{"page_size": 2}
	first := decodeOK(t, callTool(t, f.server, f.ctx, "list_conversations", args))
	page := objects(t, first["conversations"])
	token, _ := first["next_page_token"].(string)
	if len(page) != 2 || token == "" {
		t.Fatalf("first page: %d rows, token %q", len(page), token)
	}
	for _, c := range page {
		seen[c["title"].(string)] = true
	}

	second := decodeOK(t, callTool(t, f.server, f.ctx, "list_conversations", map[string]any{"page_size": 2, "page_token": token}))
	page = objects(t, second["conversations"])
	if len(page) != 1 {
		t.Fatalf("second page should hold the remaining row, got %v", page)
	}
	if _, ok := second["next_page_token"]; ok {
		t.Errorf("last page must omit next_page_token: %v", second)
	}
	seen[page[0]["title"].(string)] = true
	if len(seen) != 3 {
		t.Errorf("pages overlapped or skipped rows: %v", seen)
	}
}

// --- get_conversation --------------------------------------------------------

func TestGetConversation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	profile := createProfile(t, f, f.ctx, map[string]any{"name": "P", "system_message": "be brief"})
	c := createConversation(t, f, f.ctx, profile, "Trip planning")

	wantToolError(t, callTool(t, f.server, f.ctx, "get_conversation", map[string]any{"id": 12}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_conversation", map[string]any{}), "id is required")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_conversation", map[string]any{"id": "nope"}), "invalid id")
	wantToolError(t, callTool(t, f.server, f.ctx, "get_conversation", map[string]any{"id": missingUUID}), "not_found")
	wantToolError(t, callTool(t, f.server, bobCtx, "get_conversation", map[string]any{"id": c.id}), "not_found")

	body := decodeOK(t, callTool(t, f.server, f.ctx, "get_conversation", map[string]any{"id": c.id}))
	conv := body["conversation"].(map[string]any)
	if conv["id"] != c.id || conv["title"] != "Trip planning" || conv["profile_id"] != profile || conv["active_context_id"] != c.contextID {
		t.Errorf("conversation = %v", conv)
	}
	if _, err := time.Parse(time.RFC3339, conv["created_at"].(string)); err != nil {
		t.Errorf("created_at not RFC 3339: %v", conv["created_at"])
	}
	active, ok := body["active_context"].(map[string]any)
	if !ok {
		t.Fatalf("active_context missing: %v", body)
	}
	if active["id"] != c.contextID || active["conversation_id"] != c.id {
		t.Errorf("active_context = %v", active)
	}
	if _, ok := active["parent_context_id"]; ok {
		t.Errorf("the initial context has no parent: %v", active)
	}
}

// --- list_messages -----------------------------------------------------------

func TestListMessages_Validation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	profile := createProfile(t, f, f.ctx, map[string]any{"name": "P", "system_message": "alice's private system prompt"})
	c := createConversation(t, f, f.ctx, profile, "Private")

	wantToolError(t, callTool(t, f.server, f.ctx, "list_messages", map[string]any{"context_id": c.contextID, "full_tree": "yes"}), "invalid arguments")
	wantToolError(t, callTool(t, f.server, f.ctx, "list_messages", map[string]any{}), "context_id is required")
	wantToolError(t, callTool(t, f.server, f.ctx, "list_messages", map[string]any{"context_id": "nope"}), "invalid context_id")
	wantToolError(t, callTool(t, f.server, f.ctx, "list_messages", map[string]any{"context_id": missingUUID}), "not_found")
	wantToolError(t, callTool(t, f.server, bobCtx, "list_messages", map[string]any{"context_id": c.contextID}), "not_found")
}

func TestListMessages_LeafChainBranchesAndMetadata(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	profile := createProfile(t, f, f.ctx, map[string]any{"name": "P", "system_message": "be brief"})
	c := createConversation(t, f, f.ctx, profile, "Chat")
	prov := makeProvider(t, f, f.user.ID, registerFakeDriver(t, nil, nil), "main")
	model := "alpha-1"

	user := appendMessage(t, f, c.contextID, c.seedLeaf, store.CreateMessageParams{Role: "user", Content: "what is 2+2?"})
	// Two sibling replies under the same user message; the second is the
	// active leaf because it was appended last.
	abandoned := appendMessage(t, f, c.contextID, &user, store.CreateMessageParams{Role: "assistant", Content: "five"})
	appendMessage(t, f, c.contextID, &user, store.CreateMessageParams{
		Role: "assistant", Content: "four", ProviderID: &prov.ID, ModelID: &model,
	})

	chain := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "list_messages", map[string]any{"context_id": c.contextID}))["messages"])
	var got []string
	for _, m := range chain {
		got = append(got, m["role"].(string)+":"+m["content"].(string))
	}
	want := []string{"system:be brief", "user:what is 2+2?", "assistant:four"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("leaf chain = %v, want %v", got, want)
	}
	if _, ok := chain[0]["parent_id"]; ok {
		t.Errorf("root message must not carry a parent_id: %v", chain[0])
	}
	if chain[1]["parent_id"] != c.seedLeaf.String() || chain[2]["parent_id"] != user.String() {
		t.Errorf("parent links wrong: %v", chain)
	}
	reply := chain[2]
	if reply["provider_id"] != prov.ID.String() || reply["model_id"] != "alpha-1" {
		t.Errorf("assistant message should name its provider and model: %v", reply)
	}
	if reply["sibling_count"] != float64(1) {
		t.Errorf("sibling_count = %v, want 1 (one other reply to the same message)", reply["sibling_count"])
	}
	if _, ok := chain[1]["sibling_count"]; ok {
		t.Errorf("a message with no siblings must omit sibling_count: %v", chain[1])
	}
	if _, err := time.Parse(time.RFC3339, reply["created_at"].(string)); err != nil {
		t.Errorf("created_at not RFC 3339: %v", reply["created_at"])
	}
	if _, ok := chain[1]["model_id"]; ok {
		t.Errorf("user message must not carry a model_id: %v", chain[1])
	}

	pinned := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "list_messages", map[string]any{
		"context_id":      c.contextID,
		"leaf_message_id": abandoned.String(),
	}))["messages"])
	if len(pinned) != 3 || pinned[2]["content"] != "five" {
		t.Errorf("leaf_message_id should pin the other branch, got %v", pinned)
	}

	tree := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "list_messages", map[string]any{
		"context_id": c.contextID,
		"full_tree":  true,
	}))["messages"])
	contents := map[string]bool{}
	for _, m := range tree {
		contents[m["content"].(string)] = true
	}
	if len(tree) != 4 || !contents["four"] || !contents["five"] {
		t.Errorf("full_tree should return every branch, got %v", contents)
	}
}

func TestListMessages_CapsAtMostRecent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	profile := createProfile(t, f, f.ctx, map[string]any{"name": "P", "system_message": "sys"})
	c := createConversation(t, f, f.ctx, profile, "Long")

	const extra = 54 // plus the system seed = 55 on the chain
	parent := c.seedLeaf
	for i := 0; i < extra; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		id := appendMessage(t, f, c.contextID, parent, store.CreateMessageParams{Role: role, Content: "m" + strconv.Itoa(i)})
		parent = &id
	}

	body := decodeOK(t, callTool(t, f.server, f.ctx, "list_messages", map[string]any{"context_id": c.contextID}))
	msgs := objects(t, body["messages"])
	if len(msgs) != messagesPerCallCap {
		t.Fatalf("expected the cap of %d messages, got %d", messagesPerCallCap, len(msgs))
	}
	if body["truncated"] != true || body["truncation_note"] != "Older messages omitted; only the most recent 50 are returned." {
		t.Errorf("truncation not reported: truncated=%v note=%v", body["truncated"], body["truncation_note"])
	}
	// 55 on the chain, newest 50 kept: the system seed and m0..m3 fall off.
	if msgs[0]["content"] != "m4" || msgs[len(msgs)-1]["content"] != "m53" {
		t.Errorf("kept the wrong end of the history: first=%v last=%v", msgs[0]["content"], msgs[len(msgs)-1]["content"])
	}

	short := createConversation(t, f, f.ctx, profile, "Short")
	body = decodeOK(t, callTool(t, f.server, f.ctx, "list_messages", map[string]any{"context_id": short.contextID}))
	if _, ok := body["truncated"]; ok {
		t.Errorf("an untruncated result must not claim truncation: %v", body)
	}
}

// --- conversation plugins ----------------------------------------------------

func TestConversationPlugins_Validation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	profile := createProfile(t, f, f.ctx, map[string]any{"name": "P"})
	c := createConversation(t, f, f.ctx, profile, "C")

	for _, tool := range []string{"get_conversation_plugins", "resolve_conversation_pipeline", "set_conversation_plugins"} {
		wantToolError(t, callTool(t, f.server, f.ctx, tool, map[string]any{"conversation_id": []int{1}}), "invalid arguments")
		wantToolError(t, callTool(t, f.server, f.ctx, tool, map[string]any{"plugins": []any{}}), "conversation_id is required")
		wantToolError(t, callTool(t, f.server, f.ctx, tool, map[string]any{"conversation_id": "nope", "plugins": []any{}}), "invalid conversation_id")
		wantToolError(t, callTool(t, f.server, f.ctx, tool, map[string]any{"conversation_id": missingUUID, "plugins": []any{}}), "not_found")
	}

	set := func(plugins ...any) ToolResult {
		return callTool(t, f.server, f.ctx, "set_conversation_plugins", map[string]any{"conversation_id": c.id, "plugins": plugins})
	}
	wantToolError(t, set(map[string]any{"config_json": "{}"}), "plugins[0].plugin_name is required")
	wantToolError(t, set(
		map[string]any{"plugin_name": "text_injector", "config_json": "{}"},
		map[string]any{"plugin_name": "text_injector", "config_json": "nope{"},
	), `plugins[1].config_json is not valid JSON: "nope{"`)
	wantToolError(t, set(map[string]any{"plugin_name": "no_such_plugin", "config_json": "{}"}), "no_such_plugin")
	wantToolError(t, set(map[string]any{"plugin_name": "no_such_plugin", "disabled": true}), "unknown plugin name")
	wantToolError(t, set(map[string]any{"plugin_name": "lettered_choices", "config_json": `{"keep_last_n":-1}`}), "keep_last_n must be >= 0")

	rows, err := f.queries.ListConversationPlugins(f.ctx, uuid.MustParse(c.id))
	if err != nil {
		t.Fatalf("ListConversationPlugins: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("rejected calls must not store overrides, found %+v", rows)
	}
}

func TestConversationPlugins_OverridesMergeIntoThePipeline(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	profile := createProfile(t, f, f.ctx, map[string]any{"name": "P"})
	decodeOK(t, callTool(t, f.server, f.ctx, "set_profile_plugins", map[string]any{
		"profile_id": profile,
		"plugins": []any{
			map[string]any{"plugin_name": "text_injector", "config_json": `{"system_prefix":"from profile"}`},
			map[string]any{"plugin_name": "basic_grounding", "config_json": "{}"},
		},
	}))
	c := createConversation(t, f, f.ctx, profile, "C")
	arg := map[string]any{"conversation_id": c.id}

	if got := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "get_conversation_plugins", arg))["plugins"]); len(got) != 0 {
		t.Fatalf("no overrides yet, got %v", got)
	}
	sources := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, e := range objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "resolve_conversation_pipeline", arg))["entries"]) {
			out[e["plugin_name"].(string)] = e["source"].(string)
		}
		return out
	}
	if got := sources(); len(got) != 2 || got["text_injector"] != "profile" || got["basic_grounding"] != "profile" {
		t.Fatalf("before overrides the pipeline is the profile's, got %v", got)
	}

	set := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "set_conversation_plugins", map[string]any{
		"conversation_id": c.id,
		"plugins": []any{
			// Disabled rows skip config validation, so junk config is accepted.
			map[string]any{"plugin_name": "basic_grounding", "config_json": "ignored{", "disabled": true},
			map[string]any{"plugin_name": "lettered_choices"},
		},
	}))["plugins"])
	if len(set) != 2 || set[0]["plugin_name"] != "basic_grounding" || set[0]["disabled"] != true ||
		set[1]["plugin_name"] != "lettered_choices" || set[1]["disabled"] != false {
		t.Fatalf("set echoed %v", set)
	}

	stored := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "get_conversation_plugins", arg))["plugins"])
	if len(stored) != 2 || stored[0]["plugin_name"] != "basic_grounding" || stored[1]["plugin_name"] != "lettered_choices" {
		t.Fatalf("stored overrides = %v", stored)
	}
	if stored[0]["ordinal"].(float64) >= stored[1]["ordinal"].(float64) {
		t.Errorf("override order not preserved: %v", stored)
	}
	if cfg, ok := stored[1]["config"].(map[string]any); !ok || len(cfg) != 0 {
		t.Errorf("omitted config_json should store {}: %v", stored[1])
	}

	got := sources()
	if _, still := got["basic_grounding"]; still {
		t.Errorf("a disabled override should subtract the inherited plugin: %v", got)
	}
	if got["text_injector"] != "profile" || got["lettered_choices"] != "conversation" || len(got) != 2 {
		t.Errorf("resolved pipeline = %v", got)
	}
	for _, e := range objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "resolve_conversation_pipeline", arg))["entries"]) {
		if e["plugin_name"] == "text_injector" {
			if cfg, _ := e["config"].(map[string]any); cfg["system_prefix"] != "from profile" {
				t.Errorf("resolved entry should carry the decoded profile config: %v", e)
			}
		}
	}

	decodeOK(t, callTool(t, f.server, f.ctx, "set_conversation_plugins", map[string]any{"conversation_id": c.id, "plugins": []any{}}))
	if got := sources(); len(got) != 2 || got["basic_grounding"] != "profile" {
		t.Errorf("clearing overrides should restore the profile pipeline, got %v", got)
	}
}

func TestConversationPlugins_CrossUserRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	profile := createProfile(t, f, f.ctx, map[string]any{"name": "P"})
	c := createConversation(t, f, f.ctx, profile, "Alice's")
	decodeOK(t, callTool(t, f.server, f.ctx, "set_conversation_plugins", map[string]any{
		"conversation_id": c.id,
		"plugins":         []any{map[string]any{"plugin_name": "text_injector", "config_json": `{"system_prefix":"alice"}`}},
	}))

	arg := map[string]any{"conversation_id": c.id, "plugins": []any{}}
	wantToolError(t, callTool(t, f.server, bobCtx, "get_conversation_plugins", arg), "not_found")
	wantToolError(t, callTool(t, f.server, bobCtx, "resolve_conversation_pipeline", arg), "not_found")
	wantToolError(t, callTool(t, f.server, bobCtx, "set_conversation_plugins", arg), "not_found")

	rows, err := f.queries.ListConversationPlugins(f.ctx, uuid.MustParse(c.id))
	if err != nil {
		t.Fatalf("ListConversationPlugins: %v", err)
	}
	if len(rows) != 1 || rows[0].PluginName != "text_injector" {
		t.Errorf("another user's call changed the overrides: %+v", rows)
	}
}

func TestGetConversationPlugins_NonJSONAndEmptyConfig(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	profile := createProfile(t, f, f.ctx, map[string]any{"name": "P"})
	c := createConversation(t, f, f.ctx, profile, "C")
	for i, cfg := range [][]byte{[]byte("<<binary>>"), nil} {
		if _, err := f.queries.InsertConversationPlugin(f.ctx, store.InsertConversationPluginParams{
			ConversationID:  uuid.MustParse(c.id),
			Ordinal:         int32(i),
			PluginName:      "text_injector",
			ConfigEncrypted: cfg,
			Disabled:        true,
		}); err != nil {
			t.Fatalf("InsertConversationPlugin: %v", err)
		}
	}
	got := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "get_conversation_plugins", map[string]any{"conversation_id": c.id}))["plugins"])
	if len(got) != 2 {
		t.Fatalf("expected 2 overrides, got %v", got)
	}
	if got[0]["config_raw"] != "<<binary>>" {
		t.Errorf("non-JSON config should surface as config_raw: %v", got[0])
	}
	if cfg, ok := got[1]["config"].(map[string]any); !ok || len(cfg) != 0 {
		t.Errorf("empty config should read as {}: %v", got[1])
	}
}

// --- shape helpers -----------------------------------------------------------

func TestMessageSummary_OptionalFields(t *testing.T) {
	t.Parallel()
	errText, finish := "rate limited", "max_tokens"
	got := messageSummary(&psmithv1.Message{
		Id:           "m1",
		Role:         psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT,
		Content:      "partial",
		ErrorText:    &errText,
		FinishReason: &finish,
		CreatedAt:    timestamppb.New(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)),
	})
	if got["error_text"] != "rate limited" || got["finish_reason"] != "max_tokens" {
		t.Errorf("failure details dropped: %v", got)
	}
	if got["created_at"] != "2026-03-04T05:06:07Z" {
		t.Errorf("created_at = %v", got["created_at"])
	}
	if _, ok := got["sibling_count"]; ok {
		t.Errorf("zero sibling_count must be omitted: %v", got)
	}

	bare := messageSummary(&psmithv1.Message{Id: "m2", Role: psmithv1.MessageRole_MESSAGE_ROLE_USER, Content: "hi"})
	if len(bare) != 3 || bare["role"] != "user" {
		t.Errorf("a bare message should carry only id/role/content: %v", bare)
	}
}

func TestContextSummary_BranchContext(t *testing.T) {
	t.Parallel()
	title, parent, leaf := "Fork", "ctx-parent", "msg-leaf"
	got := contextSummary(&psmithv1.Context{
		Id:                   "ctx-1",
		ConversationId:       "conv-1",
		MessageCount:         9,
		Title:                &title,
		ParentContextId:      &parent,
		CurrentLeafMessageId: &leaf,
	})
	if got["title"] != "Fork" || got["parent_context_id"] != "ctx-parent" || got["current_leaf_message_id"] != "msg-leaf" || got["message_count"] != int32(9) {
		t.Errorf("contextSummary = %v", got)
	}
}

func TestConversationSummary_UntitledOmitsTitle(t *testing.T) {
	t.Parallel()
	got := conversationSummary(&psmithv1.Conversation{Id: "c1", ProfileId: "p1"})
	if len(got) != 2 || got["id"] != "c1" || got["profile_id"] != "p1" {
		t.Errorf("an untitled conversation with no activity should carry only ids: %v", got)
	}
}

func TestResolvedPipelineEntryDetail_Config(t *testing.T) {
	t.Parallel()
	raw := resolvedPipelineEntryDetail(&psmithv1.ResolvedPipelineEntry{PluginName: "p", Ordinal: 3, Config: []byte("not json")})
	if raw["config_raw"] != "not json" || raw["source"] != "unspecified" || raw["ordinal"] != int32(3) {
		t.Errorf("non-JSON entry = %v", raw)
	}
	empty := resolvedPipelineEntryDetail(&psmithv1.ResolvedPipelineEntry{PluginName: "p"})
	if cfg, ok := empty["config"].(map[string]any); !ok || len(cfg) != 0 {
		t.Errorf("empty config should read as {}: %v", empty)
	}
}

func TestRoleAndSourceStrings(t *testing.T) {
	t.Parallel()
	roles := map[psmithv1.MessageRole]string{
		psmithv1.MessageRole_MESSAGE_ROLE_SYSTEM:              "system",
		psmithv1.MessageRole_MESSAGE_ROLE_CONTEXT:             "context",
		psmithv1.MessageRole_MESSAGE_ROLE_USER:                "user",
		psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT:           "assistant",
		psmithv1.MessageRole_MESSAGE_ROLE_COMPRESSION_SUMMARY: "compression_summary",
		psmithv1.MessageRole_MESSAGE_ROLE_UNSPECIFIED:         "unspecified",
		psmithv1.MessageRole(999):                             "unspecified",
	}
	for in, want := range roles {
		if got := roleString(in); got != want {
			t.Errorf("roleString(%v) = %q, want %q", in, got, want)
		}
	}
	sources := map[psmithv1.ResolvedPipelineSource]string{
		psmithv1.ResolvedPipelineSource_RESOLVED_PIPELINE_SOURCE_PROFILE:      "profile",
		psmithv1.ResolvedPipelineSource_RESOLVED_PIPELINE_SOURCE_CONVERSATION: "conversation",
		psmithv1.ResolvedPipelineSource_RESOLVED_PIPELINE_SOURCE_UNSPECIFIED:  "unspecified",
	}
	for in, want := range sources {
		if got := pipelineSourceString(in); got != want {
			t.Errorf("pipelineSourceString(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestItoa(t *testing.T) {
	t.Parallel()
	for _, n := range []int{0, 7, 50, 1234567890, -1, -405} {
		if got := itoa(n); got != strconv.Itoa(n) {
			t.Errorf("itoa(%d) = %q, want %q", n, got, strconv.Itoa(n))
		}
	}
}
