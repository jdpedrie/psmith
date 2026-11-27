package embeddersvc

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/embeddings"
	"github.com/jdpedrie/psmith/server/store"
)

// embeddedMessage writes one message for user, embedded under model at
// 768 dimensions.
func embeddedMessage(t *testing.T, q *store.Queries, userID uuid.UUID, model string) uuid.UUID {
	t.Helper()
	return embeddedMessageAt(t, q, userID, model, 768)
}

func embeddedMessageAt(t *testing.T, q *store.Queries, userID uuid.UUID, model string, dims int) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	p, err := q.CreateProfile(ctx, store.CreateProfileParams{ID: uuid.New(), UserID: userID, Name: "p-" + uuid.NewString()[:6]})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	c, err := q.CreateConversation(ctx, store.CreateConversationParams{ID: uuid.New(), UserID: userID, ProfileID: p.ID})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	cx, err := q.CreateContext(ctx, store.CreateContextParams{ID: uuid.New(), ConversationID: c.ID, ContextActivationTime: time.Now().UTC()})
	if err != nil {
		t.Fatalf("CreateContext: %v", err)
	}
	m, err := q.CreateMessage(ctx, store.CreateMessageParams{ID: uuid.New(), ContextID: cx.ID, Role: "user", Content: "remember the tides"})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	v := pgvector.NewVector(make([]float32, dims))
	at := time.Now().UTC()
	if err := q.SetMessageEmbedding(ctx, store.SetMessageEmbeddingParams{ID: m.ID, Embedding: &v, EmbeddingModel: &model, EmbeddingAt: &at}); err != nil {
		t.Fatalf("SetMessageEmbedding: %v", err)
	}
	return m.ID
}

func embeddingModel(t *testing.T, q *store.Queries, id uuid.UUID) *string {
	t.Helper()
	m, err := q.GetMessageByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	return m.EmbeddingModel
}

func save(t *testing.T, f fixture, model string) {
	t.Helper()
	saveAt(t, f, model, 768)
}

func saveAt(t *testing.T, f fixture, model string, dims int32) {
	t.Helper()
	enabled := true
	if _, err := f.svc.UpdateEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.UpdateEmbedderConfigRequest{
		Type: strPtr("openai"), BaseUrl: strPtr("http://localhost:11434/v1"), Model: strPtr(model),
		Dimensions: int32Ptr(dims), Enabled: &enabled,
	})); err != nil {
		t.Fatalf("Update to %s at %d: %v", model, dims, err)
	}
}

// A new model can't search the old one's vectors, so they go and the
// backfill worker finds every row unembedded again.
func TestUpdateEmbedderConfig_ModelChangeClearsOldVectors(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	save(t, f, "nomic-embed-text")
	mine := embeddedMessage(t, f.queries, f.user.ID, "nomic-embed-text")

	other, err := f.queries.CreateUser(context.Background(), store.CreateUserParams{ID: uuid.New(), Username: "other-" + uuid.NewString()[:8], PasswordHash: "x"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	theirs := embeddedMessage(t, f.queries, other.ID, "nomic-embed-text")

	before, err := f.queries.CountUnembeddedMessages(context.Background(), f.user.ID)
	if err != nil || before != 0 {
		t.Fatalf("unembedded before = %d, %v; want 0", before, err)
	}

	save(t, f, "mxbai-embed-large")

	if m := embeddingModel(t, f.queries, mine); m != nil {
		t.Errorf("my vector survived the model change, still under %q", *m)
	}
	if n, _ := f.queries.CountUnembeddedMessages(context.Background(), f.user.ID); n != 1 {
		t.Errorf("unembedded after = %d, want 1 so the worker re-embeds it", n)
	}
	if m := embeddingModel(t, f.queries, theirs); m == nil || *m != "nomic-embed-text" {
		t.Errorf("another user's vector was touched: %v", m)
	}
}

// Saving without changing the model (a new key, say) keeps the vectors.
func TestUpdateEmbedderConfig_SameModelKeepsVectors(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	save(t, f, "nomic-embed-text")
	id := embeddedMessage(t, f.queries, f.user.ID, "nomic-embed-text")

	key := "new-key"
	if _, err := f.svc.UpdateEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.UpdateEmbedderConfigRequest{ApiKey: &key})); err != nil {
		t.Fatalf("Update key: %v", err)
	}
	if m := embeddingModel(t, f.queries, id); m == nil || *m != "nomic-embed-text" {
		t.Errorf("vector lost on a save that kept the model: %v", m)
	}
}

// A model that takes a dimension setting keeps its name when the setting
// changes. The old vectors are a different length, so they go too.
func TestUpdateEmbedderConfig_DimensionChangeClearsOldVectors(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	saveAt(t, f, "text-embedding-3-small", 1536)
	mine := embeddedMessageAt(t, f.queries, f.user.ID, "text-embedding-3-small", 1536)

	other, err := f.queries.CreateUser(context.Background(), store.CreateUserParams{ID: uuid.New(), Username: "other-" + uuid.NewString()[:8], PasswordHash: "x"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	theirs := embeddedMessageAt(t, f.queries, other.ID, "text-embedding-3-small", 1536)

	saveAt(t, f, "text-embedding-3-small", 512)

	if m := embeddingModel(t, f.queries, mine); m != nil {
		t.Error("my 1536-dimension vector survived a change to 512")
	}
	if n, _ := f.queries.CountUnembeddedMessages(context.Background(), f.user.ID); n != 1 {
		t.Errorf("unembedded after = %d, want 1 so the worker re-embeds it", n)
	}
	if m := embeddingModel(t, f.queries, theirs); m == nil {
		t.Error("another user's vector was cleared")
	}
}

// Saving the same model and dimension keeps vectors of that shape.
func TestUpdateEmbedderConfig_SameDimensionKeepsVectors(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	saveAt(t, f, "text-embedding-3-large", 3072)
	id := embeddedMessageAt(t, f.queries, f.user.ID, "text-embedding-3-large", 3072)
	saveAt(t, f, "text-embedding-3-large", 3072)
	if m := embeddingModel(t, f.queries, id); m == nil {
		t.Error("vector lost on a save that kept the model and dimension")
	}
}

func TestUpdateEmbedderConfig_AcceptsDimensionsInRange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, d := range []int32{1, 768, 1024, 1536, 3072, embeddings.MaxDimensions} {
		resp, err := f.svc.UpdateEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.UpdateEmbedderConfigRequest{
			Type: strPtr("openai"), BaseUrl: strPtr("https://api.openai.com/v1"), Model: strPtr("text-embedding-3-small"),
			Dimensions: int32Ptr(d),
		}))
		if err != nil {
			t.Fatalf("dimensions %d: %v", d, err)
		}
		if got := resp.Msg.Config.Dimensions; got != d {
			t.Errorf("saved dimensions = %d, want %d", got, d)
		}
	}
}

func TestUpdateEmbedderConfig_RejectsDimensionsOutOfRange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, d := range []int32{0, -4, embeddings.MaxDimensions + 1} {
		_, err := f.svc.UpdateEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.UpdateEmbedderConfigRequest{
			Type: strPtr("openai"), BaseUrl: strPtr("https://api.openai.com/v1"), Model: strPtr("text-embedding-3-small"),
			Dimensions: int32Ptr(d),
		}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("dimensions %d: err = %v, want InvalidArgument", d, err)
		}
		if !strings.Contains(err.Error(), "between 1 and 8192") {
			t.Errorf("dimensions %d: error %q does not state the range", d, err)
		}
	}
	if _, err := f.queries.GetUserEmbedderConfig(context.Background(), f.user.ID); err == nil {
		t.Error("a refused config was saved anyway")
	}
}
