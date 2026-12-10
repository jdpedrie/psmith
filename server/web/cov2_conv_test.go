package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/streamsvc"
)

// secondProvider gives the fixture's user another provider with one model.
func (f convFixture) secondProvider(t *testing.T, label, modelID, display string) string {
	t.Helper()
	ctx := context.Background()
	id, _ := uuid.NewV7()
	if _, err := f.q.CreateUserModelProvider(ctx, store.CreateUserModelProviderParams{
		ID: id, UserID: f.fx.userID, Type: "openai", Label: label, ConfigEncrypted: []byte(`{"api_key":"x","base_url":"http://127.0.0.1:1"}`),
	}); err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	if _, err := f.q.UpsertUserModel(ctx, store.UpsertUserModelParams{
		UserModelProviderID: id, ModelID: modelID, DisplayName: display, MetadataSource: "manual", MetadataSnapshotAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
	return id.String()
}

func (f convFixture) settingsModel(t *testing.T) string {
	t.Helper()
	got, err := f.h.convos.GetConversation(f.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: f.convID}))
	if err != nil {
		t.Fatal(err)
	}
	return currentSettingsModel(got.Msg.GetConversation())
}

// A conversation a harness holds can change model but not provider: the
// picker drops the other providers and says why, and the transcript opens
// with the harness strip.
func TestCov2PickerOnAHarnessBoundConversation(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t).full(t)
	f.secondProvider(t, "", "z-1", "")
	caps, _ := json.Marshal(modelmeta.Capabilities{Vision: true, ToolUse: true})
	f.exec(t, `UPDATE user_models SET capabilities = $1 WHERE model_id = $2`, caps, f.fx.modelID)

	picker := func() string {
		return wantStatus(t, do(f.h.handleModelPicker, f.req("GET", "/c/"+f.convID+"/model", nil)), http.StatusOK)
	}
	page := picker()
	// A provider with no label goes by its type, a model with no name by its id.
	mustContain(t, page, "openai", "z-1", "Claude Fake", "test sets no model")
	if strings.Contains(page, "pick-notice") {
		t.Error("an unbound conversation's picker explains a restriction")
	}

	u := f.msg(t, "", "user", "hello")
	a := f.msg(t, u, "assistant", "hi")
	f.exec(t, `UPDATE messages SET harness_handle = 'sess-1', provider_id = $1 WHERE id = $2`, f.fx.providerID, a)
	page = picker()
	mustContain(t, page, "test holds this conversation&#39;s transcript, so it stays on this provider.", "Claude Fake")
	if strings.Contains(page, "z-1") {
		t.Error("a bound conversation's picker still offers another provider's model")
	}
	mustContain(t, wantStatus(t, do(f.h.handleConversation, f.req("GET", "/c/"+f.convID, nil)), http.StatusOK), "Runs in test")

	// With a default model on the profile, the picker's first row names it.
	pid, mid := f.fx.providerID.String(), f.fx.modelID
	conv, err := f.h.convos.GetConversation(f.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: f.convID}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.profiles.UpdateProfile(f.ctx, connect.NewRequest(&psmithv1.UpdateProfileRequest{
		Id: conv.Msg.GetConversation().GetProfileId(), DefaultSettings: &psmithv1.ProfileDefaults{DefaultProviderId: &pid, DefaultModelId: &mid},
	})); err != nil {
		t.Fatal(err)
	}
	mustContain(t, picker(), "test uses Claude Fake")

	got := f.h.modelPicker(f.ctx, f.convID, modelValue(pid, mid), capsVM{}, nil)
	if got.Current.Caps != (capsVM{Vision: true, ToolUse: true}) {
		t.Errorf("stored capabilities read as %+v", got.Current.Caps)
	}
	if len(got.Groups) != 2 || got.Groups[0].Label != "openai" || got.Groups[1].Label != "test" {
		t.Errorf("groups = %+v, want openai then test", got.Groups)
	}
}

func TestCov2MissingCapsAndRequiredCaps(t *testing.T) {
	t.Parallel()
	have := &psmithv1.ModelCapabilities{Thinking: true}
	got := strings.Join(missingCaps(have, capsVM{Thinking: true, Vision: true, ToolUse: true, PromptCaching: true}), ",")
	if got != "vision,tool use,prompt caching" {
		t.Errorf("missing = %q", got)
	}
	f := newConvFixture(t).full(t)
	if req := f.h.requiredCaps(f.ctx, uuid.NewString()); req != (capsVM{}) {
		t.Errorf("a conversation that isn't the caller's requires %+v", req)
	}
	if req := f.h.requiredCaps(f.ctx, f.convID); req != (capsVM{}) {
		t.Errorf("a profile with no plugins requires %+v", req)
	}

	// A profile with a tool plugin needs a model that can call tools, and
	// the picker switches off the ones that can't.
	conv, err := f.h.convos.GetConversation(f.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: f.convID}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.profiles.SetProfilePlugins(f.ctx, connect.NewRequest(&psmithv1.SetProfilePluginsRequest{
		ProfileId: conv.Msg.GetConversation().GetProfileId(), Plugins: []*psmithv1.ProfilePlugin{{PluginName: "brave_search", Config: []byte(`{}`)}},
	})); err != nil {
		t.Fatal(err)
	}
	req := f.h.requiredCaps(f.ctx, f.convID)
	if !req.ToolUse || req.Vision {
		t.Fatalf("required with a tool plugin = %+v", req)
	}
	pick := f.h.modelPicker(f.ctx, f.convID, "", req, nil)
	if len(pick.Groups) != 1 || !pick.Groups[0].Models[0].Disabled || strings.Join(pick.Groups[0].Models[0].Missing, ",") != "tool use" {
		t.Errorf("picker with tool use required = %+v", pick.Groups)
	}
}

// Setting the model on a conversation that isn't there, or when the write
// is refused, still lands back on the conversation, with nothing stored.
func TestCov2SetModelThatDoesNotStick(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t).full(t)
	other := f.secondProvider(t, "Zed", "z-1", "Zed One")
	before := f.settingsModel(t)

	for _, model := range []string{"", modelValue(other, "z-1")} {
		rec := do(f.h.handleSetModel, f.other("POST", "/", url.Values{"model": {model}}))
		if rec.Code != http.StatusSeeOther {
			t.Errorf("set model %q on a missing conversation = %d", model, rec.Code)
		}
	}
	if got := f.settingsModel(t); got != before {
		t.Fatalf("a post to another conversation changed this one's model to %q", got)
	}

	cov2FailWrites(t, f.pool, "conversations", "UPDATE", "")
	for _, model := range []string{"", modelValue(other, "z-1")} {
		rec := do(f.h.handleSetModel, f.req("POST", "/c/"+f.convID+"/model", url.Values{"model": {model}}))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/c/"+f.convID {
			t.Errorf("set model %q with the write refused = %d %q", model, rec.Code, rec.Header().Get("Location"))
		}
	}
	if got := f.settingsModel(t); got != before {
		t.Errorf("a refused write changed the model to %q", got)
	}
}

// A conversation with no settings of its own has no model to clear.
func TestCov2ClearModelWithNoSettings(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	f.exec(t, `UPDATE conversations SET settings = NULL WHERE id = $1`, f.fx.convID)
	rec := do(f.h.handleSetModel, f.req("POST", "/c/"+f.convID+"/model", url.Values{"model": {""}}))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("clear = %d", rec.Code)
	}
	if n := cov2Count(t, f, `SELECT count(*) FROM conversations WHERE id = $1 AND settings IS NULL`, f.fx.convID); n != 1 {
		t.Error("clearing an unset model wrote settings")
	}
}

func cov2Count(t *testing.T, f convFixture, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// A stored reply draws its thinking, its tool calls and, for a council
// persona, the offer to continue.
func TestCov2ReplyWithThinkingToolsAndPersona(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	u := f.msg(t, "", "user", "what's the weather")
	id, _ := uuid.NewV7()
	parent := uuid.MustParse(u)
	thought := "Check the **forecast** first."
	if _, err := f.q.CreateMessage(context.Background(), store.CreateMessageParams{
		ID: id, ContextID: f.ctxID, ParentID: &parent, Role: "assistant", Content: "Sunny.", ThinkingRenderedText: &thought,
	}); err != nil {
		t.Fatal(err)
	}
	calls := `[{"id":"t1","name":"get_weather","input":{"city":"Oslo"},"output":{"sky":"clear"},"elapsed_ms":1500},
		{"id":"t2","name":"get_tides","input":{"port":"Oslo"},"error":"no such port","elapsed_ms":250}]`
	f.exec(t, `UPDATE messages SET thinking_duration_ms = 2300, tool_calls = $1, persona = 'Critic', persona_index = 1 WHERE id = $2`, []byte(calls), id)

	vm, err := f.h.loadConversation(f.ctx, f.req("GET", "/c/"+f.convID, nil), f.convID)
	if err != nil {
		t.Fatal(err)
	}
	last := vm.Items[len(vm.Items)-1]
	if last.Thinking == nil || last.Thinking.Label != "Thought for 2.3s" || !strings.Contains(string(last.Thinking.HTML), "<strong>forecast</strong>") {
		t.Errorf("thinking = %+v", last.Thinking)
	}
	if len(last.Tools) != 2 {
		t.Fatalf("tools = %+v", last.Tools)
	}
	if w := last.Tools[0]; w.Name != "get_weather" || w.Dur != "1.5s" || w.Error != "" || !strings.Contains(w.Input, `"city": "Oslo"`) || !strings.Contains(w.Output, `"sky": "clear"`) {
		t.Errorf("first tool = %+v", w)
	}
	if td := last.Tools[1]; td.Name != "get_tides" || td.Dur != "0.2s" && td.Dur != "0.3s" || td.Error != "no such port" {
		t.Errorf("failed tool = %+v", td)
	}
	if vm.ContinueID != id.String() {
		t.Errorf("continue offered for %q, want the persona's reply %s", vm.ContinueID, id)
	}
	page := wantStatus(t, do(f.h.handleConversation, f.req("GET", "/c/"+f.convID, nil)), http.StatusOK)
	mustContain(t, page, "Thought for 2.3s", "get_weather", "failed · ", `name="parent_message_id" value="`+id.String()+`"`)

	// With no duration stored the label is bare.
	f.exec(t, `UPDATE messages SET thinking_duration_ms = NULL WHERE id = $1`, id)
	vm, err = f.h.loadConversation(f.ctx, f.req("GET", "/c/"+f.convID, nil), f.convID)
	if err != nil {
		t.Fatal(err)
	}
	if got := vm.Items[len(vm.Items)-1].Thinking.Label; got != "Thought" {
		t.Errorf("label with no duration = %q", got)
	}
}

// On the first of two sibling replies the switcher can go forward and not
// back.
func TestCov2BranchSwitcherOnTheFirstSibling(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	u := f.msg(t, "", "user", "pick one")
	a1 := f.msg(t, u, "assistant", "first")
	a2 := f.msg(t, u, "assistant", "second")
	f.exec(t, `UPDATE contexts SET current_leaf_message_id = $1 WHERE id = $2`, a1, f.ctxID)
	vm, err := f.h.loadConversation(f.ctx, f.req("GET", "/c/"+f.convID, nil), f.convID)
	if err != nil {
		t.Fatal(err)
	}
	last := vm.Items[len(vm.Items)-1]
	if last.ID != a1 || last.Branch == nil || last.Branch.Index != 1 || last.Branch.Count != 2 || last.Branch.PrevID != "" || last.Branch.NextID != a2 {
		t.Errorf("branch on the first sibling = %+v (item %s)", last.Branch, last.ID)
	}
}

func TestCov2ContextHelpersOnNothing(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	if n := f.h.turnsIn(f.ctx, uuid.NewString()); n != 0 {
		t.Errorf("turns in a context that isn't there = %d", n)
	}
	if tree := f.h.fullTree(f.ctx, uuid.NewString()); tree != nil {
		t.Errorf("tree of a context that isn't there = %v", tree)
	}
	if got := contextLabel(nil, "x"); got != "" {
		t.Errorf("label with no contexts = %q", got)
	}
	if got := turnCount(3); got != "3 turns" {
		t.Errorf("turnCount(3) = %q", got)
	}
	if got := turnCount(1); got != "1 turn" {
		t.Errorf("turnCount(1) = %q", got)
	}
}

// Going back to a context whose summary already started the next one shows
// that summary as history, not as a review to redo.
func TestCov2PromotedSummaryIsHistory(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	first := f.promoted(t)
	rec := do(f.h.handleContextActivate, f.pv("POST", "/", nil, map[string]string{"cid": first}))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("activate = %d %s", rec.Code, rec.Body.String())
	}
	if f.activeCtx(t) != first {
		t.Fatal("the first context isn't active again")
	}
	vm, err := f.h.loadConversation(f.ctx, f.req("GET", "/c/"+f.convID, nil), f.convID)
	if err != nil {
		t.Fatal(err)
	}
	if vm.Slot == "review" || vm.ReviewID != "" {
		t.Errorf("a promoted summary is up for review again: slot %q id %q", vm.Slot, vm.ReviewID)
	}
}

// Stop goes through the stream service when the handler has one.
func TestCov2StopThroughTheStreamService(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	f.h = New(Deps{Queries: f.q, Auth: auth.NewService(f.q), Conversations: f.h.convos, Files: f.h.files, Supervisor: f.h.supervisor,
		Streams: streamsvc.NewService(f.q, f.h.supervisor), Logger: slog.Default()})
	f.run(t, "running", "assistant_response")
	r := f.req("POST", "/c/"+f.convID+"/stop", nil)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	rec := do(f.h.handleStop, r)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/c/"+f.convID {
		t.Errorf("stop from a plain form = %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// With the runs table unreadable there is nothing to stop or join, and the
// page says so by showing none.
func TestCov2RunsUnreadable(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	f.run(t, "running", "assistant_response")
	cov2HideTable(t, f.pool, "stream_runs")
	if got := f.h.activeRunIDs(f.req("GET", "/", nil), f.convID); got != nil {
		t.Errorf("runs = %v", got)
	}
	if got := f.h.activeRunID(f.req("GET", "/", nil), f.convID); got != "" {
		t.Errorf("live run = %q", got)
	}
	if got := f.h.runningCompaction(f.ctx, f.convID); got != "" {
		t.Errorf("running compaction = %q", got)
	}
	if f.h.summaryStopped(f.ctx, f.convID, uuid.NewString()) {
		t.Error("a summary reads as stopped with no runs to say so")
	}
	if got := f.h.liveConversations(f.ctx); len(got) != 0 {
		t.Errorf("live conversations = %v", got)
	}
	if rec := do(f.h.handleStop, f.req("POST", "/c/"+f.convID+"/stop", nil)); rec.Code != http.StatusNoContent {
		t.Errorf("stop = %d", rec.Code)
	}
}

// Retrying a failed compression removes the errored summary it replaces.
func TestCov2CompactRetryClearsTheFailedSummary(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t).full(t)
	u := f.msg(t, "", "user", "hello")
	a := f.msg(t, u, "assistant", "hi")
	failed := f.msg(t, a, "compression_summary", "")
	f.exec(t, `UPDATE messages SET error_payload = '{"message":"boom"}' WHERE id = $1`, failed)
	f.exec(t, `UPDATE contexts SET current_leaf_message_id = $1 WHERE id = $2`, a, f.ctxID)

	rec := do(f.h.handleCompactRun, f.req("POST", "/c/"+f.convID+"/compact", url.Values{"failed_id": {failed}}))
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/c/"+f.convID+"?compact=") {
		t.Fatalf("retry = %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if n := cov2Count(t, f, `SELECT count(*) FROM messages WHERE id = $1`, failed); n != 0 {
		t.Error("the failed summary is still stored after the retry")
	}
}
