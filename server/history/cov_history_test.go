package history

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

// covQueries is stubQueries with per-call failures.
type covQueries struct {
	stubQueries
	leafErr, chainErr, attachErr error
	attachIDs                    []uuid.UUID
}

func (c *covQueries) ListContextLeafIDs(ctx context.Context, id uuid.UUID) ([]uuid.UUID, error) {
	if c.leafErr != nil {
		return nil, c.leafErr
	}
	return c.stubQueries.ListContextLeafIDs(ctx, id)
}

func (c *covQueries) ListMessageChainForHistory(ctx context.Context, id uuid.UUID) ([]store.ListMessageChainForHistoryRow, error) {
	if c.chainErr != nil {
		return nil, c.chainErr
	}
	return c.stubQueries.ListMessageChainForHistory(ctx, id)
}

func (c *covQueries) ListAttachmentsForMessages(ctx context.Context, ids []uuid.UUID) ([]store.ListAttachmentsForMessagesRow, error) {
	c.attachIDs = ids
	if c.attachErr != nil {
		return nil, c.attachErr
	}
	return c.stubQueries.ListAttachmentsForMessages(ctx, ids)
}

// chainFixture builds an in-memory linear conversation.
type chainFixture struct {
	q    *covQueries
	conv store.Conversation
	last *uuid.UUID
}

func newChain() *chainFixture {
	conv := store.Conversation{ID: uuid.New(), UserID: uuid.New()}
	return &chainFixture{
		q:    &covQueries{stubQueries: stubQueries{activeCtx: store.Context{ID: uuid.New(), ConversationID: conv.ID}}},
		conv: conv,
	}
}

func (c *chainFixture) add(role, content string, mutate ...func(*store.Message)) store.Message {
	m := store.Message{ID: uuid.New(), ContextID: c.q.activeCtx.ID, ParentID: c.last, Role: role, Content: content}
	for _, fn := range mutate {
		fn(&m)
	}
	c.q.messages = append(c.q.messages, m)
	id := m.ID
	c.last = &id
	return m
}

func (c *chainFixture) params() Params {
	return Params{Conversation: c.conv, LeafMessageID: c.last, DestProviderType: "anthropic", UserID: c.conv.UserID}
}

// memStorage serves attachment bytes by sha and records who asked.
type memStorage struct {
	blobs map[string]io.ReadCloser
	asked []string
	users []uuid.UUID
}

func (m *memStorage) Get(_ context.Context, userID uuid.UUID, sha string) (io.ReadCloser, error) {
	m.asked = append(m.asked, sha)
	m.users = append(m.users, userID)
	rc, ok := m.blobs[sha]
	if !ok {
		return nil, errors.New("unexpected sha " + sha)
	}
	return rc, nil
}

type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error { c.closed = true; return nil }

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("disk read error") }

func TestBuild_QueryFailures(t *testing.T) {
	t.Parallel()
	boom := errors.New("connection reset")

	c := newChain()
	c.add(roleUser, "hi")
	c.q.chainErr = boom
	if _, err := Build(t.Context(), c.q, c.params()); !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "history: list message chain: ") {
		t.Errorf("chain failure: err=%v", err)
	}

	c = newChain()
	c.add(roleUser, "hi")
	c.q.leafErr = boom
	p := c.params()
	p.LeafMessageID = nil
	if _, err := Build(t.Context(), c.q, p); !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "history: list context leaves: ") {
		t.Errorf("leaf lookup failure: err=%v", err)
	}

	c = newChain()
	c.add(roleUser, "hi")
	c.q.attachErr = boom
	p = c.params()
	p.Attachments = &memStorage{}
	if _, err := Build(t.Context(), c.q, p); !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "history: list attachments: ") {
		t.Errorf("attachment listing failure: err=%v", err)
	}
}

func TestBuild_UnknownLeafIsNotInActiveContext(t *testing.T) {
	t.Parallel()
	c := newChain()
	c.add(roleUser, "hi")
	p := c.params()
	ghost := uuid.New()
	p.LeafMessageID = &ghost
	if _, err := Build(t.Context(), c.q, p); !errors.Is(err, ErrLeafNotInActiveContext) {
		t.Errorf("err=%v want ErrLeafNotInActiveContext", err)
	}
}

func TestBuild_InlinesAttachmentBytes(t *testing.T) {
	t.Parallel()
	c := newChain()
	u1 := c.add(roleUser, "two files")
	a1 := c.add(roleAssistant, "seen")
	u2 := c.add(roleUser, "and one more")

	name := "report.pdf"
	img := &closeTracker{Reader: strings.NewReader("PNGBYTES")}
	pdf := &closeTracker{Reader: strings.NewReader("PDFBYTES")}
	late := &closeTracker{Reader: strings.NewReader("LATE")}
	c.q.attachments = []store.ListAttachmentsForMessagesRow{
		{MessageID: u1.ID, Ordinal: 0, FileID: uuid.New(), Kind: "image", Sha256: "sha-img", MimeType: "image/png"},
		{MessageID: u1.ID, Ordinal: 1, FileID: uuid.New(), Kind: "document", Sha256: "sha-pdf", MimeType: "application/pdf", OriginalFilename: &name},
		{MessageID: u2.ID, Ordinal: 0, FileID: uuid.New(), Kind: "image", Sha256: "sha-late", MimeType: "image/jpeg"},
	}
	st := &memStorage{blobs: map[string]io.ReadCloser{"sha-img": img, "sha-pdf": pdf, "sha-late": late}}
	p := c.params()
	p.Attachments = st

	out, err := Build(t.Context(), c.q, p)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(out) != 3 {
		t.Fatalf("len=%d want 3", len(out))
	}
	want := []providers.Attachment{
		{Kind: "image", MimeType: "image/png", Data: []byte("PNGBYTES"), SHA256: "sha-img"},
		{Kind: "document", MimeType: "application/pdf", Data: []byte("PDFBYTES"), SHA256: "sha-pdf", Filename: "report.pdf"},
	}
	if !reflect.DeepEqual(out[0].Attachments, want) {
		t.Errorf("first message attachments=%+v\nwant %+v", out[0].Attachments, want)
	}
	if len(out[1].Attachments) != 0 {
		t.Errorf("assistant turn gained attachments: %+v", out[1].Attachments)
	}
	if len(out[2].Attachments) != 1 || string(out[2].Attachments[0].Data) != "LATE" {
		t.Errorf("third message attachments=%+v", out[2].Attachments)
	}
	if out[0].Content != "two files" {
		t.Errorf("content=%q; attachments ride beside the text, not in it", out[0].Content)
	}

	if !reflect.DeepEqual(c.q.attachIDs, []uuid.UUID{u1.ID, a1.ID, u2.ID}) {
		t.Errorf("attachments looked up for %v, want the whole chain in order", c.q.attachIDs)
	}
	for _, u := range st.users {
		if u != c.conv.UserID {
			t.Errorf("storage read scoped to %s, want the owning user", u)
		}
	}
	for name, rc := range map[string]*closeTracker{"img": img, "pdf": pdf, "late": late} {
		if !rc.closed {
			t.Errorf("%s reader left open", name)
		}
	}
}

func TestBuild_AttachmentDrainFailureFailsTheBuild(t *testing.T) {
	t.Parallel()
	c := newChain()
	u := c.add(roleUser, "look")
	fileID := uuid.New()
	c.q.attachments = []store.ListAttachmentsForMessagesRow{{MessageID: u.ID, FileID: fileID, Kind: "image", Sha256: "s", MimeType: "image/png"}}
	body := &closeTracker{Reader: failingReader{}}
	p := c.params()
	p.Attachments = &memStorage{blobs: map[string]io.ReadCloser{"s": body}}
	_, err := Build(t.Context(), c.q, p)
	if err == nil || err.Error() != "history: drain attachment "+fileID.String()+": disk read error" {
		t.Errorf("err=%v", err)
	}
	if !body.closed {
		t.Error("reader left open after the failed drain")
	}
}

func TestBuild_NilLoggerMissingAttachmentIsSilentlySkipped(t *testing.T) {
	t.Parallel()
	c := newChain()
	u := c.add(roleUser, "look")
	c.q.attachments = []store.ListAttachmentsForMessagesRow{{MessageID: u.ID, FileID: uuid.New(), Kind: "image", Sha256: "gone"}}
	p := c.params()
	p.Attachments = stubMissingStorage{}
	out, err := Build(t.Context(), c.q, p)
	if err != nil || len(out) != 1 || len(out[0].Attachments) != 0 {
		t.Errorf("out=%+v err=%v", out, err)
	}
}

func TestBuild_MissingAttachmentIsLoggedWithItsIdentifiers(t *testing.T) {
	t.Parallel()
	c := newChain()
	u := c.add(roleUser, "look")
	fileID := uuid.New()
	c.q.attachments = []store.ListAttachmentsForMessagesRow{{MessageID: u.ID, FileID: fileID, Kind: "image", Sha256: "sha-gone"}}
	var logs bytes.Buffer
	p := c.params()
	p.Attachments = stubMissingStorage{}
	p.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	if _, err := Build(t.Context(), c.q, p); err != nil {
		t.Fatalf("Build: %v", err)
	}
	out := logs.String()
	for _, want := range []string{"attachment missing from storage", fileID.String(), "sha-gone", u.ID.String()} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q: %s", want, out)
		}
	}
}

// Audit-only rows and failed assistant turns never reach a provider.
func TestBuild_SkipsCompressionSummariesAndErroredTurns(t *testing.T) {
	t.Parallel()
	c := newChain()
	c.add(roleSystem, "sys")
	c.add(roleUser, "first")
	c.add(roleAssistant, "half an answ", func(m *store.Message) { m.ErrorPayload = []byte(`{"message":"upstream 500"}`) })
	c.add(roleCompressionSummary, "audit record of a summary")
	c.add(roleUser, "retry")
	c.add(roleAssistant, "full answer")

	out, err := Build(t.Context(), c.q, c.params())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	var got []string
	for _, m := range out {
		got = append(got, m.Role+":"+m.Content)
	}
	want := []string{"system:sys", "user:first", "user:retry", "assistant:full answer"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("wire=%q\nwant %q", got, want)
	}
}

func TestBuild_ToolCallsBecomeToolUseAndToolResultTurns(t *testing.T) {
	t.Parallel()
	c := newChain()
	c.add(roleUser, "what's the weather")
	c.add(roleAssistant, "checking", func(m *store.Message) {
		m.ToolCalls = []byte(`[
			{"id":"call_1","name":"weather","input":{"city":"Paris"},"output":{"temp":21},"provider_opaque":"sig-abc"},
			{"id":"call_2","name":"clock","error":"timed out"}
		]`)
	})
	c.add(roleUser, "thanks")
	c.add(roleAssistant, "you're welcome")

	out, err := Build(t.Context(), c.q, c.params())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := roles(out); got != "user,assistant,user,user,assistant" {
		t.Fatalf("roles=%q", got)
	}

	a := out[1]
	if a.Content != "checking" || len(a.ToolResults) != 0 {
		t.Errorf("assistant turn=%+v", a)
	}
	wantUses := []providers.ToolUseBlock{
		{ID: "call_1", Name: "weather", Input: []byte(`{"city":"Paris"}`), ProviderOpaque: "sig-abc"},
		{ID: "call_2", Name: "clock", Input: []byte(`{}`)},
	}
	if !reflect.DeepEqual(a.ToolUses, wantUses) {
		t.Errorf("tool uses=%+v\nwant %+v", a.ToolUses, wantUses)
	}

	r := out[2]
	if r.Content != "" || len(r.ToolUses) != 0 {
		t.Errorf("tool-result turn carries content or uses: %+v", r)
	}
	wantResults := []providers.ToolResultBlock{
		{ToolUseID: "call_1", Output: []byte(`{"temp":21}`)},
		{ToolUseID: "call_2", Error: "timed out"},
	}
	if !reflect.DeepEqual(r.ToolResults, wantResults) {
		t.Errorf("tool results=%+v\nwant %+v", r.ToolResults, wantResults)
	}
	if out[3].Content != "thanks" {
		t.Errorf("the user's next turn must stay separate from the tool results; got %+v", out[3])
	}
}

func TestBuild_UnusableToolCallsFallBackToPlainAssistantTurn(t *testing.T) {
	t.Parallel()
	for name, payload := range map[string]string{"malformed": `{not json`, "empty list": `[]`, "wrong shape": `{"id":"x"}`} {
		c := newChain()
		c.add(roleUser, "q")
		c.add(roleAssistant, "answer", func(m *store.Message) { m.ToolCalls = []byte(payload) })
		out, err := Build(t.Context(), c.q, c.params())
		if err != nil {
			t.Fatalf("%s: Build: %v", name, err)
		}
		if len(out) != 2 || out[1].Content != "answer" || len(out[1].ToolUses) != 0 {
			t.Errorf("%s: wire=%+v", name, out)
		}
	}
}

// posRecorder notes the position each message was offered at.
type posRecorder struct {
	seen map[string]pluginapi.HistoryPos
}

func (p *posRecorder) Name() string        { return "cov-pos-recorder" }
func (p *posRecorder) DisplayName() string { return "Pos Recorder" }
func (p *posRecorder) Description() string { return "test" }
func (p *posRecorder) TransformHistoryMessage(msg providers.WireMessage, pos pluginapi.HistoryPos) []providers.WireMessage {
	key := msg.Content
	if len(msg.ToolResults) > 0 {
		key = "<tool results>"
	}
	p.seen[key] = pos
	return []providers.WireMessage{msg}
}

// The synthetic tool-result turn counts toward positions and is offered to
// transforms with no message id, since no stored row backs it.
func TestBuild_TransformPositionsCountTheToolResultTurn(t *testing.T) {
	t.Parallel()
	c := newChain()
	u1 := c.add(roleUser, "ask")
	a1 := c.add(roleAssistant, "calling", func(m *store.Message) {
		m.ToolCalls = []byte(`[{"id":"c1","name":"t","output":"ok"}]`)
	})
	a2 := c.add(roleAssistant, "done")

	rec := &posRecorder{seen: map[string]pluginapi.HistoryPos{}}
	p := c.params()
	p.Plugins = pluginapi.Pipeline{rec}
	if _, err := Build(t.Context(), c.q, p); err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := map[string]pluginapi.HistoryPos{
		"ask":            {FromHead: 3, FromHeadSameRole: 1, DestProviderType: "anthropic", MessageID: u1.ID},
		"calling":        {FromHead: 2, FromHeadSameRole: 1, DestProviderType: "anthropic", MessageID: a1.ID},
		"<tool results>": {FromHead: 1, FromHeadSameRole: 0, DestProviderType: "anthropic"},
		"done":           {FromHead: 0, FromHeadSameRole: 0, DestProviderType: "anthropic", MessageID: a2.ID},
	}
	if !reflect.DeepEqual(rec.seen, want) {
		t.Errorf("positions=%+v\nwant %+v", rec.seen, want)
	}
}

func TestSplitStoredToolCalls_EmptyPayload(t *testing.T) {
	t.Parallel()
	uses, results, ok := splitStoredToolCalls(nil)
	if ok || uses != nil || results != nil {
		t.Errorf("uses=%v results=%v ok=%v", uses, results, ok)
	}
}

func TestJoinParts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{"only"}, "only"},
		{[]string{"a", "b", "c"}, "a\n\nb\n\nc"},
	}
	for _, tc := range cases {
		if got := joinParts(tc.in); got != tc.want {
			t.Errorf("joinParts(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
}

func TestApplySystemContributions_EmptyExistingSystemIsNotPadded(t *testing.T) {
	t.Parallel()
	msgs := []providers.WireMessage{{Role: wireSystem, Content: ""}, {Role: wireUser, Content: "hi"}}
	out := applySystemContributions(msgs, "", "after")
	if len(out) != 2 || out[0].Content != "after" {
		t.Errorf("out=%+v; an empty system body must not leave a blank-line gap", out)
	}
	out = applySystemContributions(nil, "", "")
	if len(out) != 1 || out[0].Role != wireSystem || out[0].Content != "" {
		t.Errorf("no contributions on an empty prefix: %+v", out)
	}
}

func TestAppendDirection_ReplacesAnEmptyUserTurn(t *testing.T) {
	t.Parallel()
	msgs := []providers.WireMessage{{Role: wireAssistant, Content: "a"}, {Role: wireUser, Content: ""}}
	out := AppendDirection(msgs, "speak as Ada")
	if len(out) != 2 || out[1].Content != "speak as Ada" {
		t.Errorf("out=%+v; an empty user turn takes the direction with no leading separator", out)
	}
	out = AppendDirection(nil, "open the scene")
	if len(out) != 1 || out[0].Role != wireUser || out[0].Content != "open the scene" {
		t.Errorf("empty prefix: %+v", out)
	}
}
