package preferencessvc

import (
	"context"
	"math"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/costforecast"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

func TestGet_DefaultsWithoutRow(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)

	resp, err := svc.GetPreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	if err != nil {
		t.Fatalf("GetPreferences: %v", err)
	}
	if got := resp.Msg.Preferences.GetContextWarningTokens(); got != 0 {
		t.Errorf("default context_warning_tokens = %d, want 0", got)
	}
}

func TestUpdate_SetsAndPersists(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)

	v := int32(75_000)
	resp, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: &v}))
	if err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	if got := resp.Msg.Preferences.GetContextWarningTokens(); got != v {
		t.Errorf("response context_warning_tokens = %d, want %d", got, v)
	}
	got, err := svc.GetPreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	if err != nil {
		t.Fatalf("GetPreferences: %v", err)
	}
	if got.Msg.Preferences.GetContextWarningTokens() != v {
		t.Errorf("stored context_warning_tokens = %d, want %d", got.Msg.Preferences.GetContextWarningTokens(), v)
	}
}

// An update that sets nothing must not reset what's stored: future
// fields arrive as separate sparse updates from different screens.
func TestUpdate_UnsetFieldKeepsStoredValue(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)

	v := int32(200_000)
	if _, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: &v})); err != nil {
		t.Fatalf("first update: %v", err)
	}
	resp, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{}))
	if err != nil {
		t.Fatalf("empty update: %v", err)
	}
	if got := resp.Msg.Preferences.GetContextWarningTokens(); got != v {
		t.Errorf("after empty update = %d, want %d", got, v)
	}
}

func TestUpdate_ZeroTurnsWarningOff(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)

	on, off := int32(50_000), int32(0)
	for _, v := range []*int32{&on, &off} {
		if _, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: v})); err != nil {
			t.Fatalf("UpdatePreferences(%d): %v", *v, err)
		}
	}
	row, err := q.GetUserPreferences(context.Background(), user.ID)
	if err != nil {
		t.Fatalf("GetUserPreferences: %v", err)
	}
	if row.ContextWarningTokens != 0 {
		t.Errorf("stored = %d, want 0", row.ContextWarningTokens)
	}
}

func TestUpdate_RejectsNegative(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)

	v := int32(-1)
	_, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: &v}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("got %v, want InvalidArgument", err)
	}
}

// Preferences are per user: one user's setting never shows up for
// another.
func TestPreferences_ArePerUser(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	alice, bob := mustUser(t, q), mustUser(t, q)

	v := int32(75_000)
	if _, err := svc.UpdatePreferences(ctxAsUser(alice), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: &v})); err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	resp, err := svc.GetPreferences(ctxAsUser(bob), connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	if err != nil {
		t.Fatalf("GetPreferences: %v", err)
	}
	if got := resp.Msg.Preferences.GetContextWarningTokens(); got != 0 {
		t.Errorf("bob sees %d, want 0", got)
	}
}

func mustUser(t *testing.T, q *store.Queries) store.User {
	t.Helper()
	id := uuid.New()
	u, err := q.CreateUser(context.Background(), store.CreateUserParams{
		ID:           id,
		Username:     "user-" + id.String()[:8],
		PasswordHash: "test-hash",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return u
}

func ctxAsUser(u store.User) context.Context {
	return auth.ContextWithUser(context.Background(), auth.User{
		ID: u.ID, Username: u.Username, IsAdmin: u.IsAdmin,
		CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
	})
}

func TestGet_CostWarningDefaults(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)

	resp, err := svc.GetPreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	if err != nil {
		t.Fatalf("GetPreferences: %v", err)
	}
	p := resp.Msg.Preferences
	if p.GetCostWarningMode() != psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE {
		t.Errorf("default mode = %v, want SHARE", p.GetCostWarningMode())
	}
	if p.GetCostWarningSharePercent() != 10 {
		t.Errorf("default share percent = %v, want 10", p.GetCostWarningSharePercent())
	}
	if p.GetCostWarningFixedUsd() != 0.5 {
		t.Errorf("default fixed usd = %v, want 0.5", p.GetCostWarningFixedUsd())
	}
}

// The service's defaults and the column defaults are two statements of
// the same thing. A row created by touching an unrelated field must
// read back exactly what a user with no row sees.
func TestCostWarningDefaults_MatchColumnDefaults(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	svc := NewService(q)
	user := mustUser(t, q)

	before, err := svc.GetPreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	if err != nil {
		t.Fatalf("GetPreferences: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO user_preferences (user_id) VALUES ($1)`, user.ID); err != nil {
		t.Fatalf("insert bare row: %v", err)
	}
	after, err := svc.GetPreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	if err != nil {
		t.Fatalf("GetPreferences: %v", err)
	}
	b, a := before.Msg.Preferences, after.Msg.Preferences
	if b.GetCostWarningMode() != a.GetCostWarningMode() ||
		b.GetCostWarningSharePercent() != a.GetCostWarningSharePercent() ||
		b.GetCostWarningFixedUsd() != a.GetCostWarningFixedUsd() ||
		b.GetContextWarningTokens() != a.GetContextWarningTokens() {
		t.Errorf("service defaults %+v differ from column defaults %+v", b, a)
	}
}

func TestUpdate_CostWarningSetsAndPersists(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)

	mode := psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED
	pct, usd := 2.5, 1.25
	resp, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{
		CostWarningMode: &mode, CostWarningSharePercent: &pct, CostWarningFixedUsd: &usd,
	}))
	if err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	check := func(where string, p *psmithv1.UserPreferences) {
		t.Helper()
		if p.GetCostWarningMode() != mode || p.GetCostWarningSharePercent() != pct || p.GetCostWarningFixedUsd() != usd {
			t.Errorf("%s = %+v, want FIXED / 2.5 / 1.25", where, p)
		}
	}
	check("response", resp.Msg.Preferences)
	got, err := svc.GetPreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	if err != nil {
		t.Fatalf("GetPreferences: %v", err)
	}
	check("stored", got.Msg.Preferences)
}

// Each screen sends only its own field. Setting one must leave the
// other three as they were.
func TestUpdate_CostWarningFieldsAreIndependent(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)

	tokens := int32(90_000)
	mode := psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED
	pct, usd := 25.0, 2.0
	steps := []*psmithv1.UpdatePreferencesRequest{
		{ContextWarningTokens: &tokens},
		{CostWarningMode: &mode},
		{CostWarningSharePercent: &pct},
		{CostWarningFixedUsd: &usd},
		{},
	}
	var last *psmithv1.UserPreferences
	for i, req := range steps {
		resp, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(req))
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		last = resp.Msg.Preferences
	}
	if last.GetContextWarningTokens() != tokens || last.GetCostWarningMode() != mode ||
		last.GetCostWarningSharePercent() != pct || last.GetCostWarningFixedUsd() != usd {
		t.Errorf("after sparse updates = %+v, want 90000 / FIXED / 25 / 2", last)
	}
}

func TestUpdate_RejectsBadCostWarning(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)

	f := func(v float64) *float64 { return &v }
	unspecified := psmithv1.CostWarningMode_COST_WARNING_MODE_UNSPECIFIED
	unknown := psmithv1.CostWarningMode(99)
	cases := map[string]*psmithv1.UpdatePreferencesRequest{
		"mode unspecified": {CostWarningMode: &unspecified},
		"mode unknown":     {CostWarningMode: &unknown},
		"share zero":       {CostWarningSharePercent: f(0)},
		"share negative":   {CostWarningSharePercent: f(-5)},
		"share over cap":   {CostWarningSharePercent: f(1000.01)},
		"share NaN":        {CostWarningSharePercent: f(math.NaN())},
		"fixed zero":       {CostWarningFixedUsd: f(0)},
		"fixed negative":   {CostWarningFixedUsd: f(-0.5)},
		"fixed infinite":   {CostWarningFixedUsd: f(math.Inf(1))},
		"fixed NaN":        {CostWarningFixedUsd: f(math.NaN())},
	}
	for name, req := range cases {
		if _, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(req)); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: got %v, want InvalidArgument", name, err)
		}
	}
	// The cap itself is allowed.
	if _, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{CostWarningSharePercent: f(1000)})); err != nil {
		t.Errorf("share at cap: %v", err)
	}
}

func TestThresholdSettings(t *testing.T) {
	t.Parallel()
	got := ThresholdSettings(nil)
	if got != costforecast.DefaultThresholdSettings() {
		t.Errorf("nil row = %+v, want defaults", got)
	}
	got = ThresholdSettings(&store.UserPreference{CostWarningMode: "fixed", CostWarningSharePercent: 7, CostWarningFixedUsd: 3})
	want := costforecast.ThresholdSettings{Mode: costforecast.ModeFixed, SharePercent: 7, FixedUSD: 3}
	if got != want {
		t.Errorf("fixed row = %+v, want %+v", got, want)
	}
	got = ThresholdSettings(&store.UserPreference{CostWarningMode: "share", CostWarningSharePercent: 7, CostWarningFixedUsd: 3})
	if got.Mode != costforecast.ModeShare {
		t.Errorf("share row mode = %v", got.Mode)
	}
}
