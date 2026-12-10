package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

const covCapableDriverType = "cov-capable-e2e"

var covCapableDrivers sync.Map // key → *covCapableDriver

func init() {
	providers.Register(covCapableDriverType, func(_ providers.Deps, cfg json.RawMessage) (providers.Provider, error) {
		if v, ok := covCapableDrivers.Load(covKeyFromConfig(cfg)); ok {
			return v.(*covCapableDriver), nil
		}
		return nil, errors.New("cov capable driver: no instance registered for this config")
	})
}

// covCapableDriver is a scripted stateless driver that also counts tokens and
// manages explicit caches, recording every call so tests can assert on what
// the service asked of it.
type covCapableDriver struct {
	covScriptedDriver

	cmu        sync.Mutex
	tokenCount int
	countErr   error
	counted    [][]providers.WireMessage

	createErr error
	ttl       time.Duration
	created   [][]providers.WireMessage
	applied   []covCacheApply
	deleted   []string
}

type covCacheApply struct {
	ref   string
	count int
}

func (d *covCapableDriver) CountTokens(_ context.Context, _ string, msgs []providers.WireMessage) (int, error) {
	d.cmu.Lock()
	defer d.cmu.Unlock()
	d.counted = append(d.counted, msgs)
	return d.tokenCount, d.countErr
}

func (d *covCapableDriver) CreateExplicitCacheRef(_ context.Context, _ string, prefix []providers.WireMessage) (string, time.Time, error) {
	d.cmu.Lock()
	defer d.cmu.Unlock()
	if d.createErr != nil {
		return "", time.Time{}, d.createErr
	}
	d.created = append(d.created, append([]providers.WireMessage(nil), prefix...))
	return fmt.Sprintf("cache-%d", len(d.created)), time.Now().Add(d.ttl), nil
}

func (d *covCapableDriver) ApplyExplicitCacheRef(req *providers.SendRequest, ref string, n int) {
	d.cmu.Lock()
	defer d.cmu.Unlock()
	d.applied = append(d.applied, covCacheApply{ref: ref, count: n})
	req.Messages = req.Messages[n:]
}

func (d *covCapableDriver) DeleteExplicitCacheRef(_ context.Context, ref string) error {
	d.cmu.Lock()
	defer d.cmu.Unlock()
	d.deleted = append(d.deleted, ref)
	return nil
}

func (d *covCapableDriver) snapshot() (created int, applied []covCacheApply, deleted []string) {
	d.cmu.Lock()
	defer d.cmu.Unlock()
	return len(d.created), append([]covCacheApply(nil), d.applied...), append([]string(nil), d.deleted...)
}

// seedCapable swaps the fixture's provider for the capable driver, with one
// enabled model that has a context window.
func seedCapable(t *testing.T, q *store.Queries, drv *covCapableDriver) sendFixture {
	t.Helper()
	covCapableDrivers.Store(t.Name(), drv)
	t.Cleanup(func() { covCapableDrivers.Delete(t.Name()) })

	f := seedSendable(t, q, registerFakeDriver(t, "cov-plain", []providers.Chunk{textChunk("x"), doneChunk()}, nil))
	prid, _ := uuid.NewV7()
	cfg, _ := json.Marshal(map[string]string{"key": t.Name()})
	prov, err := q.CreateUserModelProvider(context.Background(), store.CreateUserModelProviderParams{
		ID: prid, UserID: f.user.ID, Type: covCapableDriverType, Label: "capable", ConfigEncrypted: cfg,
	})
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	window := int32(200000)
	if _, err := q.UpsertUserModel(context.Background(), store.UpsertUserModelParams{
		UserModelProviderID: prov.ID,
		ModelID:             "capable-model",
		DisplayName:         "Capable",
		ContextWindow:       &window,
		MetadataSource:      "manual",
		MetadataSnapshotAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
	f.modelID = "capable-model"
	f.provider = prov
	return f
}

// --- CountContextTokens ---

func TestCountContextTokens_CountsTheActivePrefix(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	drv := &covCapableDriver{tokenCount: 1234}
	f := seedCapable(t, q, drv)

	uid, _ := uuid.NewV7()
	if _, err := q.CreateMessage(context.Background(), store.CreateMessageParams{
		ID: uid, ContextID: f.contextID, ParentID: &f.systemMsgID, Role: "user", Content: "how long is this?",
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}

	resp, err := svc.CountContextTokens(ctxAsUser(f.user), connect.NewRequest(&psmithv1.CountContextTokensRequest{
		ContextId: f.contextID.String(), ProviderId: f.provider.ID.String(), ModelId: f.modelID,
	}))
	if err != nil {
		t.Fatalf("CountContextTokens: %v", err)
	}
	if resp.Msg.TokenCount != 1234 || resp.Msg.ContextWindow != 200000 {
		t.Errorf("response = %+v", resp.Msg)
	}
	if len(drv.counted) != 1 {
		t.Fatalf("driver counted %d times", len(drv.counted))
	}
	msgs := drv.counted[0]
	if len(msgs) != 2 || msgs[0].Role != "system" || msgs[0].Content != "You are concise." ||
		msgs[1].Role != "user" || msgs[1].Content != "how long is this?" {
		t.Errorf("driver should be handed the whole prefix, got %+v", msgs)
	}
}

func TestCountContextTokens_Rejections(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	drv := &covCapableDriver{countErr: errors.New("tokenizer down")}
	f := seedCapable(t, q, drv)
	other := mustCreateUser(t, q, "cov-other")

	// A provider on the plain fake driver, which has no CountTokens.
	plainID, _ := uuid.NewV7()
	plain, err := q.CreateUserModelProvider(context.Background(), store.CreateUserModelProviderParams{
		ID: plainID, UserID: f.user.ID, Type: registerFakeDriver(t, "cov-nocount", nil, nil), Label: "plain", ConfigEncrypted: []byte("{}"),
	})
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	if _, err := q.UpsertUserModel(context.Background(), store.UpsertUserModelParams{
		UserModelProviderID: plain.ID, ModelID: "plain-model", DisplayName: "Plain",
		MetadataSource: "manual", MetadataSnapshotAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}

	good := func() *psmithv1.CountContextTokensRequest {
		return &psmithv1.CountContextTokensRequest{
			ContextId: f.contextID.String(), ProviderId: f.provider.ID.String(), ModelId: f.modelID,
		}
	}
	cases := []struct {
		name   string
		ctx    context.Context
		mutate func(*psmithv1.CountContextTokensRequest)
		want   connect.Code
	}{
		{"bad context id", ctxAsUser(f.user), func(r *psmithv1.CountContextTokensRequest) { r.ContextId = "nope" }, connect.CodeInvalidArgument},
		{"bad provider id", ctxAsUser(f.user), func(r *psmithv1.CountContextTokensRequest) { r.ProviderId = "nope" }, connect.CodeInvalidArgument},
		{"empty model", ctxAsUser(f.user), func(r *psmithv1.CountContextTokensRequest) { r.ModelId = "" }, connect.CodeInvalidArgument},
		{"unknown context", ctxAsUser(f.user), func(r *psmithv1.CountContextTokensRequest) { r.ContextId = uuid.NewString() }, connect.CodeNotFound},
		{"someone else's context", ctxAs(other), func(*psmithv1.CountContextTokensRequest) {}, connect.CodeNotFound},
		{"unknown provider", ctxAsUser(f.user), func(r *psmithv1.CountContextTokensRequest) { r.ProviderId = uuid.NewString() }, connect.CodeInvalidArgument},
		{"model not enabled", ctxAsUser(f.user), func(r *psmithv1.CountContextTokensRequest) { r.ModelId = "ghost" }, connect.CodeInvalidArgument},
		{"driver cannot count", ctxAsUser(f.user), func(r *psmithv1.CountContextTokensRequest) {
			r.ProviderId = plain.ID.String()
			r.ModelId = "plain-model"
		}, connect.CodeUnimplemented},
		{"driver count fails", ctxAsUser(f.user), func(*psmithv1.CountContextTokensRequest) {}, connect.CodeInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := good()
			tc.mutate(req)
			_, err := svc.CountContextTokens(tc.ctx, connect.NewRequest(req))
			assertCode(t, err, tc.want)
		})
	}

	t.Run("no catalog", func(t *testing.T) {
		bare := NewService(q, nil, nil, nil, nil, nil, nil)
		_, err := bare.CountContextTokens(ctxAsUser(f.user), connect.NewRequest(good()))
		assertCode(t, err, connect.CodeUnimplemented)
	})
}

// --- explicit cache ---

func covWire(n int) []providers.WireMessage {
	out := make([]providers.WireMessage, 0, n)
	for i := 0; i < n; i++ {
		role := "user"
		if i == 0 {
			role = "system"
		} else if i%2 == 0 {
			role = "assistant"
		}
		out = append(out, providers.WireMessage{Role: role, Content: fmt.Sprintf("message %d", i)})
	}
	return out
}

func TestExplicitCache_CreateThenHitThenDiverge(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	drv := &covCapableDriver{ttl: time.Hour}
	f := seedCapable(t, q, drv)
	ctx := context.Background()

	// Turn 1: nothing stored. Everything but the tail user message is cached.
	req := providers.SendRequest{Messages: covWire(4)}
	if !svc.maybeAttachExplicitCache(ctx, drv, covCapableDriverType, f.contextID, "capable-model", &req) {
		t.Fatal("first turn should create and attach a cache")
	}
	if len(req.Messages) != 1 || req.Messages[0].Content != "message 3" {
		t.Errorf("request should be trimmed to the uncached tail, got %+v", req.Messages)
	}
	row, err := q.GetExplicitCache(ctx, store.GetExplicitCacheParams{
		ContextID: f.contextID, ProviderType: covCapableDriverType, ModelID: "capable-model",
	})
	if err != nil {
		t.Fatalf("GetExplicitCache: %v", err)
	}
	if row.CacheRef != "cache-1" || row.PrefixMessageCount != 3 || row.PrefixHash != hashWirePrefix(covWire(4)[:3]) {
		t.Errorf("stored cache row = %+v", row)
	}

	// Turn 2: the conversation grew by two; the stored prefix still matches,
	// so the same reference is reused and nothing new is created.
	req = providers.SendRequest{Messages: covWire(6)}
	if !svc.maybeAttachExplicitCache(ctx, drv, covCapableDriverType, f.contextID, "capable-model", &req) {
		t.Fatal("second turn should hit the stored cache")
	}
	if len(req.Messages) != 3 {
		t.Errorf("hit should trim the 3 cached messages, leaving 3, got %d", len(req.Messages))
	}
	created, applied, deleted := drv.snapshot()
	if created != 1 || len(deleted) != 0 {
		t.Errorf("a hit must not create or delete: created=%d deleted=%v", created, deleted)
	}
	if len(applied) != 2 || applied[1] != (covCacheApply{ref: "cache-1", count: 3}) {
		t.Errorf("applied = %+v", applied)
	}

	// Turn 3: history was edited under the cached prefix. The old cache is
	// dropped upstream and a fresh one replaces it.
	diverged := covWire(6)
	diverged[1].Content = "edited"
	req = providers.SendRequest{Messages: diverged}
	if !svc.maybeAttachExplicitCache(ctx, drv, covCapableDriverType, f.contextID, "capable-model", &req) {
		t.Fatal("diverged turn should recreate and attach")
	}
	created, applied, deleted = drv.snapshot()
	if created != 2 || len(deleted) != 1 || deleted[0] != "cache-1" {
		t.Errorf("divergence should delete cache-1 and create another: created=%d deleted=%v", created, deleted)
	}
	if applied[len(applied)-1] != (covCacheApply{ref: "cache-2", count: 5}) {
		t.Errorf("last apply = %+v", applied[len(applied)-1])
	}
	row, err = q.GetExplicitCache(ctx, store.GetExplicitCacheParams{
		ContextID: f.contextID, ProviderType: covCapableDriverType, ModelID: "capable-model",
	})
	if err != nil || row.CacheRef != "cache-2" || row.PrefixMessageCount != 5 {
		t.Errorf("row after recreate = %+v err=%v", row, err)
	}
}

func TestExplicitCache_NearExpiryIsRecreated(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	// Shorter than cacheRecreateBuffer: valid upstream, but too close to
	// expiring mid-send to trust.
	drv := &covCapableDriver{ttl: cacheRecreateBuffer / 2}
	f := seedCapable(t, q, drv)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		req := providers.SendRequest{Messages: covWire(4)}
		if !svc.maybeAttachExplicitCache(ctx, drv, covCapableDriverType, f.contextID, "capable-model", &req) {
			t.Fatalf("turn %d should attach", i)
		}
	}
	created, _, deleted := drv.snapshot()
	if created != 2 || len(deleted) != 1 || deleted[0] != "cache-1" {
		t.Errorf("a near-expiry cache should be replaced: created=%d deleted=%v", created, deleted)
	}
}

func TestExplicitCache_ShorterRequestThanStoredPrefixRecreates(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	drv := &covCapableDriver{ttl: time.Hour}
	f := seedCapable(t, q, drv)
	ctx := context.Background()

	req := providers.SendRequest{Messages: covWire(6)}
	svc.maybeAttachExplicitCache(ctx, drv, covCapableDriverType, f.contextID, "capable-model", &req)
	// A branch switch to an earlier point: fewer messages than the cache covers.
	req = providers.SendRequest{Messages: covWire(3)}
	if !svc.maybeAttachExplicitCache(ctx, drv, covCapableDriverType, f.contextID, "capable-model", &req) {
		t.Fatal("should recreate for the shorter prefix")
	}
	created, applied, deleted := drv.snapshot()
	if created != 2 || len(deleted) != 1 {
		t.Errorf("created=%d deleted=%v", created, deleted)
	}
	if applied[len(applied)-1].count != 2 {
		t.Errorf("new cache should cover 2 messages, got %+v", applied[len(applied)-1])
	}
}

func TestExplicitCache_NotAttached(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	drv := &covCapableDriver{ttl: time.Hour, createErr: errors.New("prefix below minimum")}
	f := seedCapable(t, q, drv)
	ctx := context.Background()

	req := providers.SendRequest{Messages: covWire(4)}
	if svc.maybeAttachExplicitCache(ctx, nil, covCapableDriverType, f.contextID, "capable-model", &req) {
		t.Error("nil driver must not attach")
	}
	short := providers.SendRequest{Messages: covWire(1)}
	if svc.maybeAttachExplicitCache(ctx, drv, covCapableDriverType, f.contextID, "capable-model", &short) {
		t.Error("a single message leaves nothing to cache")
	}
	if svc.maybeAttachExplicitCache(ctx, drv, covCapableDriverType, f.contextID, "capable-model", &req) {
		t.Error("a failed create must not attach")
	}
	if len(req.Messages) != 4 {
		t.Errorf("an unattached request must be left whole, got %d messages", len(req.Messages))
	}
	if _, err := q.GetExplicitCache(ctx, store.GetExplicitCacheParams{
		ContextID: f.contextID, ProviderType: covCapableDriverType, ModelID: "capable-model",
	}); err == nil {
		t.Error("no cache row should be stored when create fails")
	}

	// A lookup that fails for a reason other than "no row" sends uncached
	// rather than risk creating a duplicate upstream.
	drv.createErr = nil
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if svc.maybeAttachExplicitCache(cancelled, drv, covCapableDriverType, f.contextID, "capable-model", &req) {
		t.Error("a failed lookup must not attach")
	}
	if created, _, _ := drv.snapshot(); created != 0 {
		t.Errorf("a failed lookup must not create upstream, created=%d", created)
	}
}

func TestHashWirePrefix_LengthPrefixedFieldsDoNotCollide(t *testing.T) {
	t.Parallel()
	a := hashWirePrefix([]providers.WireMessage{{Role: "user", Content: "chi"}})
	b := hashWirePrefix([]providers.WireMessage{{Role: "userc", Content: "hi"}})
	if a == b {
		t.Error("role/content boundary must be part of the hash")
	}
	c := hashWirePrefix([]providers.WireMessage{{Role: "user", Content: "chi", Thinking: json.RawMessage(`[1]`)}})
	if a == c {
		t.Error("thinking must be part of the hash")
	}
	if a != hashWirePrefix([]providers.WireMessage{{Role: "user", Content: "chi"}}) {
		t.Error("hash must be stable")
	}
}

func TestSendMessage_ExplicitCacheSettingTrimsTheWireAndStampsTheMessage(t *testing.T) {
	t.Parallel()
	svc, q, sup := newFullSvc(t)
	drv := &covCapableDriver{ttl: time.Hour}
	drv.rounds = [][]providers.Chunk{{textChunk("cached answer"), doneChunk()}}
	f := seedCapable(t, q, drv)

	on := true
	if _, err := svc.UpdateConversation(ctxAsUser(f.user), connect.NewRequest(&psmithv1.UpdateConversationRequest{
		Id: f.conv.ID.String(),
		Settings: &psmithv1.ConversationSettings{
			CallSettings: &psmithv1.CallSettings{ExplicitCache: &on},
		},
	})); err != nil {
		t.Fatalf("UpdateConversation: %v", err)
	}

	_, asst := runOneTurn(t, svc, sup, q, f, "first question")
	if asst.ExplicitCacheAttached == nil || !*asst.ExplicitCacheAttached {
		t.Errorf("assistant row should record the cache as attached, got %v", asst.ExplicitCacheAttached)
	}
	reqs := drv.requests()
	if len(reqs) != 1 {
		t.Fatalf("driver sends = %d", len(reqs))
	}
	if len(reqs[0].Messages) != 1 || reqs[0].Messages[0].Content != "first question" {
		t.Errorf("driver should only receive the uncached tail, got %+v", reqs[0].Messages)
	}
	created, applied, _ := drv.snapshot()
	if created != 1 || len(applied) != 1 || applied[0].count != 1 {
		t.Errorf("created=%d applied=%+v", created, applied)
	}
}
