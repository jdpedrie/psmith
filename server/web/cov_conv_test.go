package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	_ "github.com/jdpedrie/psmith/plugins/context_packs"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/store"
)

func (f convFixture) htmx(method, path string, form url.Values) *http.Request {
	r := f.req(method, path, form)
	r.Header.Set("HX-Request", "true")
	return r
}

func (f convFixture) other(method, path string, form url.Values) *http.Request {
	r := f.req(method, path, form)
	r.SetPathValue("id", uuid.NewString())
	return r
}

func (f convFixture) title(t *testing.T) string {
	t.Helper()
	got, err := f.h.convos.GetConversation(f.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: f.convID}))
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	return got.Msg.GetConversation().GetTitle()
}

func (f convFixture) archive(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE conversations SET archived_at = now() WHERE id = $1`, f.fx.convID); err != nil {
		t.Fatalf("archive: %v", err)
	}
}

// run stores a finished stream run on the fixture's conversation with the
// given chunks, so a subscriber replays exactly these and then the terminal.
func (f convFixture) run(t *testing.T, status, purpose string, chunks ...[2]string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	id, _ := uuid.NewV7()
	if _, err := f.q.CreateStreamRun(ctx, store.CreateStreamRunParams{ID: id, ConversationID: f.fx.convID, ContextID: f.ctxID, ModelID: f.fx.modelID, Status: status, Purpose: purpose}); err != nil {
		t.Fatalf("CreateStreamRun: %v", err)
	}
	for i, c := range chunks {
		if err := f.q.InsertStreamChunk(ctx, store.InsertStreamChunkParams{StreamRunID: id, Sequence: int64(i + 1), ChunkType: c[0], Payload: []byte(c[1])}); err != nil {
			t.Fatalf("InsertStreamChunk: %v", err)
		}
	}
	return id
}

// sseEvents splits a recorded SSE body into (event, data) pairs.
func sseEvents(body string) [][2]string {
	var out [][2]string
	for _, block := range strings.Split(body, "\n\n") {
		var name string
		var data []string
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = v
			} else if v, ok := strings.CutPrefix(line, "data: "); ok {
				data = append(data, v)
			} else if line == "data:" {
				data = append(data, "")
			}
		}
		if name != "" {
			out = append(out, [2]string{name, strings.Join(data, "\n")})
		}
	}
	return out
}

func lastEvent(evs [][2]string, name string) string {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i][0] == name {
			return evs[i][1]
		}
	}
	return ""
}

func TestCovConvHandlersRefuseAnUnknownConversation(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	u := f.msg(t, "", "user", "hi")
	row := f.other("GET", "/c/x/message/"+u, nil)
	row.SetPathValue("mid", u)
	file := f.other("GET", "/c/x/file/y", nil)
	file.SetPathValue("fid", uuid.NewString())
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"row":      do(f.h.handleMessageRow, row),
		"head":     do(f.h.handleHead, f.other("GET", "/c/x/head", nil)),
		"branch":   do(f.h.handleBranch, f.other("POST", "/c/x/branch", url.Values{"message_id": {u}})),
		"file":     do(f.h.handleFilePage, file),
		"page":     do(f.h.handleConversation, f.other("GET", "/c/x", nil)),
		"messages": do(f.h.handleMessagesPartial, f.other("GET", "/c/x/partials/messages", nil)),
		"stream":   do(f.h.handleStream, f.other("GET", "/c/x/stream?run="+uuid.NewString(), nil)),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s on someone else's conversation = %d, want 404", name, rec.Code)
		}
	}
	if rec := do(f.h.handleBranch, f.req("POST", "/c/"+f.convID+"/branch", url.Values{})); rec.Code != http.StatusBadRequest {
		t.Errorf("branch without a message = %d", rec.Code)
	}
	if rec := do(f.h.handleStream, f.req("GET", "/c/"+f.convID+"/stream?run=nope", nil)); rec.Code != http.StatusBadRequest {
		t.Errorf("stream with a malformed run = %d", rec.Code)
	}
}

// The context-start strip edits the prompt or the summary it started from in
// place: ?m=<id>&s=edit opens the strip with that message's text in the form.
func TestCovStartStripEditsItsPromptAndSummary(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	u := f.msg(t, "", "user", "hello")
	a := f.msg(t, u, "assistant", "hi")
	sum := f.msg(t, a, "compression_summary", "We decided to render eagerly.")
	if rec := do(f.h.handleCompactPromote, f.req("POST", "/c/"+f.convID+"/promote", url.Values{"message_id": {sum}})); rec.Code != http.StatusSeeOther {
		t.Fatalf("promote = %d %s", rec.Code, rec.Body.String())
	}
	c, err := f.h.loadConversation(f.ctx, f.req("GET", "/c/"+f.convID, nil), f.convID)
	if err != nil {
		t.Fatal(err)
	}
	var start *startVM
	for _, it := range c.Items {
		if it.Role == "start" {
			start = it.Start
			if !strings.Contains(it.Strip, "Context 2 · started from a summary of 1 turn") {
				t.Errorf("strip label = %q", it.Strip)
			}
		}
	}
	if start == nil || start.SummaryID == "" || start.PromptID == "" {
		t.Fatalf("promoted context has no start strip with a prompt and summary: %+v", start)
	}
	if start.Open || start.Editing != "" {
		t.Errorf("strip opened without being asked: %+v", start)
	}

	r := f.req("GET", "/c/"+f.convID+"?m="+start.SummaryID+"&s=edit", nil)
	h := f.h
	h.applyPageState(f.ctx, r, &c)
	if !start.Open || start.Editing != start.SummaryID || start.EditText != "We decided to render eagerly." {
		t.Errorf("summary edit state = open %v editing %q text %q", start.Open, start.Editing, start.EditText)
	}
	page := do(f.h.handleConversation, f.req("GET", "/c/"+f.convID+"?m="+start.PromptID+"&s=edit", nil)).Body.String()
	if !strings.Contains(page, ">You are concise.</textarea>") {
		t.Error("editing the prompt didn't put its text in the form")
	}
	if got := f.h.messageText(f.ctx, uuid.NewString()); got != "" {
		t.Errorf("text of a message that doesn't exist = %q", got)
	}
}

func TestCovGenerateTitle(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	rec := do(f.h.handleGenerateTitle, f.req("POST", "/c/"+f.convID+"/title/generate", url.Values{}))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID+"?rename=1" {
		t.Fatalf("plain generate = %d %q", rec.Code, loc)
	}
	// No title model on the profile: the derived title is what's stored.
	derived := f.title(t)
	if !strings.HasPrefix(derived, "test ") {
		t.Fatalf("stored title = %q, want one derived from the profile name", derived)
	}
	if _, err := f.pool.Exec(context.Background(), `UPDATE conversations SET title = 'typed by hand' WHERE id = $1`, f.fx.convID); err != nil {
		t.Fatal(err)
	}
	body := do(f.h.handleGenerateTitle, f.htmx("POST", "/c/"+f.convID+"/title/generate", url.Values{})).Body.String()
	if !strings.Contains(body, `id="conv-title"`) || !strings.Contains(body, `value="`+derived+`"`) {
		t.Errorf("htmx generate didn't reopen the rename form with the new title: %s", body)
	}
	if got := f.title(t); got != derived {
		t.Errorf("title after the second generate = %q, want %q", got, derived)
	}
}

// A refused rename keeps the form open with what was typed and the reason.
func TestCovRenameRefused(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	f.archive(t)

	rec := do(f.h.handleRename, f.req("POST", "/c/"+f.convID+"/rename", url.Values{"title": {"New name"}}))
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || loc.Query().Get("rename") != "1" || !strings.Contains(loc.Query().Get("error"), "archived") {
		t.Fatalf("plain refused rename = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	rec = do(f.h.handleRename, f.htmx("POST", "/c/"+f.convID+"/rename", url.Values{"title": {"New name"}}))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `value="New name"`) || !strings.Contains(body, "archived") {
		t.Errorf("htmx refused rename = %d %s", rec.Code, body)
	}
	if got := f.title(t); got == "New name" {
		t.Error("an archived conversation was renamed")
	}

	// Generate on an archived conversation is not refused by the service, but
	// one that isn't the caller's is, and there's no page to redraw.
	rec = do(f.h.handleGenerateTitle, f.other("POST", "/c/x/title/generate", url.Values{"title": {"kept"}}))
	if l := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || !strings.Contains(l, "rename=1&error=") {
		t.Errorf("plain generate on a missing conversation = %d %q", rec.Code, l)
	}
	hx := f.other("POST", "/c/x/title/generate", url.Values{})
	hx.Header.Set("HX-Request", "true")
	if rec := do(f.h.handleGenerateTitle, hx); rec.Code != http.StatusNotFound {
		t.Errorf("htmx generate on a missing conversation = %d", rec.Code)
	}
}

func TestCovStopAndActiveRuns(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	if got := f.h.activeRunIDs(f.req("GET", "/", nil), f.convID); len(got) != 0 {
		t.Fatalf("runs on an idle conversation = %v", got)
	}
	compress := f.run(t, "running", "compression")
	if got := f.h.activeRunID(f.req("GET", "/", nil), f.convID); got != "" {
		t.Errorf("a compression run was offered as the live reply: %s", got)
	}
	reply := f.run(t, "running", "assistant_response")
	if got := f.h.activeRunID(f.req("GET", "/", nil), f.convID); got != reply.String() {
		t.Errorf("live reply = %q, want %s", got, reply)
	}
	got := f.h.activeRunIDs(f.req("GET", "/", nil), f.convID)
	if len(got) != 2 || !strings.Contains(strings.Join(got, " "), compress.String()) || !strings.Contains(strings.Join(got, " "), reply.String()) {
		t.Errorf("active runs = %v, want both", got)
	}

	// Without a signed-in caller, or with an id that isn't one, there are none.
	anon := httptest.NewRequest("GET", "/", nil)
	if f.h.activeRunID(anon, f.convID) != "" || f.h.activeRunIDs(anon, f.convID) != nil {
		t.Error("an anonymous request saw runs")
	}
	if f.h.activeRunID(f.req("GET", "/", nil), "not-a-uuid") != "" || f.h.activeRunIDs(f.req("GET", "/", nil), "not-a-uuid") != nil {
		t.Error("a malformed conversation id saw runs")
	}

	// The page of a conversation with a reply in flight draws the live row.
	page := do(f.h.handleConversation, f.req("GET", "/c/"+f.convID, nil)).Body.String()
	if !strings.Contains(page, "/stream?run="+reply.String()) {
		t.Error("the page didn't join the running reply")
	}
	part := do(f.h.handleMessagesPartial, f.req("GET", "/c/"+f.convID+"/partials/messages", nil)).Body.String()
	if !strings.Contains(part, "/stream?run="+reply.String()) {
		t.Error("the messages partial didn't join the running reply")
	}

	// Stop walks every run; ones the supervisor doesn't hold live are a no-op.
	if rec := do(f.h.handleStop, f.req("POST", "/c/"+f.convID+"/stop", nil)); rec.Code != http.StatusNoContent {
		t.Errorf("stop = %d", rec.Code)
	}
}

func TestCovContinueAndChoiceFailBack(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	wantError := func(name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		loc, _ := url.Parse(rec.Header().Get("Location"))
		if rec.Code != http.StatusSeeOther || loc.Path != "/c/"+f.convID || loc.Query().Get("error") == "" {
			t.Errorf("%s = %d %q, want a redirect carrying the reason", name, rec.Code, rec.Header().Get("Location"))
		}
	}
	wantError("continue from a missing parent", do(f.h.handleContinue, f.req("POST", "/c/"+f.convID+"/continue", url.Values{"parent_message_id": {uuid.NewString()}})))
	wantError("plugin action on a plugin that isn't attached", do(f.h.handleChoice, f.req("POST", "/c/"+f.convID+"/choice", url.Values{"choice": {"plugin:arm?id=a"}, "plugin": {"context_packs"}})))
	wantError("edit of a missing message", func() *httptest.ResponseRecorder {
		r := f.req("POST", "/c/"+f.convID+"/message/x/edit", url.Values{"content": {"x"}})
		r.SetPathValue("mid", uuid.NewString())
		return do(f.h.handleEditSave, r)
	}())
	wantError("delete of a missing message", func() *httptest.ResponseRecorder {
		r := f.req("POST", "/c/"+f.convID+"/message/x/delete", nil)
		r.SetPathValue("mid", uuid.NewString())
		return do(f.h.handleMessageDelete, r)
	}())
	f.archive(t)
	wantError("send choice on an archived conversation", do(f.h.handleChoice, f.req("POST", "/c/"+f.convID+"/choice", url.Values{"choice": {"send:B"}})))
	u := f.msg(t, "", "user", "q")
	wantError("branch on an archived conversation", do(f.h.handleBranch, f.req("POST", "/c/"+f.convID+"/branch", url.Values{"message_id": {u}})))
}

// A plugin control in a reply posts "plugin:<action>?<params>" and the
// handler hands the action and its params to the named plugin.
func TestCovChoiceInvokesThePluginAction(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	conv, err := f.q.GetConversationByID(context.Background(), f.fx.convID)
	if err != nil {
		t.Fatal(err)
	}
	cfg := []byte(`{"packs":[{"id":"lore","name":"Lore","description":"World background","body":"Long ago."}]}`)
	if _, err := f.q.InsertProfilePlugin(context.Background(), store.InsertProfilePluginParams{ProfileID: conv.ProfileID, Ordinal: 0, PluginName: "context_packs", ConfigEncrypted: cfg}); err != nil {
		t.Fatalf("InsertProfilePlugin: %v", err)
	}
	rec := do(f.h.handleChoice, f.req("POST", "/c/"+f.convID+"/choice", url.Values{"choice": {"plugin:arm?id=lore"}, "plugin": {"context_packs"}}))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID {
		t.Fatalf("plugin choice = %d %q", rec.Code, loc)
	}
	var state []byte
	if err := f.pool.QueryRow(context.Background(), `SELECT state_json FROM plugin_conversation_state WHERE conversation_id = $1 AND plugin_name = 'context_packs'`, f.fx.convID).Scan(&state); err != nil {
		t.Fatalf("no plugin state stored: %v", err)
	}
	var q struct {
		Armed []string `json:"armed"`
	}
	if err := json.Unmarshal(state, &q); err != nil || len(q.Armed) != 1 || q.Armed[0] != "lore" {
		t.Errorf("stored state = %s, want lore armed", state)
	}
}

func TestCovEditSaveToAssistantRole(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	u := f.msg(t, "", "user", "mine")
	r := f.req("POST", "/c/"+f.convID+"/message/"+u+"/edit", url.Values{"content": {"now the model's"}, "role": {"assistant"}, "resend": {"1"}})
	r.SetPathValue("mid", u)
	rec := do(f.h.handleEditSave, r)
	// Resend only applies to a user turn, so this lands on the plain page.
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID {
		t.Fatalf("edit = %d %q", rec.Code, loc)
	}
	got, _ := f.h.convos.GetMessage(f.ctx, connect.NewRequest(&psmithv1.GetMessageRequest{Id: u}))
	if m := got.Msg.GetMessage(); m.GetRole() != psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT || m.GetContent() != "now the model's" {
		t.Errorf("edited = %v %q", m.GetRole(), m.GetContent())
	}

	// Resend on a user turn that can't run falls back with the reason.
	u2 := f.msg(t, "", "user", "again")
	if _, err := f.pool.Exec(context.Background(), `UPDATE conversations SET settings = '{}' WHERE id = $1`, f.fx.convID); err != nil {
		t.Fatal(err)
	}
	r = f.req("POST", "/c/"+f.convID+"/message/"+u2+"/edit", url.Values{"content": {"edited"}, "resend": {"1"}})
	r.SetPathValue("mid", u2)
	rec = do(f.h.handleEditSave, r)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/c/"+f.convID+"?error=") {
		t.Errorf("resend with no model = %d %q", rec.Code, loc)
	}
	got, _ = f.h.convos.GetMessage(f.ctx, connect.NewRequest(&psmithv1.GetMessageRequest{Id: u2}))
	if got.Msg.GetMessage().GetContent() != "edited" {
		t.Error("the edit was lost when the resend failed")
	}
}

func TestCovUploadEdges(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	post := func(h *Handler, name, mime string, data []byte) *httptest.ResponseRecorder {
		body, ct := uploadBody(t, name, mime, data)
		r := httptest.NewRequest("POST", "/c/"+f.convID+"/upload", body).WithContext(f.ctx)
		r.Header.Set("Content-Type", ct)
		r.SetPathValue("id", f.convID)
		return do(h.handleUpload, r)
	}
	if rec := post(f.h, "empty.txt", "text/plain", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("an empty file = %d, want 400", rec.Code)
	}

	// A browser that doesn't know the type sends octet-stream; the bytes decide.
	rec := post(f.h, "shot", "application/octet-stream", []byte("\x89PNG\r\n\x1a\nfake"))
	m := attachmentID.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || m == nil {
		t.Fatalf("octet-stream upload = %d %s", rec.Code, rec.Body.String())
	}
	var mime string
	if err := f.pool.QueryRow(context.Background(), `SELECT mime_type FROM files WHERE id = $1`, m[1]).Scan(&mime); err != nil || mime != "image/png" {
		t.Errorf("stored mime = %q (%v), want image/png", mime, err)
	}

	noFiles := New(Deps{Queries: f.q, Conversations: f.h.convos, Supervisor: f.h.supervisor, Logger: slog.Default()})
	if rec := post(noFiles, "a.txt", "text/plain", []byte("x")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("upload with no file store = %d", rec.Code)
	}
	if got := noFiles.signedImageURL(f.ctx, m[1]); got != "" {
		t.Errorf("signed URL with no file store = %q", got)
	}
	if got := f.h.signedImageURL(f.ctx, uuid.NewString()); got != "" {
		t.Errorf("signed URL for a file that doesn't exist = %q", got)
	}

	// A store that refuses the file is a 500 naming it.
	gone := auth.ContextWithUser(context.Background(), auth.User{ID: uuid.New(), Username: "ghost"})
	body, ct := uploadBody(t, "a.txt", "text/plain", []byte("x"))
	r := httptest.NewRequest("POST", "/c/"+f.convID+"/upload", body).WithContext(gone)
	r.Header.Set("Content-Type", ct)
	if rec := do(f.h.handleUpload, r); rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "a.txt") {
		t.Errorf("failed store = %d %q", rec.Code, rec.Body.String())
	}
}

func TestCovUploadKindAndSentMeta(t *testing.T) {
	t.Parallel()
	if got := uploadKind("image/png", "a.png"); got != "" {
		t.Errorf("image kind = %q, want none (it draws as a tile)", got)
	}
	if got := uploadKind("application/pdf", "a.bin"); got != "PDF" {
		t.Errorf("pdf kind = %q", got)
	}
	for _, c := range []struct{ mime, name, want string }{
		{"text/markdown", "notes", "Text"},
		{"application/zip", "bundle.zip", "ZIP"},
		{"application/zip", "bundle", "ZIP"},
		{"application/x-thing", "archive.toolongext", "X-THING"},
		{"weird", "noext", "File"},
	} {
		if got := kindLabel(c.mime, c.name); got != c.want {
			t.Errorf("kindLabel(%q, %q) = %q, want %q", c.mime, c.name, got, c.want)
		}
	}

	now := time.Now()
	noon := func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), 12, 0, 0, 0, time.Local)
	}
	if got := sentWhen(noon(now)); got != "today at 12:00" {
		t.Errorf("today = %q", got)
	}
	if got := sentWhen(noon(now.AddDate(0, 0, -1))); got != "yesterday at 12:00" {
		t.Errorf("yesterday = %q", got)
	}
	old := time.Date(2020, time.November, 3, 9, 5, 0, 0, time.Local)
	if got := sentWhen(old); got != "on Nov 3 at 09:05" {
		t.Errorf("older = %q", got)
	}

	a := &psmithv1.MessageAttachment{MimeType: "image/png", OriginalFilename: ptr("shot.png"), SizeBytes: 3 << 20}
	reply := &psmithv1.Message{Role: psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT, CreatedAt: timestamppb.New(old)}
	if got := fileSentMeta(a, reply); got != "PNG · 3.0 MB · from the reply on Nov 3 at 09:05" {
		t.Errorf("reply image meta = %q", got)
	}
	mine := &psmithv1.Message{Role: psmithv1.MessageRole_MESSAGE_ROLE_USER}
	if got := fileSentMeta(&psmithv1.MessageAttachment{MimeType: "image/png", OriginalFilename: ptr("shot.png")}, mine); got != "PNG" {
		t.Errorf("meta with no size or time = %q", got)
	}
	for n, want := range map[int64]string{0: "", 512: "512 B", 4096: "4 KB", 5 << 20: "5.0 MB"} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

// An attached image with no filename still gets a page; a file whose
// signed URL can't be minted is a 404 rather than a redirect to nowhere.
func TestCovFilePageEdges(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	store2 := func(name, mime string, data []byte) string {
		id, err := f.h.files.Store(f.ctx, f.fx.userID, mime, name, data)
		if err != nil {
			t.Fatalf("store: %v", err)
		}
		return id
	}
	img := store2("", "image/png", []byte("\x89PNG\r\n\x1a\nfake"))
	pdf := store2("trace.pdf", "application/pdf", []byte("%PDF-1.4 fake"))
	if rec := do(f.h.handleSend, f.htmx("POST", "/c/"+f.convID+"/send", url.Values{"message": {"look"}, "attachment": {img, " ", pdf}})); rec.Code != http.StatusOK {
		t.Fatalf("send = %d %s", rec.Code, rec.Body.String())
	}
	view := func(h *Handler, fid string) *httptest.ResponseRecorder {
		r := f.req("GET", "/c/"+f.convID+"/file/"+fid, nil)
		r.SetPathValue("fid", fid)
		return do(h.handleFilePage, r)
	}
	if rec := view(f.h, img); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Image") {
		t.Errorf("unnamed image page = %d", rec.Code)
	}
	noFiles := New(Deps{Queries: f.q, Conversations: f.h.convos, Supervisor: f.h.supervisor, Logger: slog.Default()})
	if rec := view(noFiles, pdf); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "file unavailable") {
		t.Errorf("download with no file store = %d %q", rec.Code, rec.Body.String())
	}
}

func TestCovSendEdges(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	if rec := do(f.h.handleSend, f.htmx("POST", "/c/"+f.convID+"/send", url.Values{"message": {"   "}})); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("empty htmx send = %d %q", rec.Code, rec.Body.String())
	}
	rec := do(f.h.handleSend, f.req("POST", "/c/"+f.convID+"/send", url.Values{"message": {""}}))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/c/"+f.convID {
		t.Errorf("empty plain send = %d %q", rec.Code, loc)
	}
	rec = do(f.h.handleSend, f.req("POST", "/c/"+f.convID+"/send", url.Values{"message": {"hello"}}))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/c/"+f.convID+"?run=") {
		t.Errorf("plain send = %d %q", rec.Code, loc)
	}
	if rows, err := f.q.ListStreamRunsByConversation(context.Background(), f.fx.convID); err != nil || len(rows) != 1 {
		t.Errorf("runs after one send = %d (%v), want 1", len(rows), err)
	}
}

// A refused send answers htmx with the typed message and the reason, so
// nothing typed is lost; a plain form gets the error status.
func TestCovSendRefused(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	f.archive(t)
	rec := do(f.h.handleSend, f.htmx("POST", "/c/"+f.convID+"/send", url.Values{"message": {"don't lose <this>"}}))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "don&#39;t lose &lt;this&gt;") || !strings.Contains(body, `class="reply-error" role="alert"`) || !strings.Contains(body, "archived") {
		t.Errorf("refused htmx send = %d %s", rec.Code, body)
	}
	if strings.Contains(body, "connectrpc") || strings.Contains(body, "failed_precondition:") {
		t.Errorf("the error kept its code prefix: %s", body)
	}
	if rec := do(f.h.handleSend, f.req("POST", "/c/"+f.convID+"/send", url.Values{"message": {"hello"}})); rec.Code != http.StatusInternalServerError {
		t.Errorf("refused plain send = %d", rec.Code)
	}
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM messages WHERE context_id = $1 AND role = 'user'`, f.ctxID).Scan(&n); err != nil || n != 0 {
		t.Errorf("a refused send stored %d user turns (%v)", n, err)
	}
}

// Files posted with the composer are stored and ride along on the turn;
// an empty part is skipped.
func TestCovSendWithComposerFiles(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	body, ct := multipartBody(t, map[string]string{"message": "two files"}, []filePart{
		{"shot.png", "", []byte("\x89PNG\r\n\x1a\nfake")},
		{"empty.txt", "text/plain", nil},
		{"notes.txt", "text/plain", []byte("notes")},
	})
	r := httptest.NewRequest("POST", "/c/"+f.convID+"/send", body).WithContext(f.ctx)
	r.Header.Set("Content-Type", ct)
	r.Header.Set("HX-Request", "true")
	r.SetPathValue("id", f.convID)
	rec := do(f.h.handleSend, r)
	out := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(out, "img-tile") || !strings.Contains(out, "notes.txt") {
		t.Fatalf("send = %d %s", rec.Code, out)
	}
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM files WHERE user_id = $1`, f.fx.userID).Scan(&n); err != nil || n != 2 {
		t.Errorf("stored files = %d (%v), want 2", n, err)
	}
	var mime string
	if err := f.pool.QueryRow(context.Background(), `SELECT mime_type FROM files WHERE original_filename = 'shot.png'`).Scan(&mime); err != nil || mime != "image/png" {
		t.Errorf("sniffed mime = %q (%v)", mime, err)
	}
}

// A send that fails after its image was stored still echoes the image.
func TestCovSendRefusedEchoesTheImage(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	f.archive(t)
	body, ct := multipartBody(t, nil, []filePart{{"shot.png", "image/png", []byte("\x89PNG\r\n\x1a\nfake")}})
	r := httptest.NewRequest("POST", "/c/"+f.convID+"/send", body).WithContext(f.ctx)
	r.Header.Set("Content-Type", ct)
	r.Header.Set("HX-Request", "true")
	r.SetPathValue("id", f.convID)
	out := do(f.h.handleSend, r).Body.String()
	if !strings.Contains(out, "/files/") || !strings.Contains(out, "reply-error") {
		t.Errorf("refused send with an image answered %s", out)
	}
}

func TestCovPersistModel(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	settings := func() *psmithv1.ConversationSettings {
		got, err := f.h.convos.GetConversation(f.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: f.convID}))
		if err != nil {
			t.Fatal(err)
		}
		return got.Msg.GetConversation().GetSettings()
	}
	f.h.persistModel(f.ctx, f.convID, "no-separator")
	f.h.persistModel(f.ctx, uuid.NewString(), "p|m")
	if s := settings(); s.GetDefaultModelId() != f.fx.modelID {
		t.Fatalf("a malformed value changed the default to %q", s.GetDefaultModelId())
	}
	f.h.persistModel(f.ctx, f.convID, modelValue(f.fx.providerID.String(), "other-model"))
	if s := settings(); s.GetDefaultModelId() != "other-model" || s.GetDefaultProviderId() != f.fx.providerID.String() {
		t.Errorf("default = %s/%s", s.GetDefaultProviderId(), s.GetDefaultModelId())
	}
	// A refused update is logged, not fatal: the default stays as it was.
	f.archive(t)
	f.h.persistModel(f.ctx, f.convID, modelValue(f.fx.providerID.String(), "third"))
	if s := settings(); s.GetDefaultModelId() != "other-model" {
		t.Errorf("default on an archived conversation = %q", s.GetDefaultModelId())
	}
}

// The live row's chips follow the tool calls a run makes: running with the
// input's summary, then done with the time it took or failed.
func TestCovStreamDrawsToolChips(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	run := f.run(t, "completed", "assistant_response",
		[2]string{"thinking_delta", `{"text":"Check the docs."}`},
		[2]string{"text_delta", `{"text":"Draft that gets thrown away."}`},
		[2]string{"content_reset", `{}`},
		[2]string{"tool_use_delta", `{"partial_json":"ignored, no tool yet"}`},
		[2]string{"tool_use_end", `{}`},
		[2]string{"tool_use_start", `{"id":"t1","name":"search_docs"}`},
		[2]string{"tool_use_delta", `{"partial_json":"{\"query\":\"LazyVStack"}`},
		[2]string{"tool_use_delta", `{"partial_json":" estimates\"}"}`},
		[2]string{"tool_use_end", `{}`},
		[2]string{"elicit", `{"elicitation_id":"` + uuid.NewString() + `","message":"Which index?","source":"Docs","requested_schema":{"properties":{"index":{"type":"string"}}}}`},
		[2]string{"elicit", `"not an object"`},
		[2]string{"tool_result", `{"tool_use_id":"t1","elapsed_ms":1200}`},
		[2]string{"tool_use_start", `{"id":"t2","name":"read_file"}`},
		[2]string{"tool_result", `{"tool_use_id":"t2","elapsed_ms":300,"error":"no such file"}`},
		[2]string{"text_delta", `{"text":"Final answer."}`},
		[2]string{"error", `{"message":"overloaded <now>"}`},
	)
	rec := do(f.h.handleStream, f.req("GET", "/c/"+f.convID+"/stream?run="+run.String(), nil))
	evs := sseEvents(rec.Body.String())
	if len(evs) == 0 || evs[len(evs)-1][0] != "done" {
		t.Fatalf("stream didn't end with done: %v", evs)
	}

	var chips []string
	for _, e := range evs {
		if e[0] == "chips" {
			chips = append(chips, e[1])
		}
	}
	find := func(want ...string) bool {
		for _, c := range chips {
			ok := true
			for _, w := range want {
				ok = ok && strings.Contains(c, w)
			}
			if ok {
				return true
			}
		}
		return false
	}
	if !find("search_docs", "running") {
		t.Error("no running chip for the tool call")
	}
	if !find("search_docs", "LazyVStack estimates · running") {
		t.Error("the running chip never showed the input's summary")
	}
	if !find("search_docs", "LazyVStack estimates · 1.2s") {
		t.Error("the finished tool's chip doesn't show how long it took")
	}
	if !find("read_file", "failed · 0.3s") {
		t.Error("the failed tool's chip doesn't say it failed")
	}

	var elicits []string
	for _, e := range evs {
		if e[0] == "elicit" {
			elicits = append(elicits, e[1])
		}
	}
	if len(elicits) != 1 || !strings.Contains(elicits[0], "Docs needs input") || !strings.Contains(elicits[0], "Which index?") || !strings.Contains(elicits[0], "search_docs") {
		t.Errorf("elicit events = %v, want one card naming the tool still running", elicits)
	}

	last := lastEvent(evs, "message")
	if strings.Contains(last, "thrown away") {
		t.Error("text from before the reset is still in the reply")
	}
	if !strings.Contains(last, "Final answer.") || !strings.Contains(last, `role="alert">overloaded &lt;now&gt;</p>`) {
		t.Errorf("final message frame = %s", last)
	}

	// Resuming past the reset replays only what came after.
	rec = do(f.h.handleStream, f.req("GET", "/c/"+f.convID+"/stream?run="+run.String()+"&from=15", nil))
	evs = sseEvents(rec.Body.String())
	if got := lastEvent(evs, "chips"); got != "" {
		t.Errorf("resume from 15 replayed chips: %s", got)
	}
	if got := lastEvent(evs, "message"); !strings.Contains(got, "Final answer.") {
		t.Errorf("resume from 15 lost the tail: %v", evs)
	}
}

func TestCovStreamNeedsAFlusher(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	run := f.run(t, "completed", "assistant_response")
	w := &plainWriter{h: http.Header{}}
	f.h.handleStream(w, f.req("GET", "/c/"+f.convID+"/stream?run="+run.String(), nil))
	if w.code != http.StatusInternalServerError {
		t.Errorf("stream to a writer that can't flush = %d", w.code)
	}
	w = &plainWriter{h: http.Header{}}
	run = f.run(t, "completed", "compression")
	f.h.handleCompactStream(w, f.req("GET", "/c/"+f.convID+"/compact/stream?run="+run.String(), nil))
	if w.code != http.StatusInternalServerError {
		t.Errorf("compaction stream to a writer that can't flush = %d", w.code)
	}
}

func TestCovFriendlyError(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"invalid_argument: the title is too long": "the title is too long",
		"it broke: badly":                         "it broke: badly",
		"   ":                                     "Something went wrong. Please try again.",
		"internal: ":                              "Something went wrong. Please try again.",
	} {
		if got := friendlyError(errString(in)); got != want {
			t.Errorf("friendlyError(%q) = %q, want %q", in, got, want)
		}
	}
	if got := imageAttach([]string{"/a", "/b"}); len(got) != 2 || got[1].URL != "/b" {
		t.Errorf("imageAttach = %+v", got)
	}
}
