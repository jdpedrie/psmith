package conversations

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/devicetools"
	"github.com/jdpedrie/psmith/server/elicit"
	"github.com/jdpedrie/psmith/server/modelmeta/modelmetatest"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

// covHTTPFixture mounts both respond handlers on a mux with method-less
// patterns, so the handlers' own method and path checks are what answer.
type covHTTPFixture struct {
	svc    *Service
	q      *store.Queries
	user   store.User
	conv   store.Conversation
	bearer string
	mux    *http.ServeMux
}

func covSession(t *testing.T, q *store.Queries, userID uuid.UUID) string {
	t.Helper()
	raw := "cov-session-" + uuid.NewString()
	if err := q.CreateSession(context.Background(), store.CreateSessionParams{
		TokenHash: hashTokenForHandlerTest(raw), UserID: userID, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return raw
}

func newCovHTTPFixture(t *testing.T) covHTTPFixture {
	t.Helper()
	svc, q, _ := newFullSvc(t)
	user, conv, _ := seedUserAndConversation(t, q)
	mux := http.NewServeMux()
	mux.Handle("/conversations/{id}/elicitations/{eid}/respond", svc.ElicitHandler())
	mux.Handle("/conversations/{id}/device-tools/{call_id}/respond", svc.DeviceToolsHandler())
	return covHTTPFixture{svc: svc, q: q, user: user, conv: conv, bearer: covSession(t, q, user.ID), mux: mux}
}

func (f covHTTPFixture) do(method, path, bearer, body string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	out, _ := io.ReadAll(rec.Body)
	return rec.Code, strings.TrimSpace(string(out))
}

// --- ElicitHandler ---

func TestElicitHandler_DeliversTheAnswerToTheWaitingTool(t *testing.T) {
	t.Parallel()
	f := newCovHTTPFixture(t)

	emitted := make(chan uuid.UUID, 1)
	client := newElicitClient(f.svc.ElicitBroker(), f.conv.ID, func(id uuid.UUID, _ elicit.Request, _ elicit.Origin) {
		emitted <- id
	})
	type result struct {
		resp elicit.Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		r, err := client.Elicit(context.Background(), elicit.Request{
			Message: "Token?", RequestedSchema: json.RawMessage(`{"type":"object"}`),
		})
		done <- result{r, err}
	}()
	var eid uuid.UUID
	select {
	case eid = <-emitted:
	case <-time.After(5 * time.Second):
		t.Fatal("elicitation was never announced")
	}

	// While pending, the broker can describe it for a reconnecting client.
	snap, ok := f.svc.ElicitBroker().snapshot(eid)
	if !ok || snap.ID != eid || snap.ConversationID != f.conv.ID || snap.Message != "Token?" ||
		string(snap.RequestedSchema) != `{"type":"object"}` || snap.CreatedAt.IsZero() {
		t.Errorf("snapshot = %+v ok=%v", snap, ok)
	}

	path := "/conversations/" + f.conv.ID.String() + "/elicitations/" + eid.String() + "/respond"
	code, body := f.do(http.MethodPost, path, f.bearer, `{"action":"accept","content":{"token":"abc"}}`)
	if code != http.StatusNoContent {
		t.Fatalf("status = %d body=%q", code, body)
	}
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Elicit: %v", r.err)
		}
		if r.resp.Action != elicit.ActionAccept || string(r.resp.Content) != `{"token":"abc"}` {
			t.Errorf("tool received %+v", r.resp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tool never received the answer")
	}

	// Write-once: the slot is drained, so a replay finds nothing.
	code, _ = f.do(http.MethodPost, path, f.bearer, `{"action":"accept"}`)
	if code != http.StatusNotFound {
		t.Errorf("second respond status = %d, want 404", code)
	}
	if _, ok := f.svc.ElicitBroker().snapshot(eid); ok {
		t.Error("an answered elicitation must not still be pending")
	}
}

func TestElicitHandler_Rejections(t *testing.T) {
	t.Parallel()
	f := newCovHTTPFixture(t)
	other, otherConv, _ := seedUserAndConversation(t, f.q)
	otherBearer := covSession(t, f.q, other.ID)

	// A live elicitation on the caller's own conversation, so the
	// cross-conversation case has something real to miss.
	pendingID, _, err := f.svc.ElicitBroker().register(f.conv.ID, elicit.Request{Message: "?"})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	// And one registered against a conversation the path does not name.
	strayID, _, err := f.svc.ElicitBroker().register(uuid.New(), elicit.Request{Message: "?"})
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	base := "/conversations/" + f.conv.ID.String() + "/elicitations/"
	ok := `{"action":"decline"}`
	cases := []struct {
		name   string
		method string
		path   string
		bearer string
		body   string
		want   int
	}{
		{"wrong method", http.MethodGet, base + pendingID.String() + "/respond", f.bearer, "", http.StatusMethodNotAllowed},
		{"no credentials", http.MethodPost, base + pendingID.String() + "/respond", "", ok, http.StatusUnauthorized},
		{"unknown token", http.MethodPost, base + pendingID.String() + "/respond", "not-a-session", ok, http.StatusUnauthorized},
		{"bad conversation id", http.MethodPost, "/conversations/xyz/elicitations/" + pendingID.String() + "/respond", f.bearer, ok, http.StatusBadRequest},
		{"bad elicitation id", http.MethodPost, base + "xyz/respond", f.bearer, ok, http.StatusBadRequest},
		{"unknown conversation", http.MethodPost, "/conversations/" + uuid.NewString() + "/elicitations/" + pendingID.String() + "/respond", f.bearer, ok, http.StatusNotFound},
		{"someone else's conversation", http.MethodPost, base + pendingID.String() + "/respond", otherBearer, ok, http.StatusNotFound},
		{"body is not JSON", http.MethodPost, base + pendingID.String() + "/respond", f.bearer, `{`, http.StatusBadRequest},
		{"action missing", http.MethodPost, base + pendingID.String() + "/respond", f.bearer, `{"content":{}}`, http.StatusBadRequest},
		{"unknown elicitation", http.MethodPost, base + uuid.NewString() + "/respond", f.bearer, ok, http.StatusNotFound},
		{"elicitation from another conversation", http.MethodPost, base + strayID.String() + "/respond", f.bearer, ok, http.StatusNotFound},
		{"own token, own conversation, other's elicitation", http.MethodPost, "/conversations/" + otherConv.ID.String() + "/elicitations/" + pendingID.String() + "/respond", otherBearer, ok, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := f.do(tc.method, tc.path, tc.bearer, tc.body)
			if code != tc.want {
				t.Errorf("status = %d, want %d (body %q)", code, tc.want, body)
			}
		})
	}
	// None of the refusals may have consumed the pending slot.
	if _, still := f.svc.ElicitBroker().snapshot(pendingID); !still {
		t.Error("a refused respond drained the pending elicitation")
	}
}

func TestElicitClient_ContextCancelledWhileWaiting(t *testing.T) {
	t.Parallel()
	broker := newElicitBroker()
	ctx, cancel := context.WithCancel(context.Background())
	var eid uuid.UUID
	client := newElicitClient(broker, uuid.New(), func(id uuid.UUID, _ elicit.Request, _ elicit.Origin) {
		eid = id
		cancel()
	})
	_, err := client.Elicit(ctx, elicit.Request{Message: "?"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if _, ok := broker.snapshot(eid); ok {
		t.Error("an abandoned elicitation must be dropped from the broker")
	}
}

// --- DeviceToolsHandler ---

func TestDeviceToolsHandler_Rejections(t *testing.T) {
	t.Parallel()
	f := newCovHTTPFixture(t)
	base := "/conversations/" + f.conv.ID.String() + "/device-tools/"
	call := uuid.NewString()
	ok := `{"output":{"x":1}}`
	cases := []struct {
		name   string
		method string
		path   string
		bearer string
		body   string
		want   int
	}{
		{"wrong method", http.MethodPut, base + call + "/respond", f.bearer, ok, http.StatusMethodNotAllowed},
		{"no credentials", http.MethodPost, base + call + "/respond", "", ok, http.StatusUnauthorized},
		{"bad conversation id", http.MethodPost, "/conversations/xyz/device-tools/" + call + "/respond", f.bearer, ok, http.StatusBadRequest},
		{"bad call id", http.MethodPost, base + "xyz/respond", f.bearer, ok, http.StatusBadRequest},
		{"unknown conversation", http.MethodPost, "/conversations/" + uuid.NewString() + "/device-tools/" + call + "/respond", f.bearer, ok, http.StatusNotFound},
		{"body is not JSON", http.MethodPost, base + call + "/respond", f.bearer, `nope`, http.StatusBadRequest},
		{"neither output nor error", http.MethodPost, base + call + "/respond", f.bearer, `{}`, http.StatusBadRequest},
		{"unknown call", http.MethodPost, base + call + "/respond", f.bearer, ok, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := f.do(tc.method, tc.path, tc.bearer, tc.body)
			if code != tc.want {
				t.Errorf("status = %d, want %d (body %q)", code, tc.want, body)
			}
		})
	}
}

func TestDeviceToolsHandler_CallFromAnotherConversationLooksMissing(t *testing.T) {
	t.Parallel()
	f := newCovHTTPFixture(t)

	// A call pending on some other conversation; the caller answers it
	// through their own conversation's URL.
	emitted := make(chan uuid.UUID, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := f.svc.DeviceToolBroker().Invoke(ctx, uuid.New(), "calendar_list_events",
			json.RawMessage(`{}`), time.Minute, func(req devicetools.Request) { emitted <- req.CallID })
		finished <- err
	}()
	var callID uuid.UUID
	select {
	case callID = <-emitted:
	case <-time.After(5 * time.Second):
		t.Fatal("call was never emitted")
	}
	code, _ := f.do(http.MethodPost,
		"/conversations/"+f.conv.ID.String()+"/device-tools/"+callID.String()+"/respond",
		f.bearer, `{"error":"denied"}`)
	if code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", code)
	}
	select {
	case err := <-finished:
		t.Fatalf("the misrouted respond must not complete the call, got err=%v", err)
	default:
	}
	cancel()
	<-finished
}

func TestServiceAccessorsExposeTheLiveBrokers(t *testing.T) {
	t.Parallel()
	svc := NewService(nil, nil, nil, nil, nil, nil, nil)
	if svc.ElicitBroker() == nil || svc.DeviceToolBroker() == nil || svc.DeviceToolRegistry() == nil {
		t.Fatal("NewService must always build the brokers and registry")
	}
	if svc.cipher == nil || svc.logger == nil {
		t.Error("nil cipher/logger should default rather than stay nil")
	}
	s := covSearcher{}
	svc.SetSearcher(s)
	if svc.searcher != host.Searcher(s) {
		t.Error("SetSearcher did not install the searcher")
	}
	if got := svc.WithProviderAuth(nil); got != svc {
		t.Error("WithProviderAuth should return the same service for chaining")
	}
}

// --- provider resolver ---

func TestProviderResolver_Scoping(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	f := seedSendable(t, q, registerFakeDriver(t, "cov-res", nil, nil))
	other := mustCreateUser(t, q, "cov-res-other")
	ctx := context.Background()

	r := svc.newProviderResolver(f.user.ID)
	if _, err := r.ResolveModel(ctx, "not-a-uuid", "m"); err == nil || !strings.Contains(err.Error(), "invalid provider_id") {
		t.Errorf("bad id err = %v", err)
	}
	if _, err := r.ResolveModel(ctx, uuid.NewString(), "m"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("unknown provider err = %v", err)
	}
	// Another user's resolver sees this provider as absent, with the same
	// message as a provider that does not exist.
	_, foreignErr := svc.newProviderResolver(other.ID).ResolveModel(ctx, f.provider.ID.String(), f.modelID)
	if foreignErr == nil || !strings.Contains(foreignErr.Error(), "not found") {
		t.Errorf("foreign provider err = %v", foreignErr)
	}

	// A model with no row and a config with no credentials: resolves, with
	// zero pricing and empty credentials rather than an error.
	got, err := r.ResolveModel(ctx, f.provider.ID.String(), "unlisted-model")
	if err != nil {
		t.Fatalf("ResolveModel: %v", err)
	}
	want := host.ResolvedModel{ProviderType: f.provider.Type, ProviderID: f.provider.ID.String(), ModelID: "unlisted-model"}
	if got != want {
		t.Errorf("resolved = %+v, want %+v", got, want)
	}

	// Cache pricing is surfaced when the model row carries it.
	read, write := 0.3, 3.75
	if _, err := q.UpsertUserModel(ctx, store.UpsertUserModelParams{
		UserModelProviderID: f.provider.ID, ModelID: "priced", DisplayName: "Priced",
		CacheReadPerMillion: &read, CacheWritePerMillion: &write,
		MetadataSource: "manual", MetadataSnapshotAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
	got, err = r.ResolveModel(ctx, f.provider.ID.String(), "priced")
	if err != nil {
		t.Fatalf("ResolveModel: %v", err)
	}
	if got.Pricing != (host.ResolvedPricing{CacheReadPerMillion: 0.3, CacheWritePerMillion: 3.75}) {
		t.Errorf("pricing = %+v", got.Pricing)
	}
}

func TestExtractCredentials(t *testing.T) {
	t.Parallel()
	if k, u := extractCredentials(nil); k != "" || u != "" {
		t.Errorf("empty config = %q %q", k, u)
	}
	if k, u := extractCredentials([]byte(`{"api_key":"sk","base_url":"https://x","other":1}`)); k != "sk" || u != "https://x" {
		t.Errorf("got %q %q", k, u)
	}
	if k, u := extractCredentials([]byte(`not json`)); k != "" || u != "" {
		t.Errorf("malformed config should yield nothing, got %q %q", k, u)
	}
}

// --- plugin completer ---

func TestPluginCompleter(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	driver := registerFakeDriver(t, "cov-comp", []providers.Chunk{
		textChunk("Alice"), covChunk(providers.ChunkThinking, map[string]string{"text": "ignored"}), textChunk(" speaks"), doneChunk(),
	}, nil)
	f := seedSendable(t, q, driver)
	other := mustCreateUser(t, q, "cov-comp-other")
	ctx := context.Background()

	c := svc.newPluginCompleter(f.user.ID)
	got, err := c.Complete(ctx, f.provider.ID.String(), "router-model", "You route turns.", "Who speaks?", 16)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got != "Alice speaks" {
		t.Errorf("completion = %q", got)
	}
	req := fetchDriver(t, driver).lastRequest
	if req.ModelID != "router-model" || len(req.Messages) != 2 ||
		req.Messages[0].Role != "system" || req.Messages[0].Content != "You route turns." ||
		req.Messages[1].Role != "user" || req.Messages[1].Content != "Who speaks?" {
		t.Errorf("request = %+v", req)
	}
	if req.Settings.MaxOutputTokens == nil || *req.Settings.MaxOutputTokens != 16 {
		t.Errorf("max tokens = %v", req.Settings.MaxOutputTokens)
	}

	// Zero means "no cap", not "cap at zero".
	if _, err := c.Complete(ctx, f.provider.ID.String(), "router-model", "s", "u", 0); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if req := fetchDriver(t, driver).lastRequest; req.Settings.MaxOutputTokens != nil {
		t.Errorf("max tokens should be unset, got %d", *req.Settings.MaxOutputTokens)
	}

	for name, call := range map[string]func() (string, error){
		"empty provider":   func() (string, error) { return c.Complete(ctx, "", "m", "s", "u", 0) },
		"empty model":      func() (string, error) { return c.Complete(ctx, f.provider.ID.String(), "", "s", "u", 0) },
		"malformed id":     func() (string, error) { return c.Complete(ctx, "xyz", "m", "s", "u", 0) },
		"unknown provider": func() (string, error) { return c.Complete(ctx, uuid.NewString(), "m", "s", "u", 0) },
		"someone else's provider": func() (string, error) {
			return svc.newPluginCompleter(other.ID).Complete(ctx, f.provider.ID.String(), "m", "s", "u", 0)
		},
	} {
		if out, err := call(); !errors.Is(err, host.ErrNoCompleter) || out != "" {
			t.Errorf("%s: out=%q err=%v, want ErrNoCompleter", name, out, err)
		}
	}
}

func TestPluginCompleter_UpstreamFailures(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	ctx := context.Background()

	sendFail := seedSendable(t, q, registerFakeDriver(t, "cov-comp-send", nil, errors.New("rate limited")))
	_, err := svc.newPluginCompleter(sendFail.user.ID).Complete(ctx, sendFail.provider.ID.String(), "m", "s", "u", 0)
	if err == nil || !strings.Contains(err.Error(), "driver send: rate limited") || errors.Is(err, host.ErrNoCompleter) {
		t.Errorf("send failure err = %v", err)
	}

	// A second provider on the same user whose stream ends in an error chunk:
	// partial text is discarded rather than returned as an answer.
	errType := registerFakeDriver(t, "cov-comp-chunk", []providers.Chunk{
		textChunk("half an ans"), {Type: providers.ChunkError, Payload: []byte(`{"message":"x"}`)},
	}, nil)
	prid, _ := uuid.NewV7()
	prov, perr := q.CreateUserModelProvider(ctx, store.CreateUserModelProviderParams{
		ID: prid, UserID: sendFail.user.ID, Type: errType, Label: "err", ConfigEncrypted: []byte("{}"),
	})
	if perr != nil {
		t.Fatalf("CreateUserModelProvider: %v", perr)
	}
	out, err := svc.newPluginCompleter(sendFail.user.ID).Complete(ctx, prov.ID.String(), "m", "s", "u", 0)
	if err == nil || out != "" {
		t.Errorf("error chunk: out=%q err=%v", out, err)
	}
}

// --- tool-result attachments ---

func hexSha(b []byte) string { return hex.EncodeToString(sha256Sum(b)) }

type covFailingStorage struct {
	failSha map[string]bool
	puts    int
}

func (s *covFailingStorage) Put(_ context.Context, _ uuid.UUID, sha, _ string, r io.Reader) error {
	s.puts++
	_, _ = io.Copy(io.Discard, r)
	if s.failSha[sha] {
		return errors.New("disk full")
	}
	return nil
}
func (s *covFailingStorage) Get(context.Context, uuid.UUID, string) (io.ReadCloser, error) {
	return nil, errors.New("not implemented")
}
func (s *covFailingStorage) Delete(context.Context, uuid.UUID, string) error { return nil }

func TestPersistToolResultAttachments_PartialFailureStillLandsTheRest(t *testing.T) {
	t.Parallel()
	_, q, _, pool := newFullSvcWithPool(t)
	f := seedSendable(t, q, registerFakeDriver(t, "cov-att", nil, nil))
	_, asst := covSeedExchange(t, q, f, "u", "a")
	ctx := context.Background()

	bad := []byte("cannot store me")
	st := &covFailingStorage{failSha: map[string]bool{hexSha(bad): true}}
	svc := NewService(q, pool, modelmetatest.Offline(), nil, crypto.Nop{}, st, slog.Default())

	if err := svc.persistToolResultAttachments(ctx, f.user.ID, asst.ID, nil); err != nil {
		t.Errorf("no attachments should be a no-op, got %v", err)
	}

	same := []byte("identical screenshot")
	err := svc.persistToolResultAttachments(ctx, f.user.ID, asst.ID, []pluginapi.ToolAttachment{
		{Kind: "image", MimeType: "image/png", Data: bad},
		{Kind: "image", MimeType: "image/png", Data: same, Filename: "a.png"},
		{Kind: "", MimeType: "image/png", Data: []byte("no kind")},
		{Kind: "image", MimeType: "", Data: []byte("no mime")},
		// The same bytes twice: one files row, two bindings.
		{Kind: "document", MimeType: "image/png", Data: same},
	})
	if err == nil || !strings.Contains(err.Error(), "storage put: disk full") {
		t.Errorf("first failure should be reported, got %v", err)
	}
	if st.puts != 3 {
		t.Errorf("storage puts = %d, want 3 (incomplete attachments never reach storage)", st.puts)
	}
	rows, lerr := q.ListAttachmentsForMessage(ctx, asst.ID)
	if lerr != nil {
		t.Fatalf("ListAttachmentsForMessage: %v", lerr)
	}
	if len(rows) != 2 {
		t.Fatalf("bound attachments = %d, want 2", len(rows))
	}
	// Ordinals follow the position in the tool's list, gaps included.
	if rows[0].Ordinal != 1 || rows[1].Ordinal != 4 {
		t.Errorf("ordinals = %d,%d want 1,4", rows[0].Ordinal, rows[1].Ordinal)
	}
	if rows[0].FileID != rows[1].FileID {
		t.Errorf("identical bytes should share one files row: %v vs %v", rows[0].FileID, rows[1].FileID)
	}
	if rows[0].Kind != "image" || rows[1].Kind != "document" || rows[0].RoleHint != "tool_result" {
		t.Errorf("rows = %+v", rows)
	}
	if rows[0].Sha256 != hexSha(same) || rows[0].SizeBytes != int64(len(same)) {
		t.Errorf("file row = %+v", rows[0])
	}

	// A message id that does not exist: the blob and files row are written
	// and the binding fails, which is reported.
	err = svc.persistToolResultAttachments(ctx, f.user.ID, uuid.New(), []pluginapi.ToolAttachment{
		{Kind: "image", MimeType: "image/png", Data: []byte("orphan")},
	})
	if err == nil || !strings.Contains(err.Error(), "attach file") {
		t.Errorf("binding to a missing message should fail, got %v", err)
	}
	// An owner that does not exist fails one step earlier.
	err = svc.persistToolResultAttachments(ctx, uuid.New(), asst.ID, []pluginapi.ToolAttachment{
		{Kind: "image", MimeType: "image/png", Data: []byte("no owner")},
	})
	if err == nil || !strings.Contains(err.Error(), "create file") {
		t.Errorf("unknown owner should fail at the files row, got %v", err)
	}
}

// --- plugin state store ---

func TestPluginStateStore_GuardsAndConversationScope(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	f := seedSendable(t, q, registerFakeDriver(t, "cov-state", nil, nil))
	user, asst := covSeedExchange(t, q, f, "u", "a")
	ctx := context.Background()

	st := svc.newPluginStateStore("cov_plugin", f.user.ID, f.conv.ID, asst.ID)
	if st.Leaf() != asst.ID {
		t.Errorf("Leaf = %v", st.Leaf())
	}
	if err := st.Save(ctx, uuid.Nil, json.RawMessage(`{}`), 1); err == nil {
		t.Error("saving without a message id must fail")
	}
	if err := st.Save(ctx, asst.ID, nil, 1); err == nil {
		t.Error("saving empty state must fail")
	}
	if err := st.Save(ctx, uuid.New(), json.RawMessage(`{}`), 1); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("unknown message err = %v", err)
	}

	// A store scoped to a different conversation can neither write onto this
	// conversation's message nor read what is stored on its branch.
	foreign := svc.newPluginStateStore("cov_plugin", f.user.ID, uuid.New(), asst.ID)
	if err := foreign.Save(ctx, asst.ID, json.RawMessage(`{"hp":1}`), 1); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("cross-conversation save err = %v", err)
	}
	if err := st.Save(ctx, user.ID, json.RawMessage(`{"hp":9}`), 3); err != nil {
		t.Fatalf("Save: %v", err)
	}
	state, version, at, err := st.LoadNearest(ctx)
	if err != nil || string(state) != `{"hp": 9}` && string(state) != `{"hp":9}` || version != 3 || at != user.ID {
		t.Errorf("LoadNearest = %s v%d at %v err=%v", state, version, at, err)
	}
	if _, _, _, err := foreign.LoadNearest(ctx); !errors.Is(err, host.ErrNoPluginState) {
		t.Errorf("cross-conversation load err = %v, want ErrNoPluginState", err)
	}
	if _, _, _, err := svc.newPluginStateStore("cov_plugin", f.user.ID, f.conv.ID, uuid.Nil).LoadNearest(ctx); !errors.Is(err, host.ErrNoPluginState) {
		t.Errorf("leafless load err = %v", err)
	}
	if _, _, _, err := svc.newPluginStateStore("other_plugin", f.user.ID, f.conv.ID, asst.ID).LoadNearest(ctx); !errors.Is(err, host.ErrNoPluginState) {
		t.Errorf("another plugin's load err = %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, _, err := st.LoadNearest(cancelled); err == nil || errors.Is(err, host.ErrNoPluginState) {
		t.Errorf("a failed query must not read as 'no state', got %v", err)
	}
	if err := st.Save(cancelled, asst.ID, json.RawMessage(`{}`), 1); err == nil || strings.Contains(err.Error(), "not found") {
		t.Errorf("a failed query must not read as 'not found', got %v", err)
	}
}
