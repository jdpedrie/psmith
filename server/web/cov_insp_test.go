package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/modelmeta/modelmetatest"
	"github.com/jdpedrie/psmith/server/modelproviders"
	"github.com/jdpedrie/psmith/server/profiles"
)

// full swaps in a handler that also has the model and profile services, for
// pages that read them.
func (f convFixture) full(t *testing.T) convFixture {
	t.Helper()
	models := modelproviders.NewService(f.q, modelmetatest.Offline(), crypto.Nop{}, slog.Default())
	prof := profiles.NewService(f.q, f.pool, crypto.Nop{})
	f.h = New(Deps{Queries: f.q, Auth: auth.NewService(f.q), Conversations: f.h.convos, Models: models, Profiles: prof,
		Files: f.h.files, Supervisor: f.h.supervisor, Logger: slog.Default()})
	return f
}

func (f convFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f convFixture) pv(method, path string, form url.Values, pv map[string]string) *http.Request {
	r := f.req(method, path, form)
	for k, v := range pv {
		r.SetPathValue(k, v)
	}
	return r
}

// promoted gives the fixture two contexts: the first with one turn, and an
// active second one started from its summary. It returns the first's id.
func (f convFixture) promoted(t *testing.T) string {
	t.Helper()
	u := f.msg(t, "", "user", "hello")
	a := f.msg(t, u, "assistant", "hi")
	sum := f.msg(t, a, "compression_summary", "We said hello.")
	if rec := do(f.h.handleCompactPromote, f.req("POST", "/c/"+f.convID+"/promote", url.Values{"message_id": {sum}})); rec.Code != http.StatusSeeOther {
		t.Fatalf("promote = %d %s", rec.Code, rec.Body.String())
	}
	return f.ctxID.String()
}

func (f convFixture) activeCtx(t *testing.T) string {
	t.Helper()
	got, err := f.h.convos.GetConversation(f.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: f.convID}))
	if err != nil {
		t.Fatal(err)
	}
	return got.Msg.GetActiveContext().GetId()
}

func (f convFixture) convPlugins(t *testing.T) []*psmithv1.ConversationPlugin {
	t.Helper()
	got, err := f.h.convos.GetConversationPlugins(f.ctx, connect.NewRequest(&psmithv1.GetConversationPluginsRequest{ConversationId: f.convID}))
	if err != nil {
		t.Fatal(err)
	}
	return got.Msg.GetPlugins()
}

// --- compression ---

func TestCovCompactPureHelpers(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]bool{"max_tokens": true, "LENGTH": true, "end_turn": false, "": false} {
		if got := isTruncatedFinish(reason); got != want {
			t.Errorf("isTruncatedFinish(%q) = %v", reason, got)
		}
	}
	for in, want := range map[string]string{"": "", "  ": "", "no model set": "No model set.", "Done.": "Done."} {
		if got := sentence(in); got != want {
			t.Errorf("sentence(%q) = %q, want %q", in, got, want)
		}
	}
	if got := connectMessage(errors.New("plain failure")); got != "plain failure" {
		t.Errorf("connectMessage of a plain error = %q", got)
	}
	if got := connectMessage(connect.NewError(connect.CodeInvalidArgument, errors.New("no model"))); got != "no model" {
		t.Errorf("connectMessage of an RPC error = %q", got)
	}
	if got := nextLabel(make([]ctxRowVM, 2)); got != "Context 3" {
		t.Errorf("nextLabel = %q", got)
	}
	if got := activeLabel([]ctxRowVM{{ID: "a", Label: "Context 1"}}, "b"); got != "this context" {
		t.Errorf("activeLabel for a context not in the list = %q", got)
	}
}

func TestCovCompactHandlersRefuse(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	u := f.msg(t, "", "user", "hello")
	for name, c := range map[string]struct {
		rec  *httptest.ResponseRecorder
		want int
	}{
		"page, unknown conversation":      {do(f.h.handleCompactPage, f.other("GET", "/c/x/compact", nil)), 404},
		"run, unknown conversation":       {do(f.h.handleCompactRun, f.other("POST", "/c/x/compact", url.Values{})), 404},
		"stream, malformed run":           {do(f.h.handleCompactStream, f.req("GET", "/c/x/compact/stream?run=zz", nil)), 400},
		"stream, unknown conversation":    {do(f.h.handleCompactStream, f.other("GET", "/c/x/compact/stream?run="+uuid.NewString(), nil)), 404},
		"stop, malformed run":             {do(f.h.handleCompactStop, f.req("POST", "/c/x/compact/stop", url.Values{"run": {"zz"}})), 400},
		"stop, nothing running":           {do(f.h.handleCompactStop, f.req("POST", "/c/x/compact/stop", url.Values{"run": {uuid.NewString()}})), 404},
		"promote, no message":             {do(f.h.handleCompactPromote, f.req("POST", "/c/x/promote", url.Values{})), 400},
		"promote, not a summary":          {do(f.h.handleCompactPromote, f.req("POST", "/c/x/promote", url.Values{"message_id": {u}})), 404},
		"promote, unknown conversation":   {do(f.h.handleCompactPromote, f.other("POST", "/c/x/promote", url.Values{"message_id": {u}})), 404},
		"save, no message":                {do(f.h.handleSummarySave, f.req("POST", "/c/x/summary", url.Values{"content": {"x"}})), 404},
		"save, not a summary":             {do(f.h.handleSummarySave, f.req("POST", "/c/x/summary", url.Values{"message_id": {u}, "content": {"x"}})), 404},
		"discard, not a summary":          {do(f.h.handleSummaryDiscard, f.req("POST", "/c/x/summary/discard", url.Values{"message_id": {u}})), 404},
		"promote, malformed form":         {do(f.h.handleCompactPromote, badForm(f.req("POST", "/c/x/promote", nil))), 400},
		"edit, malformed form":            {do(f.h.handleEditSave, badForm(f.req("POST", "/c/x/message/y/edit", nil))), 400},
		"regenerate, malformed form":      {do(f.h.handleRegenerate, badForm(f.req("POST", "/c/x/regenerate", nil))), 400},
		"elicit, malformed elicitation":   {do(f.h.handleElicitRespond, f.pv("POST", "/c/x/elicit/zz", nil, map[string]string{"eid": "zz"})), 400},
		"context view, unknown":           {do(f.h.handleContextView, f.pv("GET", "/c/x/context/y", nil, map[string]string{"cid": uuid.NewString()})), 404},
		"context activate, unknown":       {do(f.h.handleContextActivate, f.pv("POST", "/", nil, map[string]string{"cid": uuid.NewString()})), 404},
		"context rename, unknown":         {do(f.h.handleContextRename, f.pv("POST", "/", nil, map[string]string{"cid": uuid.NewString()})), 404},
		"context delete, unknown":         {do(f.h.handleContextDelete, f.pv("POST", "/", nil, map[string]string{"cid": uuid.NewString()})), 404},
		"context view, unknown conv":      {do(f.h.handleContextView, f.other("GET", "/c/x/context/y", nil)), 404},
		"context activate, unknown conv":  {do(f.h.handleContextActivate, f.other("POST", "/", nil)), 404},
		"settings save, unknown conv":     {do(f.h.handleConvSettingsSave, f.other("POST", "/", url.Values{})), 404},
		"plugins save, unknown conv":      {do(f.h.handleConvPluginsSave, f.other("POST", "/", url.Values{})), 404},
		"plugin config, unknown conv":     {do(f.h.handlePluginConfig, f.other("GET", "/", nil)), 404},
		"plugin config save, unknown":     {do(f.h.handlePluginConfigSave, f.other("POST", "/", url.Values{})), 404},
		"plugin panel, unknown conv":      {do(f.h.handlePluginPanel, f.other("GET", "/", nil)), 404},
		"plugin action, no action":        {do(f.h.handlePluginAction, f.req("POST", "/", url.Values{})), 400},
		"override, no plugin":             {do(f.h.handleConvPluginOverride, f.req("POST", "/", url.Values{"action": {"add"}})), 400},
		"override, unknown action":        {do(f.h.handleConvPluginOverride, f.req("POST", "/", url.Values{"action": {"explode"}, "plugin_name": {"basic_grounding"}})), 400},
		"override, unknown conv":          {do(f.h.handleConvPluginOverride, f.other("POST", "/", url.Values{"action": {"add"}, "plugin_name": {"basic_grounding"}})), 500},
		"info delete, unknown conv":       {do(f.h.handleInfoDelete, f.other("POST", "/", nil)), 400},
		"title generate, unknown conv":    {do(f.h.handleTitleGenerate, f.other("POST", "/", nil)), 400},
		"title save, unknown conv":        {do(f.h.handleTitleSave, f.other("POST", "/", url.Values{"title": {"x"}})), 400},
		"model picker, unknown conv":      {do(f.h.handleModelPicker, f.other("GET", "/", nil)), 404},
		"inspector partial, unknown conv": {do(f.h.handleInspectorPartial, f.other("GET", "/", nil)), 404},
	} {
		if c.rec.Code != c.want {
			t.Errorf("%s = %d, want %d (%s)", name, c.rec.Code, c.want, strings.TrimSpace(c.rec.Body.String()))
		}
	}
}

// badForm gives a request a body ParseForm rejects.
func badForm(r *http.Request) *http.Request {
	out := httptest.NewRequest(r.Method, r.URL.String(), strings.NewReader("a=%zz")).WithContext(r.Context())
	out.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	out.SetPathValue("id", r.PathValue("id"))
	return out
}

// With nothing posted, a compression runs on the conversation's own model
// with the default instructions.
func TestCovCompactRunDefaultsToTheConversationModel(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	u := f.msg(t, "", "user", "hello")
	f.msg(t, u, "assistant", "hi")
	rec := do(f.h.handleCompactRun, f.req("POST", "/c/"+f.convID+"/compact", url.Values{}))
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/c/"+f.convID+"?compact=") {
		t.Fatalf("compact = %d %q %s", rec.Code, loc, rec.Body.String())
	}
	runID := uuid.MustParse(strings.TrimPrefix(loc, "/c/"+f.convID+"?compact="))
	run, err := f.q.GetStreamRunByID(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Purpose != "compression" || run.ModelID != f.fx.modelID || run.ProviderID == nil || *run.ProviderID != f.fx.providerID {
		t.Errorf("run = purpose %q model %q provider %v", run.Purpose, run.ModelID, run.ProviderID)
	}
}

// The profile's own compression instructions are used when none are posted.
func TestCovCompactCardUsesTheProfileGuideAndModel(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t).full(t)
	conv, err := f.q.GetConversationByID(context.Background(), f.fx.convID)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE profiles SET compression_guide = 'Keep every decision.', compression_provider_id = $2, compression_model_id = $3 WHERE id = $1`, conv.ProfileID, f.fx.providerID, f.fx.modelID)
	f.exec(t, `UPDATE user_models SET favorite = true WHERE model_id = $1`, f.fx.modelID)
	f.exec(t, `UPDATE conversations SET settings = '{}' WHERE id = $1`, f.fx.convID)
	u := f.msg(t, "", "user", "hello")
	f.msg(t, u, "assistant", "hi")

	page := do(f.h.handleCompactPage, f.req("GET", "/c/"+f.convID+"/compact", nil)).Body.String()
	for _, want := range []string{"Keep every decision.", "From the test profile. Edits apply to this run only.", `label="Favorites"`} {
		if !strings.Contains(page, want) {
			t.Errorf("compress card missing %q", want)
		}
	}
	if !strings.Contains(page, `value="`+modelValue(f.fx.providerID.String(), f.fx.modelID)+`" selected`) {
		t.Error("the profile's compression model isn't the selected one")
	}

	// While a compression runs, the page shows the compacting card: the run's
	// stream, and the model the profile compresses with.
	run := f.run(t, "running", "compression")
	page = do(f.h.handleCompactPage, f.req("GET", "/c/"+f.convID+"/compact", nil)).Body.String()
	if !strings.Contains(page, "/compact/stream?run="+run.String()) || !strings.Contains(page, "Claude Fake") {
		t.Error("no compacting card naming the model while the compression runs")
	}

	// With nothing posted, the run takes the profile's instructions and model.
	f.exec(t, `UPDATE stream_runs SET status = 'completed', ended_at = now() WHERE id = $1`, run)
	rec := do(f.h.handleCompactRun, f.req("POST", "/c/"+f.convID+"/compact", url.Values{}))
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/c/"+f.convID+"?compact=") {
		t.Fatalf("compact = %d %q", rec.Code, loc)
	}
	started, err := f.q.GetStreamRunByID(context.Background(), uuid.MustParse(strings.TrimPrefix(loc, "/c/"+f.convID+"?compact=")))
	if err != nil || started.Purpose != "compression" || started.ModelID != f.fx.modelID {
		t.Errorf("started run = %+v (%v)", started, err)
	}
}

// A compression the server refuses redraws the page with the failed card.
func TestCovCompactRunRefused(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	f.exec(t, `UPDATE conversations SET settings = '{}' WHERE id = $1`, f.fx.convID)
	rec := do(f.h.handleCompactRun, f.req("POST", "/c/"+f.convID+"/compact", url.Values{"guide": {"Mine."}}))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "Context 1 is unchanged. Choose another model, then retry.") {
		t.Fatalf("refused compact = %d, no failed card: %s", rec.Code, between(body, `id="slot"`, "</form>"))
	}
	if !strings.Contains(body, "Mine.") {
		t.Error("the failed card lost the instructions that were typed")
	}
	runs, _ := f.q.ListStreamRunsByConversation(context.Background(), f.fx.convID)
	if len(runs) != 0 {
		t.Errorf("a refused compression left %d runs", len(runs))
	}
}

func TestCovCompactStopAndStreamReset(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	done := f.run(t, "completed", "compression",
		[2]string{"text_delta", `{"text":"First draft."}`},
		[2]string{"content_reset", `{}`},
		[2]string{"text_delta", `{"text":"Second draft."}`},
	)
	evs := sseEvents(do(f.h.handleCompactStream, f.req("GET", "/c/"+f.convID+"/compact/stream?run="+done.String(), nil)).Body.String())
	if got := lastEvent(evs, "summary"); !strings.Contains(got, "Second draft.") || strings.Contains(got, "First draft.") {
		t.Errorf("summary after a reset = %q", got)
	}
	if got := lastEvent(evs, "done"); got != "/c/"+f.convID {
		t.Errorf("done = %q", got)
	}

	running := f.run(t, "running", "compression")
	if rec := do(f.h.handleCompactStop, f.req("POST", "/c/"+f.convID+"/compact/stop", url.Values{"run": {done.String()}})); rec.Code != http.StatusNotFound {
		t.Errorf("stopping a run that isn't the running one = %d", rec.Code)
	}
	rec := do(f.h.handleCompactStop, f.req("POST", "/c/"+f.convID+"/compact/stop", url.Values{"run": {running.String()}}))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID {
		t.Errorf("stop = %d %q", rec.Code, loc)
	}
}

func TestCovSummaryEditSaveAndDiscard(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	u := f.msg(t, "", "user", "hello")
	a := f.msg(t, u, "assistant", "hi")
	sum := f.msg(t, a, "compression_summary", "First pass.")

	// ?summary=edit turns the review card into its editor.
	page := do(f.h.handleConversation, f.req("GET", "/c/"+f.convID+"?summary=edit", nil)).Body.String()
	if !strings.Contains(page, ">First pass.</textarea>") {
		t.Error("the summary editor doesn't hold the summary")
	}

	if rec := do(f.h.handleSummarySave, f.req("POST", "/c/x/summary", url.Values{"message_id": {sum}, "content": {"  "}})); rec.Code != http.StatusBadRequest {
		t.Errorf("empty summary = %d", rec.Code)
	}
	rec := do(f.h.handleSummarySave, f.req("POST", "/c/x/summary", url.Values{"message_id": {sum}, "content": {"Second pass."}}))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}
	if got := f.h.messageText(f.ctx, sum); got != "Second pass." {
		t.Errorf("summary = %q", got)
	}

	// An archived conversation refuses each write with the reason.
	f.archive(t)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"save":    do(f.h.handleSummarySave, f.req("POST", "/", url.Values{"message_id": {sum}, "content": {"Third."}})),
		"discard": do(f.h.handleSummaryDiscard, f.req("POST", "/", url.Values{"message_id": {sum}})),
		"promote": do(f.h.handleCompactPromote, f.req("POST", "/", url.Values{"message_id": {sum}})),
	} {
		if rec.Code < 400 || !strings.Contains(rec.Body.String(), "archived") {
			t.Errorf("%s on an archived conversation = %d %q", name, rec.Code, rec.Body.String())
		}
	}
	if got := f.h.messageText(f.ctx, sum); got != "Second pass." {
		t.Errorf("summary after the refused writes = %q", got)
	}
}

// --- contexts ---

func TestCovContextViewRenameActivateDelete(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	first := f.promoted(t)
	second := f.activeCtx(t)
	if first == second {
		t.Fatal("promote didn't start a new context")
	}
	cid := map[string]string{"cid": first}

	rec := do(f.h.handleContextView, f.pv("GET", "/c/"+f.convID+"/context/"+first, nil, cid))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "hello") || !strings.Contains(body, "Context 1") {
		t.Fatalf("past context view = %d", rec.Code)
	}
	if !strings.Contains(body, "/context/"+first+"/activate") {
		t.Error("the read-only view has no Make active")
	}

	rec = do(f.h.handleContextRename, f.pv("POST", "/", url.Values{"title": {"  The greeting  "}}, cid))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID+"?tab=contexts" {
		t.Fatalf("rename = %d %q", rec.Code, loc)
	}
	var title *string
	if err := f.pool.QueryRow(context.Background(), `SELECT title FROM contexts WHERE id = $1`, first).Scan(&title); err != nil || title == nil || *title != "The greeting" {
		t.Errorf("context title = %v (%v)", title, err)
	}

	// The active context can't be deleted; a past one can.
	if rec := do(f.h.handleContextDelete, f.pv("POST", "/", nil, map[string]string{"cid": second})); rec.Code != http.StatusBadRequest {
		t.Errorf("deleting the active context = %d", rec.Code)
	}

	if rec := do(f.h.handleContextActivate, f.pv("POST", "/", nil, cid)); rec.Code != http.StatusSeeOther {
		t.Fatalf("activate = %d %s", rec.Code, rec.Body.String())
	}
	if got := f.activeCtx(t); got != first {
		t.Errorf("active context = %s, want the first", got)
	}

	rec = do(f.h.handleContextDelete, f.pv("POST", "/", nil, map[string]string{"cid": second}))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM contexts WHERE conversation_id = $1`, f.fx.convID).Scan(&n); err != nil || n != 1 {
		t.Errorf("contexts left = %d (%v)", n, err)
	}

	f.archive(t)
	if rec := do(f.h.handleContextRename, f.pv("POST", "/", url.Values{"title": {"x"}}, cid)); rec.Code != http.StatusBadRequest {
		t.Errorf("rename on an archived conversation = %d", rec.Code)
	}
}

func TestCovContextActivateRefused(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	first := f.promoted(t)
	f.archive(t)
	rec := do(f.h.handleContextActivate, f.pv("POST", "/", nil, map[string]string{"cid": first}))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("activate on an archived conversation = %d", rec.Code)
	}
	if got := f.activeCtx(t); got == first {
		t.Error("an archived conversation switched contexts")
	}
}

// --- info ---

func TestCovInfoTitleAndDelete(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	f.promoted(t)
	page := do(f.h.handleConversation, f.req("GET", "/c/"+f.convID+"?tab=info&confirm=delete", nil)).Body.String()
	if !strings.Contains(page, "Both contexts and its one turn are deleted for good.") {
		t.Errorf("delete note for two contexts and one turn is wrong: %s", between(page, "deleted for good", "</"))
	}
	if !strings.Contains(page, "set here") {
		t.Error("info doesn't say the model was set on the conversation")
	}

	rec := do(f.h.handleTitleGenerate, f.req("POST", "/", nil))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID+"?tab=info" {
		t.Fatalf("generate = %d %q", rec.Code, loc)
	}
	if got := f.title(t); !strings.HasPrefix(got, "test ") {
		t.Errorf("generated title = %q", got)
	}

	f.archive(t)
	rec = do(f.h.handleTitleSave, f.req("POST", "/", url.Values{"title": {"Typed title"}}))
	body := rec.Body.String()
	if !strings.Contains(body, "Couldn’t save the title.") || !strings.Contains(body, `value="Typed title"`) {
		t.Errorf("refused title save = %d, page lost the reason or what was typed", rec.Code)
	}

	rec = do(f.h.handleInfoDelete, f.req("POST", "/", nil))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/chats" {
		t.Fatalf("delete = %d %q", rec.Code, loc)
	}
	if _, err := f.q.GetConversationByID(context.Background(), f.fx.convID); err == nil {
		t.Error("the conversation is still there after delete")
	}
}

func TestCovInfoDeleteNotes(t *testing.T) {
	t.Parallel()
	h := New(Deps{})
	note := func(rows ...ctxRowVM) string {
		vm := convVM{ID: "c"}
		vm.Inspector.Contexts = rows
		h.fillInfo(context.Background(), &vm, &psmithv1.Conversation{}, false)
		return vm.Inspector.Info.DeleteNote
	}
	for want, rows := range map[string][]ctxRowVM{
		"Its context is deleted for good. Archive keeps it instead.":                        {{}},
		"Both contexts are deleted for good. Archive keeps them instead.":                   {{}, {}},
		"All 3 contexts and its one turn are deleted for good. Archive keeps them instead.": {{Turns: 1}, {}, {}},
		"All 3 contexts and all 5 turns are deleted for good. Archive keeps them instead.":  {{Turns: 2}, {Turns: 3}, {}},
		"Its context and all 2 turns are deleted for good. Archive keeps them instead.":     {{Turns: 2}},
	} {
		if got := note(rows...); got != want {
			t.Errorf("note for %d contexts = %q, want %q", len(rows), got, want)
		}
	}
	vm := convVM{ID: "c", Model: modelChipVM{Provider: "Anthropic"}}
	h.fillInfo(context.Background(), &vm, &psmithv1.Conversation{}, false)
	if got := vm.Inspector.Info.ModelSub; got != "Anthropic · from the profile" {
		t.Errorf("model source = %q", got)
	}
	if got := joinDot("", "set here"); got != "set here" {
		t.Errorf("joinDot with no provider = %q", got)
	}
}

// --- elicitation ---

func TestCovElicitRespond(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	eid := map[string]string{"eid": uuid.NewString()}
	// The elicitation is gone by the time the answer arrives: the card still
	// clears, by redirect or by the composer coming back in its place.
	rec := do(f.h.handleElicitRespond, f.pv("POST", "/c/x/elicit/y", url.Values{"action": {"accept"}, "field_index": {"docs"}, "other": {"ignored"}}, eid))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID {
		t.Errorf("plain answer = %d %q", rec.Code, loc)
	}
	r := f.pv("POST", "/c/x/elicit/y", url.Values{}, eid)
	r.Header.Set("HX-Request", "true")
	rec = do(f.h.handleElicitRespond, r)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="composer"`) {
		t.Errorf("htmx answer = %d, composer didn't come back", rec.Code)
	}

	if got := elicitEvent(context.Background(), "c", []byte(`[]`), "tool"); got != "" {
		t.Errorf("a payload that isn't an object drew a card: %s", got)
	}
	card := elicitEvent(context.Background(), "c", []byte(`{"elicitation_id":"e1","message":"Which?","tool":"named_tool","requested_schema":{"properties":{"n":{"type":"integer","default":3},"ok":{"type":"boolean","default":true},"s":{"type":"string","default":"x"}}}}`), "fallback_tool")
	if !strings.Contains(card, "named_tool") || strings.Contains(card, "fallback_tool") {
		t.Errorf("the payload's own tool name didn't win: %s", card)
	}
	if fields := parseElicitFields([]byte(`"nope"`)); fields != nil {
		t.Errorf("fields from a schema that isn't an object = %+v", fields)
	}
	fields := parseElicitFields([]byte(`{"properties":{"n":{"type":"integer","default":3},"s":{"type":"string","default":"x"}}}`))
	if len(fields) != 2 || fields[0].Default != "3" || fields[1].Default != "x" {
		t.Errorf("defaults = %+v", fields)
	}
}

// --- conversation settings ---

func TestCovMergeCallExtras(t *testing.T) {
	t.Parallel()
	tr, fa := true, false
	seed, lowSeed, cc := int32(7), int32(1), int32(2)
	fp := 0.5
	ttl5, ttl1 := psmithv1.CacheTTL_CACHE_TTL_5M, psmithv1.CacheTTL_CACHE_TTL_1H
	hi := &psmithv1.CallSettings{
		Thinking:  &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_HIGH},
		Anthropic: &psmithv1.AnthropicExtras{CacheTtl: &ttl5},
		Openai:    &psmithv1.OpenAIExtras{Seed: &seed},
	}
	lo := &psmithv1.CallSettings{
		StopSequences: []string{"END"},
		Thinking:      &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_LOW},
		Anthropic:     &psmithv1.AnthropicExtras{CacheEnabled: &tr, CacheTtl: &ttl1},
		Openai:        &psmithv1.OpenAIExtras{Seed: &lowSeed, FrequencyPenalty: &fp, ParallelToolCalls: &fa},
		Google:        &psmithv1.GoogleExtras{CandidateCount: &cc},
	}
	out := mergeCall(hi, lo)
	if out.GetThinking().GetEffort() != psmithv1.ThinkingEffort_THINKING_EFFORT_HIGH {
		t.Errorf("thinking = %v, want the higher layer's", out.GetThinking().GetEffort())
	}
	if out.GetAnthropic().GetCacheTtl() != ttl5 || !out.GetAnthropic().GetCacheEnabled() {
		t.Errorf("anthropic = %v", out.GetAnthropic())
	}
	if out.GetOpenai().GetSeed() != 7 || out.GetOpenai().GetFrequencyPenalty() != 0.5 || out.GetOpenai().ParallelToolCalls == nil || out.GetOpenai().GetParallelToolCalls() {
		t.Errorf("openai = %v", out.GetOpenai())
	}
	if out.GetGoogle().GetCandidateCount() != 2 || len(out.GetStopSequences()) != 1 {
		t.Errorf("google %v stops %v", out.GetGoogle(), out.GetStopSequences())
	}

	// Blocks only the lower layer has fall through; ones neither has are empty.
	out = mergeCall(nil, lo)
	if out.GetThinking().GetEffort() != psmithv1.ThinkingEffort_THINKING_EFFORT_LOW || out.GetAnthropic().GetCacheTtl() != ttl1 || out.GetOpenai().GetSeed() != 1 {
		t.Errorf("fall-through = %v", out)
	}
	if got := mergeCall(hi, nil); got != hi {
		t.Error("with no lower layer the higher one should come back as is")
	}
	out = mergeCall(&psmithv1.CallSettings{}, &psmithv1.CallSettings{})
	if out.Thinking != nil || out.Anthropic != nil || out.Openai != nil || out.Google != nil {
		t.Errorf("merge of two empty layers set something: %v", out)
	}
}

func TestCovConvSettingsSaveProviderExtras(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t).full(t)
	rec := do(f.h.handleConvSettingsSave, f.req("POST", "/", url.Values{
		"temperature": {"hot"}, "top_k": {"9999999999999"}, "stop_sequences": {" END , ,STOP"},
		"anth_cache_enabled": {"on"}, "anth_cache_ttl": {"5m"},
		"oai_seed": {"42"}, "oai_frequency_penalty": {"0.25"}, "oai_presence_penalty": {"0.5"}, "oai_parallel_tool_calls": {"off"},
		"goog_candidate_count": {"2"}, "include_thinking_in_history": {"on"},
	}))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID+"?tab=settings" {
		t.Fatalf("save = %d %q %s", rec.Code, loc, rec.Body.String())
	}
	got, err := f.h.convos.GetConversation(f.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: f.convID}))
	if err != nil {
		t.Fatal(err)
	}
	s := got.Msg.GetConversation().GetSettings()
	cs := s.GetCallSettings()
	if cs.Temperature != nil || cs.TopK != nil {
		t.Errorf("values that don't parse were saved: temp %v top_k %v", cs.Temperature, cs.TopK)
	}
	if strings.Join(cs.GetStopSequences(), "|") != "END|STOP" {
		t.Errorf("stops = %v", cs.GetStopSequences())
	}
	if !cs.GetAnthropic().GetCacheEnabled() || cs.GetAnthropic().GetCacheTtl() != psmithv1.CacheTTL_CACHE_TTL_5M {
		t.Errorf("anthropic = %v", cs.GetAnthropic())
	}
	if o := cs.GetOpenai(); o.GetSeed() != 42 || o.GetFrequencyPenalty() != 0.25 || o.GetPresencePenalty() != 0.5 || o.ParallelToolCalls == nil || o.GetParallelToolCalls() {
		t.Errorf("openai = %v", cs.GetOpenai())
	}
	if cs.GetGoogle().GetCandidateCount() != 2 || !s.GetIncludeThinkingInHistory() {
		t.Errorf("google %v, thinking in history %v", cs.GetGoogle(), s.IncludeThinkingInHistory)
	}
	if s.GetDefaultModelId() != f.fx.modelID {
		t.Errorf("the save dropped the conversation's model: %q", s.GetDefaultModelId())
	}

	// The settings tab draws the provider's own extras with what was saved.
	tab := func() string {
		return do(f.h.handleConversation, f.req("GET", "/c/"+f.convID+"?tab=settings", nil)).Body.String()
	}
	if body := tab(); !strings.Contains(body, `name="anth_cache_ttl"`) || strings.Contains(body, `name="oai_seed"`) {
		t.Error("an Anthropic conversation's settings tab has the wrong extras")
	}
	f.exec(t, `UPDATE user_model_providers SET type = 'openai' WHERE id = $1`, f.fx.providerID)
	body := tab()
	for _, want := range []string{`name="oai_seed"`, `value="42"`, `name="oai_frequency_penalty"`, `value="0.25"`, `name="oai_presence_penalty"`, `name="oai_parallel_tool_calls"`} {
		if !strings.Contains(body, want) {
			t.Errorf("OpenAI settings tab missing %s", want)
		}
	}
	f.exec(t, `UPDATE user_model_providers SET type = 'google' WHERE id = $1`, f.fx.providerID)
	if body := tab(); !strings.Contains(body, `name="goog_candidate_count"`) || !strings.Contains(body, `value="2"`) {
		t.Error("Google settings tab doesn't show the saved candidate count")
	}

	f.archive(t)
	if rec := do(f.h.handleConvSettingsSave, f.req("POST", "/", url.Values{"temperature": {"1"}})); rec.Code != http.StatusInternalServerError {
		t.Errorf("save on an archived conversation = %d", rec.Code)
	}
}

func TestCovFormCacheTTL(t *testing.T) {
	t.Parallel()
	get := func(v string) *psmithv1.CacheTTL {
		r := httptest.NewRequest("POST", "/", strings.NewReader(url.Values{"ttl": {v}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return formCacheTTL(r, "ttl")
	}
	if v := get("5m"); v == nil || *v != psmithv1.CacheTTL_CACHE_TTL_5M {
		t.Errorf("5m = %v", v)
	}
	if v := get("1h"); v == nil || *v != psmithv1.CacheTTL_CACHE_TTL_1H {
		t.Errorf("1h = %v", v)
	}
	if v := get("forever"); v != nil {
		t.Errorf("unknown ttl = %v", *v)
	}
}

func TestCovConvPluginOverrideActions(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	post := func(form url.Values) *httptest.ResponseRecorder {
		return do(f.h.handleConvPluginOverride, f.req("POST", "/", form))
	}
	// Without the plugin catalog there's no form to draw, so settings post as JSON.
	if rec := post(url.Values{"action": {"add"}, "plugin_name": {"basic_grounding"}, "config": {"{not json"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON = %d", rec.Code)
	}
	if len(f.convPlugins(t)) != 0 {
		t.Fatal("invalid JSON still attached the plugin")
	}
	if rec := post(url.Values{"action": {"add"}, "plugin_name": {"basic_grounding"}, "config": {`{"note":"a"}`}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("add = %d %s", rec.Code, rec.Body.String())
	}
	if rec := post(url.Values{"action": {"add"}, "plugin_name": {"memory"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("add second = %d %s", rec.Code, rec.Body.String())
	}
	ps := f.convPlugins(t)
	if len(ps) != 2 || ps[0].GetPluginName() != "basic_grounding" || string(ps[0].GetConfig()) == "" || ps[1].GetOrdinal() <= ps[0].GetOrdinal() {
		t.Fatalf("after two adds: %v", ps)
	}
	var cfg map[string]string
	if err := json.Unmarshal(ps[0].GetConfig(), &cfg); err != nil || cfg["note"] != "a" {
		t.Errorf("stored config = %s", ps[0].GetConfig())
	}

	// Disable keeps the row, marked off; config on the same plugin edits it in place.
	if rec := post(url.Values{"action": {"disable"}, "plugin_name": {"basic_grounding"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("disable = %d", rec.Code)
	}
	ps = f.convPlugins(t)
	if len(ps) != 2 || !ps[0].GetDisabled() {
		t.Errorf("after disable: %v", ps)
	}
	if rec := post(url.Values{"action": {"config"}, "plugin_name": {"basic_grounding"}, "config": {`{"note":"b"}`}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("config = %d", rec.Code)
	}
	ps = f.convPlugins(t)
	if len(ps) != 2 || ps[0].GetDisabled() || !strings.Contains(string(ps[0].GetConfig()), `"b"`) {
		t.Errorf("after config: %v", ps)
	}
	if rec := post(url.Values{"action": {"restore"}, "plugin_name": {"memory"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("restore = %d", rec.Code)
	}
	if ps = f.convPlugins(t); len(ps) != 1 || ps[0].GetPluginName() != "basic_grounding" {
		t.Errorf("after restore: %v", ps)
	}

	f.archive(t)
	if rec := post(url.Values{"action": {"remove"}, "plugin_name": {"basic_grounding"}}); rec.Code != http.StatusInternalServerError {
		t.Errorf("override on an archived conversation = %d", rec.Code)
	}
	if rec := do(f.h.handleConvPluginsSave, f.req("POST", "/", url.Values{"clear": {"1"}})); rec.Code != http.StatusBadRequest {
		t.Errorf("plugins save on an archived conversation = %d", rec.Code)
	}
}

func TestCovPluginConfigJSONEditor(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	name := map[string]string{"name": "basic_grounding"}
	if rec := do(f.h.handlePluginConfigSave, f.pv("POST", "/", url.Values{"config": {"{}"}}, name)); rec.Code != http.StatusNotFound {
		t.Errorf("config save of a plugin that isn't attached = %d", rec.Code)
	}
	if rec := do(f.h.handleConvPluginOverride, f.req("POST", "/", url.Values{"action": {"add"}, "plugin_name": {"basic_grounding"}})); rec.Code != http.StatusSeeOther {
		t.Fatalf("add = %d", rec.Code)
	}
	// Without the plugin catalog the settings are edited as JSON.
	if rec := do(f.h.handlePluginConfigSave, f.pv("POST", "/", url.Values{"config": {"{oops"}}, name)); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid JSON = %d", rec.Code)
	}
	rec := do(f.h.handlePluginConfigSave, f.pv("POST", "/", url.Values{"config": {`{"include_date_time":false}`}}, name))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID+"?tab=plugins" {
		t.Fatalf("save = %d %q", rec.Code, loc)
	}
	if ps := f.convPlugins(t); len(ps) != 1 || !strings.Contains(string(ps[0].GetConfig()), "false") {
		t.Errorf("stored = %v", ps)
	}

	// With the catalog, the page draws the plugin's own fields from what's stored.
	full := f.full(t)
	page := do(full.h.handlePluginConfig, full.pv("GET", "/", nil, name))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `name="cfg_include_date_time"`) {
		t.Errorf("config page = %d, no field for include_date_time", page.Code)
	}
	if rec := do(full.h.handlePluginConfig, full.pv("GET", "/", nil, map[string]string{"name": "memory"})); rec.Code != http.StatusNotFound {
		t.Errorf("config of a plugin that isn't attached = %d", rec.Code)
	}

	f.archive(t)
	if rec := do(f.h.handlePluginConfigSave, f.pv("POST", "/", url.Values{"config": {`{}`}}, name)); rec.Code != http.StatusBadRequest {
		t.Errorf("save on an archived conversation = %d", rec.Code)
	}
}

// --- plugin panel ---

func TestCovPluginPanelActionAndErrors(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t).full(t)
	conv, err := f.q.GetConversationByID(context.Background(), f.fx.convID)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO profile_plugins (profile_id, ordinal, plugin_name, config_encrypted) VALUES ($1, 0, 'context_packs', $2)`,
		conv.ProfileID, []byte(`{"packs":[{"id":"lore","name":"Lore","description":"World background","body":"Long ago."}]}`))
	name := map[string]string{"name": "context_packs"}

	page := do(f.h.handlePluginPanel, f.pv("GET", "/", nil, name)).Body.String()
	if !strings.Contains(page, "Lore") || !strings.Contains(page, "World background") {
		t.Fatal("the panel doesn't list the pack")
	}

	hx := f.pv("POST", "/", url.Values{"action": {"arm?id=lore"}}, name)
	hx.Header.Set("HX-Request", "true")
	rec := do(f.h.handlePluginAction, hx)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "disarm") {
		t.Errorf("htmx arm = %d, panel body doesn't offer disarm: %s", rec.Code, rec.Body.String())
	}
	rec = do(f.h.handlePluginAction, f.pv("POST", "/", url.Values{"action": {"disarm?id=lore"}}, name))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID+"/panel/context_packs" {
		t.Errorf("plain disarm = %d %q", rec.Code, loc)
	}
	var state string
	if err := f.pool.QueryRow(context.Background(), `SELECT state_json::text FROM plugin_conversation_state WHERE conversation_id = $1`, f.fx.convID).Scan(&state); err != nil || strings.Contains(state, "lore") {
		t.Errorf("state after disarm = %q (%v)", state, err)
	}

	// An action the plugin refuses comes back as the panel's error line.
	hx = f.pv("POST", "/", url.Values{"action": {"arm?id=nope"}}, name)
	hx.Header.Set("HX-Request", "true")
	if body := do(f.h.handlePluginAction, hx).Body.String(); !strings.Contains(body, "nope") {
		t.Errorf("refused action didn't say why: %s", body)
	}
	other := f.other("POST", "/", url.Values{"action": {"arm?id=lore"}})
	other.SetPathValue("name", "context_packs")
	if rec := do(f.h.handlePluginAction, other); rec.Code != http.StatusNotFound {
		t.Errorf("action on someone else's conversation = %d", rec.Code)
	}
	if rec := do(f.h.handlePluginPanel, f.pv("GET", "/", nil, map[string]string{"name": "no_such_plugin"})); rec.Code != http.StatusNotFound && !strings.Contains(rec.Body.String(), "no_such_plugin") {
		t.Errorf("panel of an unknown plugin = %d", rec.Code)
	}
}

func TestCovPanelParts(t *testing.T) {
	t.Parallel()
	parts := panelParts([]*psmithv1.UIFragment{
		{Component: "card_list", Props: []byte(`{"items":[{"title":"Docs","action":"external:https://example.test/docs"},{"title":"Plain"}]}`)},
		{Component: "mystery", Props: []byte(`{"a":1}`)},
	})
	if len(parts) != 2 || len(parts[0].Cards) != 2 {
		t.Fatalf("parts = %+v", parts)
	}
	if c := parts[0].Cards[0]; c.External != "https://example.test/docs" || c.Action != "" {
		t.Errorf("external card = %+v", c)
	}
	if parts[1].Kind != "raw" || !strings.Contains(parts[1].HTML, `"a": 1`) {
		t.Errorf("unknown component = %+v", parts[1])
	}
	if got := actionValue(panelCardVM{Action: "arm", Params: map[string]string{"id": "a b"}}); got != "arm?id=a+b" {
		t.Errorf("actionValue = %q", got)
	}
}
