package embeddersvc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/embeddings"
	"github.com/jdpedrie/psmith/server/store"
)

// fixedLength is a driver whose vectors are always 1536 long, whatever
// the config says, and which checks nothing itself: the service is the
// only thing between it and the caller.
type fixedLength struct {
	model string
	dims  int
	fail  bool
}

func (f fixedLength) Model() string   { return f.model }
func (f fixedLength) Dimensions() int { return f.dims }
func (f fixedLength) Embed(_ context.Context, inputs []string) ([][]float32, error) {
	if f.fail {
		return nil, errors.New("connection refused")
	}
	out := make([][]float32, len(inputs))
	for i := range out {
		out[i] = make([]float32, 1536)
	}
	return out, nil
}

func init() {
	embeddings.Register("fixed-1536", func(raw json.RawMessage) (embeddings.Embedder, error) {
		var c struct {
			Model      string `json:"model"`
			Dimensions int    `json:"dimensions"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		return fixedLength{model: c.Model, dims: c.Dimensions, fail: c.Model == "down"}, nil
	})
}

func saveFixed(t *testing.T, f fixture, model string, dims int32, enabled bool) {
	t.Helper()
	if _, err := f.svc.UpdateEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.UpdateEmbedderConfigRequest{
		Type: strPtr("fixed-1536"), BaseUrl: strPtr("http://unused"), Model: strPtr(model),
		Dimensions: int32Ptr(dims), Enabled: &enabled,
	})); err != nil {
		t.Fatalf("Update: %v", err)
	}
}

func runTest(t *testing.T, f fixture) *psmithv1.TestEmbedderConfigResponse {
	t.Helper()
	resp, err := f.svc.TestEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.TestEmbedderConfigRequest{}))
	if err != nil {
		t.Fatalf("TestEmbedderConfig: %v", err)
	}
	return resp.Msg
}

func TestTestEmbedderConfig_PassesWhenTheLengthMatches(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	saveFixed(t, f, "m", 1536, true)
	if got := runTest(t, f); !got.Ok || got.ErrorMessage != "" {
		t.Errorf("test = %+v, want ok", got)
	}
}

// The embedder answers, but with a length the config doesn't expect.
// Saving that config would have the worker refuse every row, so the test
// button has to say so, with both numbers.
func TestTestEmbedderConfig_RejectsTheWrongLength(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	saveFixed(t, f, "m", 768, true)
	got := runTest(t, f)
	if got.Ok {
		t.Fatal("test passed with a 1536-dimension answer to a 768-dimension config")
	}
	for _, n := range []string{"1536", "768"} {
		if !strings.Contains(got.ErrorMessage, n) {
			t.Errorf("message %q does not name %s", got.ErrorMessage, n)
		}
	}
}

func TestTestEmbedderConfig_ReportsAnEmbedderThatIsDown(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	saveFixed(t, f, "down", 1536, true)
	if got := runTest(t, f); got.Ok || !strings.Contains(got.ErrorMessage, "connection refused") {
		t.Errorf("test = %+v, want the embedder's own error", got)
	}
}

func TestTestEmbedderConfig_NoConfig(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if got := runTest(t, f); got.Ok || got.ErrorMessage == "" {
		t.Errorf("test = %+v, want a not-configured message", got)
	}
}

func stats(t *testing.T, f fixture) *psmithv1.GetEmbedderStatsResponse {
	t.Helper()
	resp, err := f.svc.GetEmbedderStats(f.ctxAsUser, connect.NewRequest(&psmithv1.GetEmbedderStatsRequest{}))
	if err != nil {
		t.Fatalf("GetEmbedderStats: %v", err)
	}
	return resp.Msg
}

func TestGetEmbedderStats_CountsEmbeddedAndUnembedded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	saveAt(t, f, "m", 1024)
	embeddedMessageAt(t, f.queries, f.user.ID, "m", 1024)
	embeddedMessageAt(t, f.queries, f.user.ID, "m", 1024)
	pending := embeddedMessageAt(t, f.queries, f.user.ID, "m", 1024)
	if err := f.queries.ClearMessageEmbedding(context.Background(), pending); err != nil {
		t.Fatalf("ClearMessageEmbedding: %v", err)
	}
	other, err := f.queries.CreateUser(context.Background(), store.CreateUserParams{ID: uuid.New(), Username: "other-" + uuid.NewString()[:8], PasswordHash: "x"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	embeddedMessageAt(t, f.queries, other.ID, "m", 1024)

	got := stats(t, f)
	if got.EmbeddedCount != 2 || got.UnembeddedCount != 1 {
		t.Errorf("embedded %d, unembedded %d; want 2 and 1", got.EmbeddedCount, got.UnembeddedCount)
	}
}

// worker_active has to match what the resolver in cmd/psmithd does: an
// enabled row embeds, and PSMITH_EMBEDDER embeds for everyone else.
func TestGetEmbedderStats_WorkerActive(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if stats(t, f).WorkerActive {
		t.Error("active with no row and no server default")
	}
	saveFixed(t, f, "m", 1536, false)
	if stats(t, f).WorkerActive {
		t.Error("active with a disabled row and no server default")
	}
	saveFixed(t, f, "m", 1536, true)
	if !stats(t, f).WorkerActive {
		t.Error("inactive with an enabled row")
	}

	g := newFixture(t)
	g.svc.SetServerDefault(true)
	if !stats(t, g).WorkerActive {
		t.Error("inactive with no row though the server default embeds for this user")
	}
	saveFixed(t, g, "m", 1536, false)
	if !stats(t, g).WorkerActive {
		t.Error("inactive with a disabled row though the server default embeds for this user")
	}
}

func TestDeleteStoredEmbeddings_ClearsTheCallersVectorsOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	saveAt(t, f, "m", 1024)
	a := embeddedMessageAt(t, f.queries, f.user.ID, "m", 1024)
	// A leftover from an earlier model and dimension goes too.
	b := embeddedMessageAt(t, f.queries, f.user.ID, "older", 768)
	other, err := f.queries.CreateUser(context.Background(), store.CreateUserParams{ID: uuid.New(), Username: "other-" + uuid.NewString()[:8], PasswordHash: "x"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	theirs := embeddedMessageAt(t, f.queries, other.ID, "m", 1024)
	before := f.invalCnt.n

	resp, err := f.svc.DeleteStoredEmbeddings(f.ctxAsUser, connect.NewRequest(&psmithv1.DeleteStoredEmbeddingsRequest{}))
	if err != nil {
		t.Fatalf("DeleteStoredEmbeddings: %v", err)
	}
	if resp.Msg.ClearedCount != 2 {
		t.Errorf("cleared_count = %d, want 2", resp.Msg.ClearedCount)
	}
	for _, id := range []uuid.UUID{a, b} {
		m, err := f.queries.GetMessageByID(context.Background(), id)
		if err != nil {
			t.Fatalf("GetMessageByID: %v", err)
		}
		if m.Embedding != nil || m.EmbeddingModel != nil || m.EmbeddingAt != nil {
			t.Errorf("message %s kept part of its embedding triple", id)
		}
	}
	if m := embeddingModel(t, f.queries, theirs); m == nil {
		t.Error("another user's vector was cleared")
	}
	if got := stats(t, f); got.EmbeddedCount != 0 || got.UnembeddedCount != 2 || !got.WorkerActive {
		t.Errorf("stats after delete = %+v; want 0 embedded, 2 waiting for the worker, still active", got)
	}

	cfg, err := f.svc.GetEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.GetEmbedderConfigRequest{}))
	if err != nil {
		t.Fatalf("GetEmbedderConfig: %v", err)
	}
	if c := cfg.Msg.Config; !c.Enabled || c.Model != "m" || c.Dimensions != 1024 {
		t.Errorf("delete changed the config: %+v", c)
	}
	if f.invalCnt.n != before {
		t.Error("delete invalidated the embedder cache though the config did not change")
	}

	again, err := f.svc.DeleteStoredEmbeddings(f.ctxAsUser, connect.NewRequest(&psmithv1.DeleteStoredEmbeddingsRequest{}))
	if err != nil || again.Msg.ClearedCount != 0 {
		t.Errorf("second delete: err %v, want 0 cleared", err)
	}
}
