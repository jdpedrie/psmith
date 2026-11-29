package conversations

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/store"
)

// forecastEnv is a conversation with one priced model, plus the raw
// pool: the forecast is about elapsed time, and tests move rows into
// the past rather than wait.
type forecastEnv struct {
	t    *testing.T
	svc  *Service
	q    *store.Queries
	pool *pgxpool.Pool
	f    sendFixture
}

// The fixture model prices at $5 input, $0.50 cache read, $6.25 cache
// write per million.
func newForecastEnv(t *testing.T) *forecastEnv {
	t.Helper()
	svc, q, _, pool := newFullSvcWithPool(t)
	f := seedAnthropicSendable(t, q, "http://unused.invalid")
	e := &forecastEnv{t: t, svc: svc, q: q, pool: pool, f: f}
	e.priceModel(f.provider.ID, f.modelID, fp(5), fp(0.5), fp(6.25), nil)
	return e
}

func fp(v float64) *float64 { return &v }
func ip(v int32) *int32     { return &v }

func (e *forecastEnv) priceModel(providerID uuid.UUID, modelID string, in, read, write *float64, tiers []byte) {
	e.t.Helper()
	if _, err := e.q.UpsertUserModel(context.Background(), store.UpsertUserModelParams{
		UserModelProviderID:  providerID,
		ModelID:              modelID,
		DisplayName:          modelID,
		InputPricePerMillion: in,
		CacheReadPerMillion:  read,
		CacheWritePerMillion: write,
		PricingTiers:         tiers,
		MetadataSource:       "manual",
		MetadataSnapshotAt:   time.Now().UTC(),
	}); err != nil {
		e.t.Fatalf("UpsertUserModel: %v", err)
	}
}

func (e *forecastEnv) provider(driverType, config string) store.UserModelProvider {
	e.t.Helper()
	id, _ := uuid.NewV7()
	prov, err := e.q.CreateUserModelProvider(context.Background(), store.CreateUserModelProviderParams{
		ID: id, UserID: e.f.user.ID, Type: driverType, Label: driverType, ConfigEncrypted: []byte(config),
	})
	if err != nil {
		e.t.Fatalf("CreateUserModelProvider: %v", err)
	}
	return prov
}

type replyUsage struct {
	input, cacheRead, cacheWrite, output int32
}

// The standard reply: a 150,000-token request that produced 1,000.
var bigReply = replyUsage{input: 2_000, cacheRead: 140_000, cacheWrite: 8_000, output: 1_000}

// turn appends a user message and a reply with usage under parent, by
// the given provider and model, and dates the reply `age` ago. Returns
// (user message id, reply id).
func (e *forecastEnv) turn(parent uuid.UUID, providerID uuid.UUID, modelID string, u replyUsage, age time.Duration) (uuid.UUID, uuid.UUID) {
	e.t.Helper()
	ctx := context.Background()
	uid, _ := uuid.NewV7()
	if _, err := e.q.CreateMessage(ctx, store.CreateMessageParams{
		ID: uid, ContextID: e.f.contextID, ParentID: &parent, Role: "user", Content: "question",
	}); err != nil {
		e.t.Fatalf("CreateMessage: %v", err)
	}
	aid, _ := uuid.NewV7()
	if _, err := e.q.CreateAssistantMessageWithUsage(ctx, store.CreateAssistantMessageWithUsageParams{
		ID: aid, ContextID: e.f.contextID, ParentID: &uid, Role: "assistant", Content: "answer",
		ProviderID: &providerID, ModelID: &modelID,
		InputTokens: ip(u.input), OutputTokens: ip(u.output),
		CacheReadTokens: ip(u.cacheRead), CacheWriteTokens: ip(u.cacheWrite),
	}); err != nil {
		e.t.Fatalf("CreateAssistantMessageWithUsage: %v", err)
	}
	e.exec(`UPDATE messages SET created_at = NOW() - $2::interval WHERE id IN ($1, $3)`, aid, age.String(), uid)
	e.setLeaf(aid)
	return uid, aid
}

func (e *forecastEnv) setLeaf(id uuid.UUID) {
	e.t.Helper()
	if _, err := e.q.UpdateContextCurrentLeaf(context.Background(), store.UpdateContextCurrentLeafParams{
		ID: e.f.contextID, CurrentLeafMessageID: &id,
	}); err != nil {
		e.t.Fatalf("UpdateContextCurrentLeaf: %v", err)
	}
}

func (e *forecastEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("exec %q: %v", sql, err)
	}
}

func (e *forecastEnv) createdAt(id uuid.UUID) time.Time {
	e.t.Helper()
	var at time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT created_at FROM messages WHERE id = $1`, id).Scan(&at); err != nil {
		e.t.Fatalf("read created_at: %v", err)
	}
	return at
}

// forecast asks for the fixture's own model.
func (e *forecastEnv) forecast() *psmithv1.CostForecast {
	e.t.Helper()
	return e.forecastFor(e.f.provider.ID, e.f.modelID)
}

func (e *forecastEnv) forecastFor(providerID uuid.UUID, modelID string) *psmithv1.CostForecast {
	e.t.Helper()
	pid := providerID.String()
	return e.call(&psmithv1.GetCostForecastRequest{ConversationId: e.f.conv.ID.String(), ProviderId: &pid, ModelId: &modelID})
}

func (e *forecastEnv) call(req *psmithv1.GetCostForecastRequest) *psmithv1.CostForecast {
	e.t.Helper()
	resp, err := e.svc.GetCostForecast(ctxAsUser(e.f.user), connect.NewRequest(req))
	if err != nil {
		e.t.Fatalf("GetCostForecast: %v", err)
	}
	if resp.Msg.Forecast == nil {
		e.t.Fatal("GetCostForecast returned no forecast message")
	}
	return resp.Msg.Forecast
}

func (e *forecastEnv) setCallSettings(cs *psmithv1.CallSettings) {
	e.t.Helper()
	if _, err := e.svc.UpdateConversation(ctxAsUser(e.f.user), connect.NewRequest(&psmithv1.UpdateConversationRequest{
		Id: e.f.conv.ID.String(), Settings: &psmithv1.ConversationSettings{CallSettings: cs},
	})); err != nil {
		e.t.Fatalf("UpdateConversation: %v", err)
	}
}

func usdNear(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func wantCosts(t *testing.T, fc *psmithv1.CostForecast, warm, cold float64) {
	t.Helper()
	if !fc.Available {
		t.Fatalf("forecast not available: %+v", fc)
	}
	if !usdNear(fc.WarmCostUsd, warm) {
		t.Errorf("warm = %v, want %v", fc.WarmCostUsd, warm)
	}
	if !usdNear(fc.ColdCostUsd, cold) {
		t.Errorf("cold = %v, want %v", fc.ColdCostUsd, cold)
	}
}

func wantNoLiveCache(t *testing.T, fc *psmithv1.CostForecast, reason psmithv1.CostColdReason) {
	t.Helper()
	if fc.CacheExpiresAt != nil {
		t.Errorf("cache_expires_at = %v, want unset", fc.CacheExpiresAt.AsTime())
	}
	if fc.CachedTokens != 0 {
		t.Errorf("cached_tokens = %d, want 0", fc.CachedTokens)
	}
	if fc.ColdReason != reason {
		t.Errorf("cold_reason = %v, want %v", fc.ColdReason, reason)
	}
	if !usdNear(fc.WarmCostUsd, fc.ColdCostUsd) {
		t.Errorf("warm %v != cold %v with no live cache", fc.WarmCostUsd, fc.ColdCostUsd)
	}
}

// The fixture's system message is 16 characters: 4 tokens that sit
// before the reply on the chain and are part of its prompt already.
const (
	warmBig = 150_000*0.5/1e6 + 1_000*6.25/1e6
	coldBig = 151_000 * 6.25 / 1e6
)

func TestGetCostForecast_WarmCache(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	_, reply := e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)

	fc := e.forecast()
	wantCosts(t, fc, warmBig, coldBig)
	if fc.ColdReason != psmithv1.CostColdReason_COST_COLD_REASON_EXPIRED {
		t.Errorf("cold_reason = %v, want EXPIRED", fc.ColdReason)
	}
	if fc.CacheExpiresAt == nil {
		t.Fatal("cache_expires_at unset with a one-minute-old reply")
	}
	if want := e.createdAt(reply).Add(5 * time.Minute); !fc.CacheExpiresAt.AsTime().Equal(want) {
		t.Errorf("cache_expires_at = %v, want reply + 5m = %v", fc.CacheExpiresAt.AsTime(), want)
	}
	if fc.InputTokens != 151_000 || fc.CachedTokens != 150_000 {
		t.Errorf("tokens = %d input / %d cached, want 151000 / 150000", fc.InputTokens, fc.CachedTokens)
	}
	if fc.InputPerMillionTokens != 5 || fc.GetCacheReadPerMillionTokens() != 0.5 || fc.GetCacheWritePerMillionTokens() != 6.25 {
		t.Errorf("rates = %v / %v / %v, want 5 / 0.5 / 6.25", fc.InputPerMillionTokens, fc.CacheReadPerMillionTokens, fc.CacheWritePerMillionTokens)
	}
	// Default preferences: 10% of the $5 input price.
	if !usdNear(fc.ThresholdUsd, 0.5) || fc.ThresholdSource != psmithv1.CostThresholdSource_COST_THRESHOLD_SOURCE_GLOBAL_SHARE || fc.GetSharePercent() != 10 {
		t.Errorf("threshold = %v from %v (share %v), want 0.50 GLOBAL_SHARE 10", fc.ThresholdUsd, fc.ThresholdSource, fc.SharePercent)
	}
}

func TestGetCostForecast_ExpiredCache(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, 6*time.Minute)

	fc := e.forecast()
	wantCosts(t, fc, coldBig, coldBig)
	wantNoLiveCache(t, fc, psmithv1.CostColdReason_COST_COLD_REASON_EXPIRED)
}

// The lifetime runs from when the request was sent. A reply that took
// two minutes to arrive has two minutes less cache left than its own
// timestamp suggests.
func TestGetCostForecast_LifetimeRunsFromRunStart(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	user, reply := e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)

	runID, _ := uuid.NewV7()
	if _, err := e.q.CreateStreamRun(context.Background(), store.CreateStreamRunParams{
		ID: runID, ConversationID: e.f.conv.ID, ContextID: e.f.contextID, ParentMessageID: &user,
		ProviderID: &e.f.provider.ID, ModelID: e.f.modelID, Status: "completed", Purpose: "assistant_response",
	}); err != nil {
		t.Fatalf("CreateStreamRun: %v", err)
	}
	e.exec(`UPDATE stream_runs SET started_at = NOW() - interval '3 minutes', result_message_id = $2 WHERE id = $1`, runID, reply)
	var started time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT started_at FROM stream_runs WHERE id = $1`, runID).Scan(&started); err != nil {
		t.Fatalf("read started_at: %v", err)
	}

	fc := e.forecast()
	if fc.CacheExpiresAt == nil || !fc.CacheExpiresAt.AsTime().Equal(started.Add(5*time.Minute)) {
		t.Errorf("cache_expires_at = %v, want run start + 5m = %v", fc.CacheExpiresAt.AsTime(), started.Add(5*time.Minute))
	}

	// A turn that called tools made several requests. The run's start
	// is the first of them, so the reply's own time stands in.
	e.exec(`UPDATE messages SET tool_calls = '[]'::jsonb WHERE id = $1`, reply)
	fc = e.forecast()
	if want := e.createdAt(reply).Add(5 * time.Minute); fc.CacheExpiresAt == nil || !fc.CacheExpiresAt.AsTime().Equal(want) {
		t.Errorf("tool turn: cache_expires_at = %v, want reply + 5m = %v", fc.CacheExpiresAt.AsTime(), want)
	}

	// An old run start kills the cache even though the reply is fresh.
	e.exec(`UPDATE messages SET tool_calls = NULL WHERE id = $1`, reply)
	e.exec(`UPDATE stream_runs SET started_at = NOW() - interval '6 minutes' WHERE id = $1`, runID)
	wantNoLiveCache(t, e.forecast(), psmithv1.CostColdReason_COST_COLD_REASON_EXPIRED)
}

func TestGetCostForecast_ModelChanged(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
	e.priceModel(e.f.provider.ID, "claude-other", fp(1), fp(0.1), fp(1.25), nil)

	fc := e.forecastFor(e.f.provider.ID, "claude-other")
	// Everything written fresh at the other model's $1.25.
	wantCosts(t, fc, 151_000*1.25/1e6, 151_000*1.25/1e6)
	wantNoLiveCache(t, fc, psmithv1.CostColdReason_COST_COLD_REASON_MODEL_CHANGED)
	if !usdNear(fc.ThresholdUsd, 0.1) {
		t.Errorf("threshold = %v, want 10%% of the other model's $1 = 0.10", fc.ThresholdUsd)
	}

	// Same model id on a different provider is a different model.
	other := e.provider("anthropic", `{"api_key":"x"}`)
	e.priceModel(other.ID, e.f.modelID, fp(5), fp(0.5), fp(6.25), nil)
	wantNoLiveCache(t, e.forecastFor(other.ID, e.f.modelID), psmithv1.CostColdReason_COST_COLD_REASON_MODEL_CHANGED)
}

func TestGetCostForecast_EditBustsCache(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	user, _ := e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
	if e.forecast().CacheExpiresAt == nil {
		t.Fatal("precondition: cache should be live before the edit")
	}

	if _, err := e.svc.EditMessage(ctxAsUser(e.f.user), connect.NewRequest(&psmithv1.EditMessageRequest{
		Id: user.String(), Content: "a different question",
	})); err != nil {
		t.Fatalf("EditMessage: %v", err)
	}
	fc := e.forecast()
	wantCosts(t, fc, coldBig, coldBig)
	wantNoLiveCache(t, fc, psmithv1.CostColdReason_COST_COLD_REASON_UNSPECIFIED)
}

func TestGetCostForecast_DeleteBustsCache(t *testing.T) {
	t.Parallel()
	for _, cascade := range []bool{false, true} {
		cascade := cascade
		t.Run(fmt.Sprintf("cascade=%v", cascade), func(t *testing.T) {
			t.Parallel()
			e := newForecastEnv(t)
			_, first := e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, replyUsage{input: 500, output: 100}, 3*time.Minute)
			secondUser, _ := e.turn(first, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
			if e.forecast().CacheExpiresAt == nil {
				t.Fatal("precondition: cache should be live before the delete")
			}

			// cascade=false removes the first reply from the middle of
			// the chain; cascade=true removes the second turn whole.
			target := first
			if cascade {
				target = secondUser
				e.setLeaf(first)
			}
			if _, err := e.svc.DeleteMessage(ctxAsUser(e.f.user), connect.NewRequest(&psmithv1.DeleteMessageRequest{
				Id: target.String(), Cascade: cascade,
			})); err != nil {
				t.Fatalf("DeleteMessage: %v", err)
			}
			wantNoLiveCache(t, e.forecast(), psmithv1.CostColdReason_COST_COLD_REASON_UNSPECIFIED)
		})
	}
}

// A reply that lands after an edit caches the edited history. The
// stamp must not keep the forecast cold forever.
func TestGetCostForecast_ReplyAfterEditIsWarmAgain(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	_, first := e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, 3*time.Minute)
	e.exec(`UPDATE contexts SET history_edited_at = NOW() - interval '2 minutes' WHERE id = $1`, e.f.contextID)
	wantNoLiveCache(t, e.forecast(), psmithv1.CostColdReason_COST_COLD_REASON_UNSPECIFIED)

	e.turn(first, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
	if fc := e.forecast(); fc.CacheExpiresAt == nil || fc.CachedTokens != 150_000 {
		t.Errorf("after a newer reply: expires=%v cached=%d, want a live cache of 150000", fc.CacheExpiresAt, fc.CachedTokens)
	}
}

// With no reply to go on (a fresh conversation, or a context just
// created by compression) the chain is estimated from its text and
// priced cold.
func TestGetCostForecast_NoReplyEstimatesFromText(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)

	// A new active context holding one 40,001-character summary.
	ctx := context.Background()
	cxid, _ := uuid.NewV7()
	if _, err := e.q.CreateContext(ctx, store.CreateContextParams{
		ID: cxid, ConversationID: e.f.conv.ID, ParentContextID: &e.f.contextID, ContextActivationTime: time.Now().UTC().Add(time.Second),
	}); err != nil {
		t.Fatalf("CreateContext: %v", err)
	}
	mid, _ := uuid.NewV7()
	if _, err := e.q.CreateMessage(ctx, store.CreateMessageParams{
		ID: mid, ContextID: cxid, Role: "context", Content: strings.Repeat("x", 40_001),
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}

	fc := e.forecast()
	// 40,001 characters round up to 10,001 tokens, written at $6.25.
	wantCosts(t, fc, 10_001*6.25/1e6, 10_001*6.25/1e6)
	wantNoLiveCache(t, fc, psmithv1.CostColdReason_COST_COLD_REASON_UNSPECIFIED)
	if fc.InputTokens != 10_001 {
		t.Errorf("input_tokens = %d, want 10001", fc.InputTokens)
	}
}

// Messages after the last reply (a failed turn's question, say) are
// estimated from their text and never served from cache.
func TestGetCostForecast_NewerMessagesPriceUncached(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	_, reply := e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
	uid, _ := uuid.NewV7()
	if _, err := e.q.CreateMessage(context.Background(), store.CreateMessageParams{
		ID: uid, ContextID: e.f.contextID, ParentID: &reply, Role: "user", Content: strings.Repeat("y", 8_000),
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	// A failed reply: on the chain, no usage. Not a basis.
	fid, _ := uuid.NewV7()
	if _, err := e.q.CreateAssistantMessageWithUsage(context.Background(), store.CreateAssistantMessageWithUsageParams{
		ID: fid, ContextID: e.f.contextID, ParentID: &uid, Role: "assistant", Content: "",
		ProviderID: &e.f.provider.ID, ModelID: &e.f.modelID, ErrorPayload: []byte(`{"message":"boom"}`),
	}); err != nil {
		t.Fatalf("CreateAssistantMessageWithUsage: %v", err)
	}
	e.setLeaf(fid)

	fc := e.forecast()
	wantCosts(t, fc, 150_000*0.5/1e6+3_000*6.25/1e6, 153_000*6.25/1e6)
	if fc.InputTokens != 153_000 || fc.CachedTokens != 150_000 {
		t.Errorf("tokens = %d / %d, want 153000 / 150000", fc.InputTokens, fc.CachedTokens)
	}
}

// Only the current branch counts. A sibling reply the user forked away
// from, however recent, is not what the next request extends.
func TestGetCostForecast_FollowsCurrentBranch(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	_, old := e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, replyUsage{input: 10_000, output: 500}, 10*time.Minute)
	e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
	e.setLeaf(old)

	fc := e.forecast()
	wantNoLiveCache(t, fc, psmithv1.CostColdReason_COST_COLD_REASON_EXPIRED)
	if fc.InputTokens != 10_500 {
		t.Errorf("input_tokens = %d, want the old branch's 10500", fc.InputTokens)
	}
}

func TestGetCostForecast_AnthropicCallSettings(t *testing.T) {
	t.Parallel()
	off, on := false, true
	oneHour := psmithv1.CacheTTL_CACHE_TTL_1H

	t.Run("cache off", func(t *testing.T) {
		t.Parallel()
		e := newForecastEnv(t)
		e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
		e.setCallSettings(&psmithv1.CallSettings{Anthropic: &psmithv1.AnthropicExtras{CacheEnabled: &off}})
		fc := e.forecast()
		// Nothing is written, so nothing bills at the write rate.
		wantCosts(t, fc, 151_000*5.0/1e6, 151_000*5.0/1e6)
		wantNoLiveCache(t, fc, psmithv1.CostColdReason_COST_COLD_REASON_UNSPECIFIED)
		if fc.CacheWritePerMillionTokens != nil {
			t.Errorf("cache write rate = %v, want unset", fc.GetCacheWritePerMillionTokens())
		}
	})
	for name, cs := range map[string]*psmithv1.CallSettings{
		"one hour ttl":          {Anthropic: &psmithv1.AnthropicExtras{CacheTtl: &oneHour}},
		"explicit cache toggle": {ExplicitCache: &on},
	} {
		cs := cs
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newForecastEnv(t)
			_, reply := e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, 30*time.Minute)
			e.setCallSettings(cs)
			fc := e.forecast()
			// One-hour writes bill at twice the $5 input price.
			wantCosts(t, fc, 150_000*0.5/1e6+1_000*10.0/1e6, 151_000*10.0/1e6)
			if want := e.createdAt(reply).Add(time.Hour); fc.CacheExpiresAt == nil || !fc.CacheExpiresAt.AsTime().Equal(want) {
				t.Errorf("cache_expires_at = %v, want reply + 1h = %v", fc.CacheExpiresAt.AsTime(), want)
			}
			if fc.GetCacheWritePerMillionTokens() != 10 {
				t.Errorf("cache write rate = %v, want 10", fc.GetCacheWritePerMillionTokens())
			}
		})
	}
}

func TestGetCostForecast_OtherProviders(t *testing.T) {
	t.Parallel()
	noCache := replyUsage{input: 50_000, output: 1_000}
	withCache := replyUsage{input: 10_000, cacheRead: 40_000, output: 1_000}
	short := replyUsage{input: 900, output: 100}
	cases := []struct {
		name     string
		driver   string
		config   string
		usage    replyUsage
		wantLive bool
		reason   psmithv1.CostColdReason
	}{
		{"compatible endpoint, no cache activity", "openai-compatible", `{"api_key":"x","base_url":"https://openrouter.ai/api/v1"}`, noCache, false, psmithv1.CostColdReason_COST_COLD_REASON_UNSPECIFIED},
		{"compatible endpoint, cache activity", "openai-compatible", `{"api_key":"x","base_url":"https://openrouter.ai/api/v1"}`, withCache, true, psmithv1.CostColdReason_COST_COLD_REASON_EXPIRED},
		{"openai itself caches without reporting a write", "openai-compatible", `{"api_key":"x","base_url":"https://api.openai.com/v1"}`, noCache, true, psmithv1.CostColdReason_COST_COLD_REASON_EXPIRED},
		{"openai, prompt under the minimum", "openai-compatible", `{"api_key":"x","base_url":"https://api.openai.com/v1"}`, short, false, psmithv1.CostColdReason_COST_COLD_REASON_UNSPECIFIED},
		{"google implicit, cache activity", "google", `{"api_key":"x"}`, withCache, true, psmithv1.CostColdReason_COST_COLD_REASON_EXPIRED},
		{"google, no cache activity", "google", `{"api_key":"x"}`, noCache, false, psmithv1.CostColdReason_COST_COLD_REASON_UNSPECIFIED},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newForecastEnv(t)
			prov := e.provider(c.driver, c.config)
			// No write price: these providers do not bill writes.
			e.priceModel(prov.ID, "m", fp(2), fp(0.5), nil, nil)
			_, reply := e.turn(e.f.systemMsgID, prov.ID, "m", c.usage, time.Minute)

			fc := e.forecastFor(prov.ID, "m")
			prompt := float64(c.usage.input + c.usage.cacheRead)
			total := prompt + float64(c.usage.output)
			cold := total * 2 / 1e6
			if !c.wantLive {
				wantCosts(t, fc, cold, cold)
				wantNoLiveCache(t, fc, c.reason)
				return
			}
			wantCosts(t, fc, prompt*0.5/1e6+float64(c.usage.output)*2/1e6, cold)
			if want := e.createdAt(reply).Add(5 * time.Minute); fc.CacheExpiresAt == nil || !fc.CacheExpiresAt.AsTime().Equal(want) {
				t.Errorf("cache_expires_at = %v, want reply + 5m = %v", fc.CacheExpiresAt.AsTime(), want)
			}
			if fc.ColdReason != c.reason {
				t.Errorf("cold_reason = %v, want %v", fc.ColdReason, c.reason)
			}
			if fc.CacheWritePerMillionTokens != nil {
				t.Errorf("cache write rate = %v, want unset", fc.GetCacheWritePerMillionTokens())
			}
		})
	}
}

// A Gemini cachedContents resource has its own expiry, set when it was
// created. Requests do not extend it.
func TestGetCostForecast_GoogleExplicitCache(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	prov := e.provider("google", `{"api_key":"x"}`)
	e.priceModel(prov.ID, "gemini", fp(2), fp(0.5), nil, nil)
	e.turn(e.f.systemMsgID, prov.ID, "gemini", replyUsage{input: 50_000, output: 1_000}, 20*time.Minute)
	on := true
	e.setCallSettings(&psmithv1.CallSettings{ExplicitCache: &on})

	expires := time.Now().UTC().Add(25 * time.Minute).Truncate(time.Microsecond)
	if err := e.q.UpsertExplicitCache(context.Background(), store.UpsertExplicitCacheParams{
		ContextID: e.f.contextID, ProviderType: "google", ModelID: "gemini",
		CacheRef: "cachedContents/abc", PrefixMessageCount: 2, PrefixHash: "h", ExpiresAt: expires,
	}); err != nil {
		t.Fatalf("UpsertExplicitCache: %v", err)
	}
	fc := e.forecastFor(prov.ID, "gemini")
	if fc.CacheExpiresAt == nil || !fc.CacheExpiresAt.AsTime().Equal(expires) {
		t.Errorf("cache_expires_at = %v, want the resource's %v", fc.CacheExpiresAt.AsTime(), expires)
	}
	wantCosts(t, fc, 50_000*0.5/1e6+1_000*2.0/1e6, 51_000*2.0/1e6)

	// With the toggle off the resource is not attached, so it is not
	// a cache the next request reads.
	off := false
	e.setCallSettings(&psmithv1.CallSettings{ExplicitCache: &off})
	wantNoLiveCache(t, e.forecastFor(prov.ID, "gemini"), psmithv1.CostColdReason_COST_COLD_REASON_UNSPECIFIED)
}

func TestGetCostForecast_PricingTier(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	e.priceModel(e.f.provider.ID, e.f.modelID, fp(5), fp(0.5), fp(6.25),
		[]byte(`[{"threshold_tokens":150000,"input_per_million":10,"cache_read_per_million":1,"cache_write_per_million":12.5}]`))
	e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)

	fc := e.forecast()
	// 151,000 tokens cross the 150,000 step: the whole request prices
	// at the tier.
	wantCosts(t, fc, 150_000*1.0/1e6+1_000*12.5/1e6, 151_000*12.5/1e6)
	if fc.InputPerMillionTokens != 10 || fc.GetCacheReadPerMillionTokens() != 1 || fc.GetCacheWritePerMillionTokens() != 12.5 {
		t.Errorf("rates = %v / %v / %v, want the tier's 10 / 1 / 12.5", fc.InputPerMillionTokens, fc.CacheReadPerMillionTokens, fc.CacheWritePerMillionTokens)
	}
	// The share threshold stays on the flat price.
	if !usdNear(fc.ThresholdUsd, 0.5) {
		t.Errorf("threshold = %v, want 0.50 from the flat $5", fc.ThresholdUsd)
	}
}

func TestGetCostForecast_ThresholdSources(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
	ctx := context.Background()

	upsert := func(mode string, pct, usd float64) {
		t.Helper()
		if _, err := e.q.UpsertUserPreferences(ctx, store.UpsertUserPreferencesParams{
			UserID: e.f.user.ID, CostWarningMode: mode, CostWarningSharePercent: pct, CostWarningFixedUsd: usd,
		}); err != nil {
			t.Fatalf("UpsertUserPreferences: %v", err)
		}
	}
	check := func(what string, wantUSD float64, wantSource psmithv1.CostThresholdSource, wantShare *float64) {
		t.Helper()
		fc := e.forecast()
		if !fc.Available || !usdNear(fc.ThresholdUsd, wantUSD) || fc.ThresholdSource != wantSource {
			t.Errorf("%s: threshold = %v from %v (available %v), want %v from %v", what, fc.ThresholdUsd, fc.ThresholdSource, fc.Available, wantUSD, wantSource)
		}
		if (fc.SharePercent == nil) != (wantShare == nil) || (wantShare != nil && fc.GetSharePercent() != *wantShare) {
			t.Errorf("%s: share_percent = %v, want %v", what, fc.SharePercent, wantShare)
		}
	}

	upsert("share", 20, 3)
	check("share 20%", 1.0, psmithv1.CostThresholdSource_COST_THRESHOLD_SOURCE_GLOBAL_SHARE, fp(20))

	upsert("fixed", 20, 3)
	check("fixed $3", 3, psmithv1.CostThresholdSource_COST_THRESHOLD_SOURCE_GLOBAL_FIXED, nil)

	if _, err := e.q.SetUserModelCostWarning(ctx, store.SetUserModelCostWarningParams{
		UserModelProviderID: e.f.provider.ID, ModelID: e.f.modelID, CostWarningUsd: fp(0.07),
	}); err != nil {
		t.Fatalf("SetUserModelCostWarning: %v", err)
	}
	check("model override over fixed", 0.07, psmithv1.CostThresholdSource_COST_THRESHOLD_SOURCE_MODEL, nil)
	upsert("share", 20, 3)
	check("model override over share", 0.07, psmithv1.CostThresholdSource_COST_THRESHOLD_SOURCE_MODEL, nil)

	if _, err := e.q.SetUserModelCostWarning(ctx, store.SetUserModelCostWarningParams{
		UserModelProviderID: e.f.provider.ID, ModelID: e.f.modelID,
	}); err != nil {
		t.Fatalf("clear override: %v", err)
	}
	check("override cleared", 1.0, psmithv1.CostThresholdSource_COST_THRESHOLD_SOURCE_GLOBAL_SHARE, fp(20))
}

func TestGetCostForecast_Unavailable(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)

	empty := func(what string, fc *psmithv1.CostForecast) {
		t.Helper()
		if fc.Available || fc.ThresholdUsd != 0 || fc.WarmCostUsd != 0 || fc.ColdCostUsd != 0 || fc.CacheExpiresAt != nil || fc.InputTokens != 0 {
			t.Errorf("%s: want an empty unavailable forecast, got %+v", what, fc)
		}
	}
	empty("model with no row", e.forecastFor(e.f.provider.ID, "never-enabled"))

	e.priceModel(e.f.provider.ID, "unpriced", nil, nil, nil, nil)
	empty("model with no input price", e.forecastFor(e.f.provider.ID, "unpriced"))

	// A model override is a threshold, but there is still no price to
	// multiply by.
	if _, err := e.q.SetUserModelCostWarning(context.Background(), store.SetUserModelCostWarningParams{
		UserModelProviderID: e.f.provider.ID, ModelID: "unpriced", CostWarningUsd: fp(1),
	}); err != nil {
		t.Fatalf("SetUserModelCostWarning: %v", err)
	}
	empty("override without a price", e.forecastFor(e.f.provider.ID, "unpriced"))
}

// With no model named, the forecast is for the model a plain send
// would use.
func TestGetCostForecast_DefaultTarget(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
	req := &psmithv1.GetCostForecastRequest{ConversationId: e.f.conv.ID.String()}

	// Neither the conversation nor the profile names a model: the last
	// reply's model stands in, so nothing changed.
	fc := e.call(req)
	wantCosts(t, fc, warmBig, coldBig)
	if fc.ColdReason != psmithv1.CostColdReason_COST_COLD_REASON_EXPIRED {
		t.Errorf("cold_reason = %v, want EXPIRED", fc.ColdReason)
	}

	// A conversation default that differs from the last reply's model
	// is what the next send uses.
	e.priceModel(e.f.provider.ID, "claude-other", fp(1), nil, nil, nil)
	pid, mid := e.f.provider.ID.String(), "claude-other"
	if _, err := e.svc.UpdateConversation(ctxAsUser(e.f.user), connect.NewRequest(&psmithv1.UpdateConversationRequest{
		Id: e.f.conv.ID.String(), Settings: &psmithv1.ConversationSettings{DefaultProviderId: &pid, DefaultModelId: &mid},
	})); err != nil {
		t.Fatalf("UpdateConversation: %v", err)
	}
	fc = e.call(req)
	wantCosts(t, fc, 151_000*1.0/1e6, 151_000*1.0/1e6)
	wantNoLiveCache(t, fc, psmithv1.CostColdReason_COST_COLD_REASON_MODEL_CHANGED)
}

func TestGetCostForecast_NothingResolves(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	// No reply, no conversation default, no profile default.
	fc := e.call(&psmithv1.GetCostForecastRequest{ConversationId: e.f.conv.ID.String()})
	if fc.Available {
		t.Errorf("forecast available with no model to price: %+v", fc)
	}
}

func TestGetCostForecast_Rejections(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	e.turn(e.f.systemMsgID, e.f.provider.ID, e.f.modelID, bigReply, time.Minute)
	conv, pid, mid := e.f.conv.ID.String(), e.f.provider.ID.String(), e.f.modelID
	empty, garbage := "", "nope"

	stranger := mustCreateUser(t, e.q, "stranger-"+uuid.NewString())
	strangerProv, err := e.q.CreateUserModelProvider(context.Background(), store.CreateUserModelProviderParams{
		ID: uuid.New(), UserID: stranger.ID, Type: "anthropic", Label: "theirs", ConfigEncrypted: []byte(`{"api_key":"x"}`),
	})
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	theirs := strangerProv.ID.String()
	missing := uuid.NewString()

	cases := []struct {
		name string
		ctx  context.Context
		req  *psmithv1.GetCostForecastRequest
		want connect.Code
	}{
		{"bad conversation id", ctxAsUser(e.f.user), &psmithv1.GetCostForecastRequest{ConversationId: "nope"}, connect.CodeInvalidArgument},
		{"unknown conversation", ctxAsUser(e.f.user), &psmithv1.GetCostForecastRequest{ConversationId: uuid.NewString()}, connect.CodeNotFound},
		{"someone else's conversation", ctxAs(stranger), &psmithv1.GetCostForecastRequest{ConversationId: conv}, connect.CodeNotFound},
		{"provider without model", ctxAsUser(e.f.user), &psmithv1.GetCostForecastRequest{ConversationId: conv, ProviderId: &pid}, connect.CodeInvalidArgument},
		{"model without provider", ctxAsUser(e.f.user), &psmithv1.GetCostForecastRequest{ConversationId: conv, ModelId: &mid}, connect.CodeInvalidArgument},
		{"empty model id", ctxAsUser(e.f.user), &psmithv1.GetCostForecastRequest{ConversationId: conv, ProviderId: &pid, ModelId: &empty}, connect.CodeInvalidArgument},
		{"bad provider id", ctxAsUser(e.f.user), &psmithv1.GetCostForecastRequest{ConversationId: conv, ProviderId: &garbage, ModelId: &mid}, connect.CodeInvalidArgument},
		{"unknown provider", ctxAsUser(e.f.user), &psmithv1.GetCostForecastRequest{ConversationId: conv, ProviderId: &missing, ModelId: &mid}, connect.CodeInvalidArgument},
		{"someone else's provider", ctxAsUser(e.f.user), &psmithv1.GetCostForecastRequest{ConversationId: conv, ProviderId: &theirs, ModelId: &mid}, connect.CodeInvalidArgument},
	}
	for _, c := range cases {
		if _, err := e.svc.GetCostForecast(c.ctx, connect.NewRequest(c.req)); connect.CodeOf(err) != c.want {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}
