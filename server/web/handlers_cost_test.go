package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/conversations"
	"github.com/jdpedrie/psmith/server/costforecast"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/modelmeta/modelmetatest"
	"github.com/jdpedrie/psmith/server/modelproviders"
	"github.com/jdpedrie/psmith/server/preferencessvc"
	"github.com/jdpedrie/psmith/server/profiles"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
	"github.com/jdpedrie/psmith/server/testutil"
)

// --- pure ---

func TestContextMeter(t *testing.T) {
	// PsmithKit's ContextMeter cases.
	cases := []struct {
		tokens, warn int64
		fill         float64
		state        string
	}{
		{0, 100_000, 0, ""},
		{50_000, 100_000, 0.5, ""},
		{89_999, 100_000, 0.89999, ""},
		{90_000, 100_000, 0.9, "near"},
		{99_999, 100_000, 0.99999, "near"},
		{100_000, 100_000, 1, "over"},
		{250_000, 100_000, 1, "over"},
		{250_000, 0, 0, ""},
		{250_000, -1, 0, ""},
	}
	for _, c := range cases {
		fill, state := contextMeter(c.tokens, c.warn)
		if fill != c.fill || state != c.state {
			t.Errorf("contextMeter(%d, %d) = %v, %q; want %v, %q", c.tokens, c.warn, fill, state, c.fill, c.state)
		}
	}
}

func TestGaugeLabelAndRing(t *testing.T) {
	for _, c := range []struct {
		g    gaugeVM
		want string
	}{
		{fxGauge(40_000, 100_000), "Context 40 thousand tokens, 40% of your warning level. Open context details"},
		{fxGauge(93_400, 100_000), "Context 93 thousand tokens, 93% of your warning level. Open context details"},
		{fxGauge(99_999, 100_000), "Context 99 thousand tokens, 99% of your warning level. Open context details"},
		{fxGauge(150_000, 100_000), "Context 150 thousand tokens, past your warning level. Open context details"},
		{fxGauge(1_200_000, 0), "Context 1.2 million tokens. Open context details"},
		{fxGauge(812, 0), "Context 812 tokens. Open context details"},
	} {
		if got := gaugeLabel(c.g); got != c.want {
			t.Errorf("gaugeLabel(%d of %d) = %q, want %q", c.g.Tokens, c.g.Warn, got, c.want)
		}
	}
	for fill, want := range map[float64]string{0.4: "16.59 41.47", 0.9: "37.32 41.47"} {
		if got := ringDash(fill); got != want {
			t.Errorf("ringDash(%v) = %q, want %q", fill, got, want)
		}
	}
}

// headOf renders the header for a gauge.
func headOf(t *testing.T, g gaugeVM) string {
	t.Helper()
	var b strings.Builder
	c := fxConv()
	c.Gauge = g
	if err := convHead(c).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

var gaugeTag = regexp.MustCompile(`(?s)<a class="gauge[^"]*".*?</a>`)

// gaugeClass is the gauge link's class list, as written less padding.
func gaugeClass(tag string) string {
	m := regexp.MustCompile(`^<a class="([^"]*)"`).FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

func TestHeaderRingStates(t *testing.T) {
	for _, c := range []struct {
		name          string
		g             gaugeVM
		class         string
		wants, wantNo []string
	}{
		{"40%", fxGauge(40_000, 100_000), "gauge",
			[]string{`stroke-dasharray="16.59 41.47"`, `stroke-linecap="round"`, "40k", `href="/c/c-scroll?tab=context"`}, nil},
		{"90%", fxGauge(90_000, 100_000), "gauge near",
			[]string{`stroke-dasharray="37.32 41.47"`, "90k"}, nil},
		{"100%", fxGauge(100_000, 100_000), "gauge over",
			[]string{`<circle class="ring-fill" cx="8" cy="8" r="6.6" stroke-width="2.2"></circle>`, "100k"}, []string{"stroke-dasharray"}},
		{"250%", fxGauge(250_000, 100_000), "gauge over",
			[]string{`<circle class="ring-fill" cx="8" cy="8" r="6.6" stroke-width="2.2"></circle>`}, []string{"stroke-dasharray"}},
		{"no level", fxGauge(250_000, 0), "gauge",
			[]string{`class="ring-track"`}, []string{"ring-fill"}},
	} {
		tag := gaugeTag.FindString(headOf(t, c.g))
		if got := gaugeClass(tag); got != c.class {
			t.Errorf("%s: class = %q, want %q in %s", c.name, got, c.class, tag)
		}
		for _, w := range c.wants {
			if !strings.Contains(tag, w) {
				t.Errorf("%s: missing %q in %s", c.name, w, tag)
			}
		}
		for _, w := range c.wantNo {
			if strings.Contains(tag, w) {
				t.Errorf("%s: unexpected %q in %s", c.name, w, tag)
			}
		}
	}
}

func fptr(v float64) *float64 { return &v }

// fcWarmable is the standard forecast: a 151,000-token prompt, 150,000 of it
// cached, at $5 input, $0.50 read and $6.25 write, against a $0.50 level.
func fcWarmable(expires *time.Time, reason costforecast.ColdReason) costforecast.Forecast {
	f := costforecast.Forecast{
		Available: true, Threshold: costforecast.Threshold{USD: 0.5, Source: costforecast.SourceGlobalShare, SharePercent: 10},
		WarmCostUSD: 0.94375, ColdCostUSD: 0.94375, ColdReason: reason,
		InputTokens: 151_000, InputPerMillion: 5, CacheReadPerMillion: fptr(0.5), CacheWritePerMillion: fptr(6.25),
	}
	if expires != nil {
		f.CacheExpiresAt, f.CachedTokens, f.WarmCostUSD = expires, 150_000, 0.08125
	}
	return f
}

func TestCostLabelFrom(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	later := now.Add(4 * time.Minute)
	coldText := costTextVM{Full: "Cache expired · about $0.94", Short: "about $0.94",
		Title: "151,000 input tokens at $6.25 per million (cache write). Warning level $0.50.", Aria: "Cache expired, about $0.94 to send"}

	// Warm and under the level: nothing now, the cold wording at expiry.
	l := costLabelFrom(fcWarmable(&later, costforecast.ColdReasonExpired), now)
	if l.Show || l.Now != (costTextVM{}) || l.ExpiresMs != later.UnixMilli() || l.Cold != coldText {
		t.Errorf("warm: %+v", l)
	}
	// Already cold: the label, and nothing left to change.
	l = costLabelFrom(fcWarmable(nil, costforecast.ColdReasonExpired), now)
	if !l.Show || l.Now != coldText || l.ExpiresMs != 0 || l.Cold != (costTextVM{}) {
		t.Errorf("cold: %+v", l)
	}
	// At the expiry instant the cold cost applies.
	l = costLabelFrom(fcWarmable(&later, costforecast.ColdReasonExpired), later)
	if !l.Show || l.Now != coldText || l.ExpiresMs != 0 {
		t.Errorf("at expiry: %+v", l)
	}
	// A model switch has no cache to wait for.
	l = costLabelFrom(fcWarmable(nil, costforecast.ColdReasonModelChanged), now)
	if !l.Show || l.Now.Full != "Model changed · about $0.94" || l.Now.Aria != "Model changed, about $0.94 to send" || l.Now.Title != coldText.Title {
		t.Errorf("model changed: %+v", l)
	}
	// Warm and still over: no reason, the warm arithmetic, then the cold form.
	big := fcWarmable(&later, costforecast.ColdReasonExpired)
	big.Threshold.USD = 0.05
	l = costLabelFrom(big, now)
	wantTitle := "150,000 cached tokens at $0.50 per million and 1,000 new at $6.25. Warning level $0.05."
	if !l.Show || l.Now.Full != "About $0.08 to send" || l.Now.Short != "about $0.08" || l.Now.Title != wantTitle || l.Cold.Full != "Cache expired · about $0.94" {
		t.Errorf("warm and over: %+v", l)
	}
	// Cold and under the level: nothing, now or later.
	under := fcWarmable(&later, costforecast.ColdReasonExpired)
	under.Threshold.USD = 2
	l = costLabelFrom(under, now)
	if l.Show || l.ExpiresMs != later.UnixMilli() || l.Cold != (costTextVM{}) {
		t.Errorf("under: %+v", l)
	}
	// Exactly the level is not over it.
	edge := fcWarmable(nil, costforecast.ColdReasonExpired)
	edge.Threshold.USD = edge.ColdCostUSD
	if l = costLabelFrom(edge, now); l.Show {
		t.Errorf("equal to the level shows: %+v", l)
	}
	if l = costLabelFrom(costforecast.Forecast{}, now); l.Show || l.ExpiresMs != 0 {
		t.Errorf("unavailable: %+v", l)
	}
}

func TestParseCostValues(t *testing.T) {
	for raw, want := range map[string]float64{"10": 10, "10%": 10, " 2.5 % ": 2.5, "1000": 1000, "1,000%": 1000} {
		if got, err := parseCostShare(raw); err != nil || got != want {
			t.Errorf("parseCostShare(%q) = %v, %v; want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "0", "-1", "1000.01", "ten", "NaN", "%"} {
		if _, err := parseCostShare(raw); err == nil {
			t.Errorf("parseCostShare(%q) accepted", raw)
		}
	}
	for raw, want := range map[string]float64{"0.50": 0.5, "$0.50": 0.5, " $ 1,250 ": 1250, "0.001": 0.001} {
		if got, err := parseCostAmount(raw); err != nil || got != want {
			t.Errorf("parseCostAmount(%q) = %v, %v; want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "0", "$0", "-0.5", "cheap", "Inf", "NaN"} {
		if _, err := parseCostAmount(raw); err == nil {
			t.Errorf("parseCostAmount(%q) accepted", raw)
		}
	}
}

func TestModelCostAndCostRow(t *testing.T) {
	share := costforecast.DefaultThresholdSettings()
	fixed := costforecast.ThresholdSettings{Mode: costforecast.ModeFixed, SharePercent: 10, FixedUSD: 0.75}
	priced := &psmithv1.UserModel{ModelId: "m/1", Pricing: &psmithv1.ModelPricing{InputPerMillionTokens: fptr(1)}}

	if got, want := modelCost(priced, share), (modelCostVM{Global: "$0.10", Source: "10% of input price", Was: "Use global ($0.10)"}); got != want {
		t.Errorf("share: %+v", got)
	}
	if got, want := modelCost(priced, fixed), (modelCostVM{Global: "$0.75", Source: "fixed amount", Was: "Use global ($0.75)"}); got != want {
		t.Errorf("fixed: %+v", got)
	}
	if got, want := modelCost(&psmithv1.UserModel{}, share), (modelCostVM{Source: "10% of input price", Was: "Use global"}); got != want {
		t.Errorf("no price: %+v", got)
	}
	own := &psmithv1.UserModel{ModelId: "m/1", Pricing: priced.Pricing, CostWarningUsd: fptr(0.05)}
	if got, want := modelCost(own, share), (modelCostVM{Custom: true, Amount: "$0.05", Global: "$0.10", Source: "10% of input price", Was: "$0.05"}); got != want {
		t.Errorf("custom: %+v", got)
	}

	entry := func(m *psmithv1.UserModel) *psmithv1.UserModelEntry {
		return &psmithv1.UserModelEntry{Provider: &psmithv1.UserModelProvider{Id: "prov"}, Model: m}
	}
	if got, want := *costRow(entry(priced), share), (costRowVM{Figure: "$0.10", Source: "10% of input price", ModelURL: "/settings/providers/prov/models/m/1"}); got != want {
		t.Errorf("row share: %+v", got)
	}
	if got := *costRow(entry(priced), fixed); got.Figure != "$0.75" || got.Source != "fixed amount" {
		t.Errorf("row fixed: %+v", got)
	}
	if got := *costRow(entry(own), fixed); got.Figure != "$0.05" || got.Source != "set for this model" {
		t.Errorf("row model: %+v", got)
	}
	if got := *costRow(entry(&psmithv1.UserModel{ModelId: "free"}), share); got.Figure != "None" || got.Source != "this model has no input price" {
		t.Errorf("row unpriced: %+v", got)
	}
}

// --- handlers ---

// costFx is a conversation whose model prices at $5 input, $0.50 cache read
// and $6.25 cache write, with preferences and models wired, plus the raw pool:
// the forecast is about elapsed time, and tests move rows into the past.
type costFx struct {
	t      *testing.T
	pool   *pgxpool.Pool
	h      *Handler
	q      *store.Queries
	fx     sendFixture
	ctx    context.Context
	ctxID  uuid.UUID
	convID string
	leaf   uuid.UUID
}

func newCostFx(t *testing.T) *costFx {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	cat := modelmetatest.Offline()
	sup := stream.New(q, slog.Default())
	convos := conversations.NewService(q, pool, cat, sup, crypto.Nop{}, nil, slog.Default())
	h := New(Deps{Queries: q, Auth: auth.NewService(q), Conversations: convos,
		Models:   modelproviders.NewService(q, cat, crypto.Nop{}, slog.Default()),
		Profiles: profiles.NewService(q, pool, crypto.Nop{}), Preferences: preferencessvc.NewService(q),
		Supervisor: sup, Logger: slog.Default()})
	fx := seedSendable(t, q, "http://127.0.0.1:1")
	ctx := auth.ContextWithUser(context.Background(), auth.User{ID: fx.userID, Username: "u"})
	f := &costFx{t: t, pool: pool, h: h, q: q, fx: fx, ctx: ctx, convID: fx.convID.String()}
	f.priceModel(fx.modelID, "Claude Fake", 5)
	pid, mid := fx.providerID.String(), fx.modelID
	if _, err := convos.UpdateConversation(ctx, connect.NewRequest(&psmithv1.UpdateConversationRequest{
		Id: f.convID, Settings: &psmithv1.ConversationSettings{DefaultProviderId: &pid, DefaultModelId: &mid},
	})); err != nil {
		t.Fatalf("UpdateConversation: %v", err)
	}
	f.ctxID = activeContextID(t, convos, ctx, f.convID)
	return f
}

// priceModel gives the provider a model at `input` per million, with cache
// read at a tenth of it and cache write at 1.25 times it.
func (f *costFx) priceModel(modelID, name string, input float64) {
	f.t.Helper()
	read, write, out := input/10, input*1.25, input*5
	if _, err := f.q.UpsertUserModel(context.Background(), store.UpsertUserModelParams{
		UserModelProviderID: f.fx.providerID, ModelID: modelID, DisplayName: name,
		InputPricePerMillion: &input, OutputPricePerMillion: &out, CacheReadPerMillion: &read, CacheWritePerMillion: &write,
		MetadataSource: "manual", MetadataSnapshotAt: time.Now().UTC(),
	}); err != nil {
		f.t.Fatalf("UpsertUserModel: %v", err)
	}
}

func (f *costFx) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("exec %q: %v", sql, err)
	}
}

// turn appends a question and a reply that read 140,000 tokens from the
// cache, wrote 8,000 and took 2,000 fresh (a 150,000-token prompt) and
// produced 1,000, dated `age` ago. The next prompt is 151,000 tokens: cold
// that is $0.94375, warm $0.08125.
func (f *costFx) turn(age time.Duration) {
	f.t.Helper()
	ctx := context.Background()
	var parent *uuid.UUID
	if leaf, err := f.q.GetContextLeafMessage(ctx, f.ctxID); err == nil {
		parent = &leaf.ID
	}
	uid, _ := uuid.NewV7()
	if _, err := f.q.CreateMessage(ctx, store.CreateMessageParams{ID: uid, ContextID: f.ctxID, ParentID: parent, Role: "user", Content: "question"}); err != nil {
		f.t.Fatalf("CreateMessage: %v", err)
	}
	aid, _ := uuid.NewV7()
	i32 := func(v int32) *int32 { return &v }
	if _, err := f.q.CreateAssistantMessageWithUsage(ctx, store.CreateAssistantMessageWithUsageParams{
		ID: aid, ContextID: f.ctxID, ParentID: &uid, Role: "assistant", Content: "answer",
		ProviderID: &f.fx.providerID, ModelID: &f.fx.modelID,
		InputTokens: i32(2_000), OutputTokens: i32(1_000), CacheReadTokens: i32(140_000), CacheWriteTokens: i32(8_000),
	}); err != nil {
		f.t.Fatalf("CreateAssistantMessageWithUsage: %v", err)
	}
	f.exec(`UPDATE messages SET created_at = NOW() - $2::interval WHERE id IN ($1, $3)`, aid, age.String(), uid)
	if _, err := f.q.UpdateContextCurrentLeaf(ctx, store.UpdateContextCurrentLeafParams{ID: f.ctxID, CurrentLeafMessageID: &aid}); err != nil {
		f.t.Fatalf("UpdateContextCurrentLeaf: %v", err)
	}
	f.leaf = aid
}

func (f *costFx) prefs(req *psmithv1.UpdatePreferencesRequest) {
	f.t.Helper()
	if _, err := f.h.prefs.UpdatePreferences(f.ctx, connect.NewRequest(req)); err != nil {
		f.t.Fatalf("UpdatePreferences: %v", err)
	}
}

func (f *costFx) get(fn http.HandlerFunc, path string, pv map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest("GET", path, nil).WithContext(f.ctx)
	req.SetPathValue("id", f.convID)
	for k, v := range pv {
		req.SetPathValue(k, v)
	}
	return do(fn, req)
}

func (f *costFx) post(fn http.HandlerFunc, path string, form url.Values, pv map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode())).WithContext(f.ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", f.convID)
	for k, v := range pv {
		req.SetPathValue(k, v)
	}
	return do(fn, req)
}

var costLabelTag = regexp.MustCompile(`(?s)<span id="cost-label".*?</span></span>`)

// labelOf pulls the cost label out of a page; "" when the page has none.
func labelOf(body string) string { return costLabelTag.FindString(body) }

const coldTitle = `title="151,000 input tokens at $6.25 per million (cache write). Warning level $0.50."`

func TestCostLabel_PageStates(t *testing.T) {
	t.Parallel()
	f := newCostFx(t)
	page := func() string {
		rec := f.get(f.h.handleConversation, "/c/"+f.convID, nil)
		if rec.Code != 200 {
			t.Fatalf("page: %d", rec.Code)
		}
		return rec.Body.String()
	}

	// Nothing sent yet: a few system-prompt tokens cost nothing worth a
	// label, and no cache will expire.
	if l := labelOf(page()); !strings.Contains(l, ` hidden`) || strings.Contains(l, "data-expires") || strings.Contains(l, "about") {
		t.Errorf("empty conversation label = %q", l)
	}

	// A fresh reply: the cache is warm, nothing shows, and the page carries
	// when it expires and what the label will say then.
	f.turn(0)
	l := labelOf(page())
	if !strings.Contains(l, ` hidden`) {
		t.Errorf("warm label should be hidden: %s", l)
	}
	for _, w := range []string{`data-cold-full="Cache expired · about $0.94"`, `data-cold-short="about $0.94"`, `data-cold-aria="Cache expired, about $0.94 to send"`,
		`data-cold-title="151,000 input tokens at $6.25 per million (cache write). Warning level $0.50."`,
		`data-refresh="/c/` + f.convID + `/partials/cost?model=`} {
		if !strings.Contains(l, w) {
			t.Errorf("warm label missing %q in %s", w, l)
		}
	}
	m := regexp.MustCompile(`data-expires="(\d+)"`).FindStringSubmatch(l)
	if m == nil {
		t.Fatalf("warm label has no data-expires: %s", l)
	}
	ms, _ := strconv.ParseInt(m[1], 10, 64)
	if left := time.Until(time.UnixMilli(ms)); left < 4*time.Minute || left > 5*time.Minute+time.Second {
		t.Errorf("expiry is %s away, want about 5 minutes", left)
	}
	if strings.Contains(l, `role="status" title="151`) {
		t.Errorf("warm label already shows the cold text: %s", l)
	}

	// Past the cache lifetime: the label, both widths' forms, no timer.
	f.exec(`UPDATE messages SET created_at = NOW() - interval '400 seconds' WHERE context_id = $1`, f.ctxID)
	l = labelOf(page())
	for _, w := range []string{`<span class="cl-full" role="status" ` + coldTitle + `>Cache expired · about $0.94</span>`,
		`<span class="cl-short" role="status" aria-label="Cache expired, about $0.94 to send" title="Cache expired, about $0.94 to send">about $0.94</span>`} {
		if !strings.Contains(l, w) {
			t.Errorf("cold label missing %q in %s", w, l)
		}
	}
	if strings.Contains(l, " hidden") || strings.Contains(l, "data-expires") {
		t.Errorf("cold label hidden or still timed: %s", l)
	}
	// The label sits between the hint and the buttons.
	body := page()
	hint, lab, stop := strings.Index(body, `<span class="hint">`), strings.Index(body, `id="cost-label"`), strings.Index(body, `class="stop-btn"`)
	if !(hint >= 0 && hint < lab && lab < stop) {
		t.Errorf("label out of place: hint %d, label %d, stop %d", hint, lab, stop)
	}
	// No context-size warning text in the conversation.
	for _, banned := range []string{"past your warning level<", "nearly full", "Context is large", "context warning"} {
		if strings.Contains(strings.ToLower(body), strings.ToLower(banned)) {
			t.Errorf("page carries %q", banned)
		}
	}

	// A raised level silences it.
	f.prefs(&psmithv1.UpdatePreferencesRequest{CostWarningMode: psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED.Enum(), CostWarningFixedUsd: fptr(2)})
	if l := labelOf(page()); !strings.Contains(l, " hidden") || strings.Contains(l, "about") {
		t.Errorf("label under a $2 level = %s", l)
	}
	// A fixed level under the cost brings it back with that level in the tooltip.
	f.prefs(&psmithv1.UpdatePreferencesRequest{CostWarningFixedUsd: fptr(0.9)})
	if l := labelOf(page()); !strings.Contains(l, "Cache expired · about $0.94") || !strings.Contains(l, "Warning level $0.90.") {
		t.Errorf("label over a $0.90 level = %s", l)
	}

	// While a reply streams nothing shows, but the element stays for the
	// refresh that follows the reply.
	rec := f.get(f.h.handleConversation, "/c/"+f.convID+"?run="+uuid.NewString(), nil)
	if l := labelOf(rec.Body.String()); !strings.Contains(l, " hidden") || strings.Contains(l, "about") || !strings.Contains(l, "data-refresh=") {
		t.Errorf("label while streaming = %q", l)
	}
}

func TestCostLabel_ModelChangeAndEdits(t *testing.T) {
	t.Parallel()
	f := newCostFx(t)
	f.priceModel("claude-other", "Claude Other", 5)
	f.turn(0)
	partial := func(model string) string {
		t.Helper()
		rec := f.get(f.h.handleCostPartial, "/c/"+f.convID+"/partials/cost?model="+url.QueryEscape(model), nil)
		if rec.Code != 200 {
			t.Fatalf("partial: %d %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	same := modelValue(f.fx.providerID.String(), f.fx.modelID)
	other := modelValue(f.fx.providerID.String(), "claude-other")

	// The reply's own model, warm: hidden, timed.
	if l := partial(same); !strings.Contains(l, " hidden") || !strings.Contains(l, "data-expires=") {
		t.Errorf("same model = %s", l)
	}
	// Another model has no cache for this conversation, however fresh.
	l := partial(other)
	if !strings.Contains(l, `>Model changed · about $0.94</span>`) || !strings.Contains(l, `aria-label="Model changed, about $0.94 to send"`) ||
		strings.Contains(l, "data-expires") || !strings.Contains(l, `data-refresh="/c/`+f.convID+`/partials/cost?model=`+url.QueryEscape(other)+`"`) {
		t.Errorf("other model = %s", l)
	}
	// No model named resolves the conversation's own.
	if l := partial(""); !strings.Contains(l, " hidden") || !strings.Contains(l, "data-expires=") {
		t.Errorf("default model = %s", l)
	}

	// Picking the other model in the picker lands on a page whose composer
	// says so.
	rec := f.post(f.h.handleSetModel, "/c/"+f.convID+"/model", url.Values{"model": {other}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("set model: %d", rec.Code)
	}
	if l := labelOf(f.get(f.h.handleConversation, "/c/"+f.convID, nil).Body.String()); !strings.Contains(l, ">Model changed · about $0.94</span>") {
		t.Errorf("page after model change = %s", l)
	}
	f.post(f.h.handleSetModel, "/c/"+f.convID+"/model", url.Values{"model": {same}}, nil)

	// An edit breaks the cached prefix: cold with nothing to blame.
	rec = f.post(f.h.handleEditSave, "/c/"+f.convID+"/message/"+f.leaf.String()+"/edit", url.Values{"content": {"a different answer"}}, map[string]string{"mid": f.leaf.String()})
	if rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Fatalf("edit: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	l = partial(same)
	if !strings.Contains(l, `>About $0.94 to send</span>`) || !strings.Contains(l, `aria-label="About $0.94 to send"`) || strings.Contains(l, "data-expires") {
		t.Errorf("after edit = %s", l)
	}

	// Deleting the only reply leaves nothing worth a label.
	rec = f.post(f.h.handleMessageDelete, "/c/"+f.convID+"/message/"+f.leaf.String()+"/delete", url.Values{}, map[string]string{"mid": f.leaf.String()})
	if rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Fatalf("delete: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if l := partial(same); !strings.Contains(l, " hidden") || strings.Contains(l, "about") {
		t.Errorf("after delete = %s", l)
	}

	// Someone else's conversation is not found.
	otherUser := auth.ContextWithUser(context.Background(), auth.User{ID: uuid.New(), Username: "x"})
	req := httptest.NewRequest("GET", "/c/"+f.convID+"/partials/cost", nil).WithContext(otherUser)
	req.SetPathValue("id", f.convID)
	if rec := do(f.h.handleCostPartial, req); rec.Code != http.StatusNotFound {
		t.Errorf("foreign conversation: %d", rec.Code)
	}
}

// The transcript, header and row partials never draw the composer, so they
// skip the forecast; everything that does draw it computes one.
func TestRendersComposer(t *testing.T) {
	for path, want := range map[string]bool{
		"/c/x": true, "/c/x/model": true, "/c/x/compact": true, "/c/x/elicit/e": true,
		"/c/x/partials/messages": false, "/c/x/partials/inspector": false, "/c/x/head": false, "/c/x/message/m": false, "/c/x/message/m/edit": false,
	} {
		if got := rendersComposer(httptest.NewRequest("GET", path, nil)); got != want {
			t.Errorf("rendersComposer(%s) = %v", path, got)
		}
	}
}

func TestHeaderRing_FollowsWarningLevel(t *testing.T) {
	t.Parallel()
	f := newCostFx(t)
	f.turn(0) // 2,000 in + 1,000 out: the context reads 3,000 tokens
	for _, c := range []struct {
		warn  int32
		class string
		label string
		ring  string
	}{
		{7_500, "gauge", "Context 3 thousand tokens, 40% of your warning level. Open context details", `stroke-dasharray="16.59 41.47"`},
		{3_333, "gauge near", "Context 3 thousand tokens, 90% of your warning level. Open context details", `stroke-dasharray="37.33 41.47"`},
		{3_000, "gauge over", "Context 3 thousand tokens, past your warning level. Open context details", `<circle class="ring-fill" cx="8" cy="8" r="6.6" stroke-width="2.2"></circle>`},
		{0, "gauge", "Context 3 thousand tokens. Open context details", `class="ring-track"`},
	} {
		f.prefs(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: &c.warn})
		for name, fn := range map[string]http.HandlerFunc{"page": f.h.handleConversation, "head": f.h.handleHead} {
			tag := gaugeTag.FindString(f.get(fn, "/c/"+f.convID, nil).Body.String())
			if got := gaugeClass(tag); got != c.class {
				t.Errorf("warn %d, %s: class = %q, want %q", c.warn, name, got, c.class)
			}
			for _, w := range []string{`aria-label="` + c.label + `"`, c.ring, `href="/c/` + f.convID + `?tab=context"`, ">3k"} {
				if !strings.Contains(tag, w) {
					t.Errorf("warn %d, %s: missing %q in %s", c.warn, name, w, tag)
				}
			}
			if c.warn == 0 && strings.Contains(tag, "ring-fill") {
				t.Errorf("no level, %s: the ring has a fill: %s", name, tag)
			}
		}
	}
}

func TestInspectorCostRow(t *testing.T) {
	t.Parallel()
	f := newCostFx(t)
	modelURL := "/settings/providers/" + f.fx.providerID.String() + "/models/" + f.fx.modelID
	tab := func() string {
		rec := f.get(f.h.handleConversation, "/c/"+f.convID+"?tab=settings", nil)
		if rec.Code != 200 {
			t.Fatalf("settings tab: %d", rec.Code)
		}
		b := rec.Body.String()
		i := strings.Index(b, `<div class="set-cost">`)
		if i < 0 {
			t.Fatalf("no cost row in the settings tab")
		}
		return strings.Join(strings.Fields(b[i:i+900]), " ")
	}
	row := tab()
	for _, w := range []string{"<span>Cost warning</span>", "<b>$0.50</b> · 10% of input price", `<a href="` + modelURL + `">Model settings<svg`, `<a href="/settings/general">General settings<svg`} {
		if !strings.Contains(row, w) {
			t.Errorf("share row missing %q in %s", w, row)
		}
	}
	if strings.Contains(row, "<input") || strings.Contains(row, "<select") {
		t.Errorf("the row is read-only, but has a control: %s", row)
	}
	// The row closes the Call settings section, after its last setting.
	body := f.get(f.h.handleConversation, "/c/"+f.convID+"?tab=settings", nil).Body.String()
	sec := body[strings.Index(body, "<h2>Call settings</h2>"):]
	sec = sec[:strings.Index(sec, "</section>")]
	if last, cost := strings.LastIndex(sec, "data-set-row"), strings.Index(sec, `class="set-cost"`); last < 0 || cost < last {
		t.Errorf("cost row at %d, last call setting at %d", cost, last)
	}

	f.prefs(&psmithv1.UpdatePreferencesRequest{CostWarningMode: psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED.Enum(), CostWarningFixedUsd: fptr(0.75)})
	if row := tab(); !strings.Contains(row, "<b>$0.75</b> · fixed amount") {
		t.Errorf("fixed row = %s", row)
	}
	if _, err := f.h.models.UpdateUserModel(f.ctx, connect.NewRequest(&psmithv1.UpdateUserModelRequest{
		UserModelProviderId: f.fx.providerID.String(), ModelId: f.fx.modelID, CostWarningUsd: fptr(0.05)})); err != nil {
		t.Fatalf("UpdateUserModel: %v", err)
	}
	if row := tab(); !strings.Contains(row, "<b>$0.05</b> · set for this model") {
		t.Errorf("model row = %s", row)
	}
}

// --- settings ---

func TestSettingsGeneral_CostWarning(t *testing.T) {
	t.Parallel()
	e := newSAEnv(t, false)
	prefs := func() *psmithv1.UserPreferences {
		got, err := e.h.prefs.GetPreferences(e.ctx, connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
		if err != nil {
			t.Fatalf("GetPreferences: %v", err)
		}
		return got.Msg.GetPreferences()
	}
	const post = "/settings/general/cost-warning"

	// A new account: share of input price, 10%.
	body := e.mustOK(e.do("GET", "/settings/general", nil),
		"Your warnings follow you to every device. Changes apply as you make them.",
		"The ring in the conversation header fills as a context nears this size. It turns yellow close to it and red once past it. Click it for the context details.",
		`<h3 id="cost" class="sec-title">Cost warning</h3>`, `<span id="costby" class="lbl">Warn by</span>`,
		`role="radiogroup" aria-labelledby="costby"`,
		`name="mode" value="share" role="radio" aria-checked="true">Share of input price</button>`,
		`name="mode" value="fixed" role="radio" aria-checked="false">Fixed amount</button>`,
		`<label for="costv" class="lbl">Share</label>`, `value="10%"`, "of the model’s price per million input tokens",
		"Warns when a message’s input is predicted to cost more than 10% of the model’s price per million input tokens. That is $0.50 on a $5 model. A model can set its own amount in its settings.")
	if strings.Contains(body, "Past this size") || strings.Contains(body, `<label for="costv" class="lbl">Amount</label>`) {
		t.Error("General still carries the old helper, or both value rows")
	}
	// The mode buttons post without script: each is a submit button of the
	// mode form, and the value form has no submit button of its own to steal
	// Enter.
	if !strings.Contains(body, `<form id="cost-mode" method="post" action="`+post+`"></form>`) || strings.Count(body, `form="cost-mode"`) != 2 {
		t.Error("the mode buttons don't post the mode form")
	}

	// A new share.
	e.mustRedirect(e.do("POST", post, url.Values{"mode": {"share"}, "value": {"2.5%"}}), "/settings/general")
	if p := prefs(); p.GetCostWarningMode() != psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE || p.GetCostWarningSharePercent() != 2.5 {
		t.Errorf("share save: %v", p)
	}
	e.mustOK(e.do("GET", "/settings/general", nil), `value="2.5%"`, "more than 2.5% of the model’s price", "That is $0.125 on a $5 model.")

	// Switching mode posts the mode alone and shows that mode's stored value.
	e.mustRedirect(e.do("POST", post, url.Values{"mode": {"fixed"}}), "/settings/general")
	if p := prefs(); p.GetCostWarningMode() != psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED || p.GetCostWarningSharePercent() != 2.5 || p.GetCostWarningFixedUsd() != 0.5 {
		t.Errorf("mode switch: %v", p)
	}
	body = e.mustOK(e.do("GET", "/settings/general", nil),
		`value="fixed" role="radio" aria-checked="true">Fixed amount</button>`, `value="share" role="radio" aria-checked="false">`,
		`<label for="costv" class="lbl">Amount</label>`, `value="$0.50"`, "predicted input cost of one message",
		"Warns at the same amount on every model. A model can set its own amount in its settings.")
	if strings.Contains(body, "of the model’s price per million input tokens") {
		t.Error("fixed mode still shows the share row")
	}
	e.mustRedirect(e.do("POST", post, url.Values{"mode": {"fixed"}, "value": {"$1.25"}}), "/settings/general")
	if p := prefs(); p.GetCostWarningFixedUsd() != 1.25 {
		t.Errorf("amount save: %v", p)
	}
	e.mustOK(e.do("GET", "/settings/general", nil), `value="$1.25"`)

	// Refused values come back typed, marked and explained, and nothing is saved.
	for _, c := range []struct{ mode, value, msg, label string }{
		{"fixed", "0", "The amount must be more than $0", "Amount"},
		{"fixed", "-3", "The amount must be more than $0", "Amount"},
		{"fixed", "cheap", "The amount must be a number, not &#34;cheap&#34;", "Amount"},
		{"fixed", "", "Enter an amount, like $0.50", "Amount"},
		{"share", "0%", "The share must be more than 0% and at most 1,000%", "Share"},
		{"share", "1000.5", "The share must be more than 0% and at most 1,000%", "Share"},
		{"share", "", "Enter a share, like 10%", "Share"},
	} {
		rec := e.do("POST", post, url.Values{"mode": {c.mode}, "value": {c.value}})
		b := rec.Body.String()
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s %q: status %d", c.mode, c.value, rec.Code)
		}
		for _, w := range []string{`<p role="alert" class="result bad"><span class="dot"></span>` + c.msg + `</p>`, `aria-invalid value="` + c.value + `"`,
			`<label for="costv" class="lbl">` + c.label + `</label>`} {
			if !strings.Contains(b, w) {
				t.Errorf("%s %q: missing %q", c.mode, c.value, w)
			}
		}
	}
	if p := prefs(); p.GetCostWarningMode() != psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED || p.GetCostWarningFixedUsd() != 1.25 || p.GetCostWarningSharePercent() != 2.5 {
		t.Errorf("a refused value changed the preferences: %v", p)
	}
	// The top of the range is allowed.
	e.mustRedirect(e.do("POST", post, url.Values{"mode": {"share"}, "value": {"1000"}}), "/settings/general")
	if p := prefs(); p.GetCostWarningSharePercent() != 1000 || p.GetCostWarningMode() != psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE {
		t.Errorf("1000%%: %v", p)
	}
	if rec := e.do("POST", post, url.Values{"mode": {"sometimes"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("bad mode: %d", rec.Code)
	}
	// The context warning beside it still saves.
	e.mustRedirect(e.do("POST", "/settings/general/warning", url.Values{"warn": {"75000"}}), "/settings/general")
	if p := prefs(); p.GetContextWarningTokens() != 75000 || p.GetCostWarningSharePercent() != 1000 {
		t.Errorf("context warning save: %v", p)
	}
}

func TestSettingsModel_CostWarning(t *testing.T) {
	t.Parallel()
	e := newSAEnv(t, false)
	prov := e.provider("anthropic", "Anthropic", `{"api_key":"k"}`)
	pid := uuid.MustParse(prov)
	in, out := 1.0, 5.0
	if _, err := e.q.UpsertUserModel(e.ctx, store.UpsertUserModelParams{UserModelProviderID: pid, ModelID: "claude-small", DisplayName: "Claude Small",
		InputPricePerMillion: &in, OutputPricePerMillion: &out, MetadataSource: "manual", MetadataSnapshotAt: time.Now().UTC()}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
	page := "/settings/providers/" + prov + "/models/claude-small"
	stored := func() *float64 {
		row, err := e.q.GetUserModel(e.ctx, store.GetUserModelParams{UserModelProviderID: pid, ModelID: "claude-small"})
		if err != nil {
			t.Fatalf("GetUserModel: %v", err)
		}
		return row.CostWarningUsd
	}
	// The row as a page: after the cache prices, before the cutoff.
	row := func(body string) string {
		i, j := strings.Index(body, `<div class="grow cwrow">`), strings.Index(body, `for="mcut"`)
		if i < 0 || j < i || strings.Index(body, `name="price_cache_write"`) > i {
			t.Fatalf("cost row out of place: row %d, cutoff %d", i, j)
		}
		return strings.Join(strings.Fields(body[i:j]), " ")
	}

	// Use global: the resolved figure, its source, General as a link.
	r := row(e.mustOK(e.do("GET", page, nil)))
	for _, w := range []string{`<span id="mcw" class="lbl">Cost warning</span>`, `role="radiogroup" aria-labelledby="mcw"`,
		`<input type="radio" name="cost_warning" value="global" checked> Use global`, `<input type="radio" name="cost_warning" value="custom"> Custom`,
		`<span class="cw-fig">$0.10</span>`, `10% of input price, set in <a href="/settings/general">General</a>`,
		`id="mcwv" name="cost_warning_usd" aria-label="Cost warning amount"`, `value="" placeholder="$0.10"`,
		`data-changed-from="cost_warning cost_warning_usd" hidden>Changed from Use global ($0.10)</span>`} {
		if !strings.Contains(r, w) {
			t.Errorf("global row missing %q in %s", w, r)
		}
	}

	form := func(kv ...string) url.Values {
		v := url.Values{"display_name": {"Claude Small"}, "price_in": {"1.00"}, "price_out": {"5.00"}}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}
	// Custom saves the model's own amount.
	e.mustRedirect(e.do("POST", page, form("cost_warning", "custom", "cost_warning_usd", "$0.05")), page)
	if got := stored(); got == nil || *got != 0.05 {
		t.Fatalf("stored override = %v, want 0.05", got)
	}
	r = row(e.mustOK(e.do("GET", page, nil)))
	for _, w := range []string{`value="custom" checked> Custom`, `value="$0.05"`, `hidden>Changed from $0.05</span>`, `<span class="cw-fig">$0.10</span>`} {
		if !strings.Contains(r, w) {
			t.Errorf("custom row missing %q in %s", w, r)
		}
	}
	if strings.Contains(r, `value="global" checked`) {
		t.Errorf("custom row still checks Use global: %s", r)
	}
	// A save that doesn't mention the choice leaves the override alone.
	e.mustRedirect(e.do("POST", page, form()), page)
	if got := stored(); got == nil || *got != 0.05 {
		t.Errorf("override after an unrelated save = %v", got)
	}
	// Refused amounts keep the stored one and come back as typed.
	for value, msg := range map[string]string{"0": "The cost warning must be more than $0", "-1": "The cost warning must be more than $0",
		"": "Enter a cost warning amount, or choose Use global", "lots": "The cost warning must be a number, not &#34;lots&#34;"} {
		rec := e.do("POST", page, form("cost_warning", "custom", "cost_warning_usd", value))
		b := rec.Body.String()
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(b, `<p role="alert" class="result bad"><span class="dot"></span>`+msg+`</p>`) {
			t.Errorf("amount %q: status %d, want 422 with %q", value, rec.Code, msg)
			continue
		}
		if r := row(b); !strings.Contains(r, `value="custom" checked`) || !strings.Contains(r, `inputmode="decimal" autocomplete="off" value="`+value+`"`) {
			t.Errorf("amount %q: the row lost what was typed: %s", value, r)
		}
	}
	if got := stored(); got == nil || *got != 0.05 {
		t.Errorf("override after refused saves = %v", got)
	}
	// Use global clears it.
	e.mustRedirect(e.do("POST", page, form("cost_warning", "global", "cost_warning_usd", "$0.05")), page)
	if got := stored(); got != nil {
		t.Errorf("override after Use global = %v, want none", *got)
	}
	if r := row(e.mustOK(e.do("GET", page, nil))); !strings.Contains(r, `value="global" checked`) || !strings.Contains(r, `value="" placeholder="$0.10"`) {
		t.Errorf("row after clearing: %s", r)
	}

	// The figure follows General: a fixed amount, then a model with no price.
	if _, err := e.h.prefs.UpdatePreferences(e.ctx, connect.NewRequest(&psmithv1.UpdatePreferencesRequest{
		CostWarningMode: psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED.Enum(), CostWarningFixedUsd: fptr(0.75)})); err != nil {
		t.Fatal(err)
	}
	if r := row(e.mustOK(e.do("GET", page, nil))); !strings.Contains(r, `<span class="cw-fig">$0.75</span>`) || !strings.Contains(r, `fixed amount, set in <a href="/settings/general">General</a>`) {
		t.Errorf("fixed-mode row: %s", r)
	}
	if _, err := e.h.prefs.UpdatePreferences(e.ctx, connect.NewRequest(&psmithv1.UpdatePreferencesRequest{
		CostWarningMode: psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE.Enum()})); err != nil {
		t.Fatal(err)
	}
	e.mustRedirect(e.do("POST", page, form("price_in", "", "price_out", "")), page)
	if r := row(e.mustOK(e.do("GET", page, nil))); strings.Contains(r, "cw-fig") || !strings.Contains(r, "No warning: 10% of input price, and this model has no input price. Set in") {
		t.Errorf("unpriced row: %s", r)
	}

	// The add-a-model form has no cost warning row.
	if b := e.mustOK(e.do("GET", "/settings/providers/"+prov+"/add-model", nil)); strings.Contains(b, "cwrow") {
		t.Error("the add-model form carries the cost warning row")
	}
}
