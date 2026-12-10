package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jdpedrie/psmith/fakellm"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/testutil"
)

// harnessType is a provider type whose driver holds its own transcript, like
// the Claude Code and Codex drivers this binary does not link.
const harnessType = "probe-test-harness"

type harness struct{ providers.Provider }

func init() {
	providers.Register(harnessType, func(providers.Deps, json.RawMessage) (providers.Provider, error) {
		return harness{}, nil
	})
}

type probeDB struct {
	pool   *pgxpool.Pool
	dsn    string
	userID uuid.UUID
}

func newProbeDB(t *testing.T) probeDB {
	t.Helper()
	pool := testutil.Pool(t)
	db := probeDB{pool: pool, dsn: pool.Config().ConnString(), userID: uuid.New()}
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, password_hash) VALUES ($1, 'ada', 'x')`, db.userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return db
}

// provider stores a provider row with a plaintext config and returns its id.
func (db probeDB) provider(t *testing.T, typ, label string, config map[string]string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	raw, _ := json.Marshal(config)
	if _, err := db.pool.Exec(t.Context(),
		`INSERT INTO user_model_providers (id, user_id, type, label, config) VALUES ($1, $2, $3, $4, $5)`,
		id, db.userID, typ, label, raw); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	return id
}

func (db probeDB) model(t *testing.T, providerID uuid.UUID, modelID string, input, read, write *float64) {
	t.Helper()
	if _, err := db.pool.Exec(t.Context(), `
		INSERT INTO user_models (user_model_provider_id, model_id, display_name, input_price_per_million,
			cache_read_per_million, cache_write_per_million, metadata_source, metadata_snapshot_at)
		VALUES ($1, $2, $2, $3, $4, $5, 'manual', now())`, providerID, modelID, input, read, write); err != nil {
		t.Fatalf("seed model: %v", err)
	}
}

func price(v float64) *float64 { return &v }

// noKey keeps the developer's own master key out of a test that stores its
// provider config in plaintext.
func noKey(t *testing.T) {
	t.Helper()
	t.Setenv(crypto.EnvKeyVar, "")
	t.Setenv(crypto.EnvDevAutoKey, "")
	t.Setenv("PSMITH_DSN", "")
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	flags := log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })
	return &logged
}

func probe(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err = run(t.Context(), args, &out, &errOut)
	return out.String(), errOut.String(), err
}

func TestRun_DryRunPrintsThePlanAndSendsNothing(t *testing.T) {
	noKey(t)
	db := newProbeDB(t)
	fake := fakellm.NewServer(t, fakellm.FlavorAnthropic)
	id := db.provider(t, "anthropic", "Anthropic", map[string]string{"api_key": "k", "base_url": fake.URL()})
	db.model(t, id, "claude-x", price(3), price(0.3), price(3.75))

	stdout, _, err := probe(t, "-dsn", db.dsn, "-user", "ada", "-provider", "anthropic", "-model", "claude-x",
		"-turns", "10", "-system-words", "1000", "-recap-words", "300", "-body-words", "200", "-after", "3", "-dry-run")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	// Ceiling: 10 turns x 1000 words x 1.3 = 13000 system tokens, plus
	// 500 words x 1.3 x (10x9/2) = 29250 reply tokens; 42250 tokens at the
	// write rate (the dearer of input and write), three policies: $0.475.
	want := "provider Anthropic (anthropic), model claude-x\n" +
		"cache: marker-only true, free tail 0 tokens\n" +
		"rates per million: input $3, cache read $0.3, cache write $3.75\n" +
		"10 turns x 3 policies; each reply is a 300-word block (after=3) plus 200 words\n" +
		"cost ceiling if nothing caches: $0.48. With caching expect roughly a fifth of that.\n\n"
	if stdout != want {
		t.Errorf("stdout =\n%s\nwant\n%s", stdout, want)
	}
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("-dry-run sent %d requests", n)
	}
}

func TestRun_RateResolution(t *testing.T) {
	noKey(t)
	db := newProbeDB(t)
	priced := db.provider(t, "anthropic", "Priced", map[string]string{"api_key": "k"})
	db.model(t, priced, "full", price(3), price(0.3), price(3.75))
	db.model(t, priced, "input-only", price(2), nil, nil)
	db.model(t, priced, "unpriced", nil, nil, nil)
	db.provider(t, "google", "Gemini", map[string]string{"api_key": "k"})

	for _, c := range []struct {
		name      string
		provider  string
		model     string
		extra     []string
		wantRates string
		wantHead  string
	}{
		{"stored prices", "Priced", "full", nil, "input $3, cache read $0.3, cache write $3.75", ""},
		{"flags outrank stored prices", "Priced", "full",
			[]string{"-input-price", "10", "-cache-read-price", "1", "-cache-write-price", "12.5"},
			"input $10, cache read $1, cache write $12.5", ""},
		{"one flag leaves the other stored prices", "Priced", "full", []string{"-cache-read-price", "0.15"},
			"input $3, cache read $0.15, cache write $3.75", ""},
		{"no cache prices: read bills at input, write stays zero", "Priced", "input-only", nil,
			"input $2, cache read $2, cache write $0", ""},
		{"model not enabled, price from the flag", "Priced", "never-enabled", []string{"-input-price", "5"},
			"input $5, cache read $5, cache write $0", ""},
		{"provider found by id", priced.String(), "full", nil, "input $3, ", "provider Priced (anthropic), model full\n"},
		{"label match ignores case", "pRICED", "full", nil, "input $3, ", "provider Priced (anthropic), model full\n"},
		{"cache policy follows the provider type", "gemini", "g", []string{"-input-price", "1"},
			"input $1, ", "provider Gemini (google), model g\ncache: marker-only false, free tail 2000 tokens\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"-dsn", db.dsn, "-user", "ada", "-provider", c.provider, "-model", c.model, "-dry-run"}, c.extra...)
			stdout, _, err := probe(t, args...)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if !strings.Contains(stdout, "rates per million: "+c.wantRates) {
				t.Errorf("stdout missing rates %q:\n%s", c.wantRates, stdout)
			}
			if !strings.HasPrefix(stdout, c.wantHead) {
				t.Errorf("stdout does not start with %q:\n%s", c.wantHead, stdout)
			}
		})
	}

	for _, c := range []struct {
		name, user, provider, model, wantErr string
	}{
		{"no price anywhere", "ada", "Priced", "unpriced", "no input price for unpriced; enable the model or pass -input-price"},
		{"model unknown and no flag", "ada", "Priced", "ghost", "no input price for ghost; "},
		{"unknown provider", "ada", "Cohere", "full", `find provider "Cohere" for user "ada": `},
		{"another user's provider", "bob", "Priced", "full", `find provider "Priced" for user "bob": `},
	} {
		t.Run(c.name, func(t *testing.T) {
			stdout, _, err := probe(t, "-dsn", db.dsn, "-user", c.user, "-provider", c.provider, "-model", c.model, "-dry-run")
			if err == nil || !strings.HasPrefix(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want prefix %q", err, c.wantErr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want nothing before the failure", stdout)
			}
		})
	}
}

// The whole command against a stand-in for the Anthropic API: the driver is
// built from the stored row, every turn is sent, and the usage the provider
// reports is what gets priced, tabulated and written to the CSV.
func TestRun_ReplaysEachPolicyAndReports(t *testing.T) {
	db := newProbeDB(t)
	logged := captureLog(t)
	fake := fakellm.NewServer(t, fakellm.FlavorAnthropic)

	// The config is stored encrypted, as psmithd writes it; the probe has to
	// decrypt it with PSMITH_MASTER_KEY to reach the fake at all.
	key := bytes.Repeat([]byte{9}, 32)
	cipher, err := crypto.NewAESGCM(key)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := cipher.Encrypt([]byte(`{"api_key":"sk-probe","base_url":"` + fake.URL() + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if _, err := db.pool.Exec(t.Context(),
		`INSERT INTO user_model_providers (id, user_id, type, label, config, config_encrypted) VALUES ($1, $2, 'anthropic', 'Anthropic', NULL, $3)`,
		id, db.userID, enc); err != nil {
		t.Fatal(err)
	}
	db.model(t, id, "claude-x", price(3), price(0.3), price(3.75))
	t.Setenv(crypto.EnvKeyVar, base64.StdEncoding.EncodeToString(key))
	t.Setenv(crypto.EnvDevAutoKey, "")
	// The DSN comes from the environment when -dsn is not given.
	t.Setenv("PSMITH_DSN", db.dsn)

	// never: two turns. eager: two turns, the second cheaper.
	for _, u := range []fakellm.Usage{
		{InputTokens: 100, CacheReadTokens: 1000, CacheWriteTokens: 200},
		{InputTokens: 100, CacheReadTokens: 2000, CacheWriteTokens: 200},
		{InputTokens: 100, CacheReadTokens: 1000, CacheWriteTokens: 200},
		{InputTokens: 50, CacheReadTokens: 1000, CacheWriteTokens: 0},
	} {
		fake.Enqueue(fakellm.Script{Events: []fakellm.Event{{Type: fakellm.EventText, Text: "OK"}}, Usage: &u})
	}

	csvPath := filepath.Join(t.TempDir(), "turns.csv")
	stdout, _, err := probe(t, "-user", "ada", "-provider", "Anthropic", "-model", "claude-x",
		"-turns", "2", "-system-words", "30", "-recap-words", "5", "-body-words", "5",
		"-policies", "never, eager,sometimes", "-csv", csvPath, "-pause", "1ms")
	if err != nil {
		t.Fatalf("run: %v\n%s", err, stdout)
	}

	reqs := fake.Requests()
	if len(reqs) != 4 {
		t.Fatalf("%d requests reached the provider, want 2 turns x 2 runnable policies", len(reqs))
	}
	var first, second struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		System    json.RawMessage
		Messages  []json.RawMessage
	}
	if err := json.Unmarshal(reqs[0].Body, &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(reqs[1].Body, &second); err != nil {
		t.Fatal(err)
	}
	if first.Model != "claude-x" || first.MaxTokens != 32 {
		t.Errorf("request model %q max_tokens %d, want claude-x and 32", first.Model, first.MaxTokens)
	}
	if !strings.Contains(string(first.System), "This is a billing probe.") {
		t.Errorf("system prompt = %s", first.System)
	}
	if len(first.Messages) != 1 || len(second.Messages) != 3 {
		t.Errorf("turn 1 sent %d messages and turn 2 sent %d; want 1 and 3", len(first.Messages), len(second.Messages))
	}
	if got := reqs[0].Headers["X-Api-Key"]; len(got) != 1 || got[0] != "sk-probe" {
		t.Errorf("X-Api-Key = %v, want the decrypted key", got)
	}

	for _, line := range []string{
		"2 turns x 3 policies; each reply is a 5-word block (after=2) plus 5 words\n",
		"never turn  1  input    100  read   1000  write    200  $0.00135  \n",
		"never turn  2  input    100  read   2000  write    200  $0.00165  \n",
		"eager turn  2  input     50  read   1000  write      0  $0.00045  \n",
		"\npolicy  turns  strips   uncached     cached    written   input cost\n",
		"never       2       0        200       3000        400   $0.00300\n",
		"eager       2       0        150       2000        200   $0.00180\n",
		"eager is cheaper than never from turn 2 on (cumulative)\n",
	} {
		if !strings.Contains(stdout, line) {
			t.Errorf("stdout missing %q\n%s", line, stdout)
		}
	}
	if strings.Contains(stdout, "sometimes ") || strings.Contains(stdout, "lazy") {
		t.Errorf("stdout reports a policy that did not run:\n%s", stdout)
	}
	if !strings.Contains(logged.String(), "policy sometimes stopped: unknown policy \"sometimes\"\n") {
		t.Errorf("log = %q, want the unknown policy reported and the run to go on", logged.String())
	}

	raw, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	wantCSV := "policy,turn,input_tokens,cache_read_tokens,cache_write_tokens,cost_usd,stripped_messages,reason,predicted_tail_tokens\n" +
		"never,1,100,1000,200,0.001350,0,,0\n" +
		"never,2,100,2000,200,0.001650,0,,0\n" +
		"eager,1,100,1000,200,0.001350,0,,0\n" +
		"eager,2,50,1000,0,0.000450,0,,0\n"
	if string(raw) != wantCSV {
		t.Errorf("csv =\n%s\nwant\n%s", raw, wantCSV)
	}
}

func TestRun_ProviderFailureStopsThatPolicyOnly(t *testing.T) {
	noKey(t)
	db := newProbeDB(t)
	logged := captureLog(t)
	old := retryWait
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = old })

	fake := fakellm.NewServer(t, fakellm.FlavorAnthropic)
	id := db.provider(t, "anthropic", "Anthropic", map[string]string{"api_key": "k", "base_url": fake.URL()})
	db.model(t, id, "claude-x", price(3), nil, nil)
	// One good turn, then nothing queued: every later request is a 500.
	fake.Enqueue(fakellm.Script{Usage: &fakellm.Usage{InputTokens: 10}})

	stdout, _, err := probe(t, "-dsn", db.dsn, "-user", "ada", "-provider", "Anthropic", "-model", "claude-x",
		"-turns", "2", "-system-words", "5", "-recap-words", "2", "-body-words", "2", "-policies", "never,eager",
		"-csv", filepath.Join(t.TempDir(), "missing", "dir", "turns.csv"))
	if err == nil || !strings.HasPrefix(err.Error(), "write csv: ") {
		t.Errorf("err = %v, want the unwritable CSV reported", err)
	}
	if !strings.Contains(logged.String(), "policy never stopped: turn 2: ") || !strings.Contains(logged.String(), "policy eager stopped: turn 1: ") {
		t.Errorf("log = %q, want both policies reported as stopped", logged.String())
	}
	// The turn that did complete is still in the report.
	if !strings.Contains(stdout, "never       1       0         10          0          0   $0.00003\n") {
		t.Errorf("stdout missing the partial total:\n%s", stdout)
	}
	if strings.Contains(stdout, "eager  ") {
		t.Errorf("eager completed no turns and should have no row:\n%s", stdout)
	}
}

func TestRun_DriverErrors(t *testing.T) {
	db := newProbeDB(t)
	db.provider(t, "anthropic", "Anthropic", map[string]string{"api_key": "k"})
	db.provider(t, "retired-type", "Retired", map[string]string{})
	db.provider(t, harnessType, "Harness", map[string]string{})

	base := func(provider string) []string {
		return []string{"-dsn", db.dsn, "-user", "ada", "-provider", provider, "-model", "m", "-input-price", "1", "-turns", "1"}
	}
	for _, c := range []struct {
		name, provider, key, wantErr string
	}{
		{"malformed master key", "Anthropic", "not base64!", "master key: "},
		{"unregistered provider type", "Retired", "", "build driver: "},
		{"harness driver", "Harness", "", "driver " + harnessType + " is a harness; it holds its own transcript and has nothing to strip"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(crypto.EnvKeyVar, c.key)
			t.Setenv(crypto.EnvDevAutoKey, "")
			stdout, _, err := probe(t, base(c.provider)...)
			if err == nil || !strings.HasPrefix(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want prefix %q", err, c.wantErr)
			}
			if strings.Contains(stdout, "policy  turns") {
				t.Errorf("printed a report although no driver was built:\n%s", stdout)
			}
		})
	}
}

func TestRun_FlagsAndConnection(t *testing.T) {
	noKey(t)
	complete := []string{"-dsn", "postgres://x", "-user", "ada", "-provider", "p", "-model", "m"}
	for i := 0; i < len(complete); i += 2 {
		args := append(append([]string{}, complete[:i]...), complete[i+2:]...)
		t.Run("missing "+complete[i], func(t *testing.T) {
			stdout, stderr, err := probe(t, args...)
			if !errors.Is(err, errUsage) {
				t.Errorf("err = %v, want errUsage", err)
			}
			if !strings.Contains(stderr, "Usage of expiring-probe:") || !strings.Contains(stderr, "-cold-wait duration") {
				t.Errorf("stderr = %q, want the usage text", stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q", stdout)
			}
		})
	}

	if _, stderr, err := probe(t, "-turns", "many"); !errors.Is(err, errUsage) || !strings.Contains(stderr, `invalid value "many" for flag -turns`) {
		t.Errorf("bad -turns: err %v, stderr %q", err, stderr)
	}
	if _, _, err := probe(t, "-h"); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: err = %v, want flag.ErrHelp", err)
	}
	if _, _, err := probe(t, "-dsn", "postgres://u:p@host:notaport/db", "-user", "ada", "-provider", "p", "-model", "m"); err == nil || !strings.HasPrefix(err.Error(), "connect: ") {
		t.Errorf("malformed dsn: err = %v, want a connect error", err)
	}
}

func TestExitCode(t *testing.T) {
	logged := captureLog(t)
	for _, c := range []struct {
		err  error
		want int
	}{{nil, 0}, {flag.ErrHelp, 0}, {errUsage, 2}} {
		if got := exitCode(c.err); got != c.want {
			t.Errorf("exitCode(%v) = %d, want %d", c.err, got, c.want)
		}
	}
	if logged.Len() != 0 {
		t.Errorf("logged %q for outcomes that are already reported", logged.String())
	}
	if got := exitCode(errors.New("connect: refused")); got != 1 || logged.String() != "connect: refused\n" {
		t.Errorf("failure: exit %d, logged %q", got, logged.String())
	}
}

func TestLoadCipher(t *testing.T) {
	t.Setenv(crypto.EnvDevAutoKey, "")
	t.Setenv(crypto.EnvKeyVar, "")
	c, err := loadCipher()
	if _, isNop := c.(crypto.Nop); err != nil || !isNop {
		t.Errorf("no key: got %T, %v; want the passthrough cipher", c, err)
	}

	t.Setenv(crypto.EnvKeyVar, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	c, err = loadCipher()
	if err != nil {
		t.Fatal(err)
	}
	enc, err := c.Encrypt([]byte("secret"))
	if err != nil || bytes.Contains(enc, []byte("secret")) {
		t.Errorf("with a key the cipher should encrypt; got %q, %v", enc, err)
	}

	t.Setenv(crypto.EnvKeyVar, "short")
	if _, err := loadCipher(); err == nil {
		t.Error("a malformed key should be an error")
	}
}

func reportFor(all []turnResult, o options) string {
	var out bytes.Buffer
	o.out = &out
	report(all, o, rates{})
	return out.String()
}

func TestReport_TotalsAndCrossover(t *testing.T) {
	t.Parallel()
	turn := func(policy string, n int, cost float64, stripped int) turnResult {
		return turnResult{policy: policy, turn: n, input: 10 * n, cacheRead: 100, cacheWrite: 1, costUSD: cost, strippedMessages: stripped}
	}
	all := []turnResult{
		turn("never", 1, 1, 0), turn("never", 2, 1, 0), turn("never", 3, 1, 0), turn("never", 4, 1, 0),
		// eager: ahead after turn 1, behind after 2, ahead again from 3.
		turn("eager", 1, 0.5, 0), turn("eager", 2, 2, 2), turn("eager", 3, 0.25, 1), turn("eager", 4, 0.25, 0),
		// lazy: level with never, which is not ahead.
		turn("lazy", 1, 1, 0), turn("lazy", 2, 1, 0), turn("lazy", 3, 1, 0), turn("lazy", 4, 1, 0),
	}
	got := reportFor(all, options{turns: 4, policies: []string{" never", "eager ", "lazy", "absent"}})
	want := "\npolicy  turns  strips   uncached     cached    written   input cost\n" +
		"never       4       0        100        400          4   $4.00000\n" +
		"eager       4       2        100        400          4   $3.00000\n" +
		"lazy        4       0        100        400          4   $4.00000\n" +
		"eager is cheaper than never from turn 3 on (cumulative)\n" +
		"lazy never gets ahead of never within 4 turns (cumulative)\n"
	if got != want {
		t.Errorf("report =\n%s\nwant\n%s", got, want)
	}

	// A policy that stopped early is compared only over the turns it ran.
	short := reportFor([]turnResult{
		turn("never", 1, 1, 0), turn("never", 2, 1, 0), turn("never", 3, 1, 0),
		turn("lazy", 1, 0.5, 0),
	}, options{turns: 3, policies: []string{"never", "lazy"}})
	if !strings.Contains(short, "lazy is cheaper than never from turn 1 on (cumulative)\n") {
		t.Errorf("early stop:\n%s", short)
	}
	if strings.Contains(short, "eager") {
		t.Errorf("eager did not run and should not be compared:\n%s", short)
	}

	// Without a "never" baseline there is nothing to compare against.
	alone := reportFor([]turnResult{turn("eager", 1, 1, 0)}, options{turns: 1, policies: []string{"eager"}})
	if strings.Contains(alone, "cumulative") {
		t.Errorf("no baseline, but a comparison was printed:\n%s", alone)
	}
}

func TestWriteCSV(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "out.csv")
	err := writeCSV(path, []turnResult{
		{policy: "lazy", turn: 7, input: 1, cacheRead: 2, cacheWrite: 3, costUSD: 0.0000125, strippedMessages: 4, reason: "cold, cache", predictedTailTokens: 99},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	want := "policy,turn,input_tokens,cache_read_tokens,cache_write_tokens,cost_usd,stripped_messages,reason,predicted_tail_tokens\n" +
		"lazy,7,1,2,3,0.000013,4,\"cold, cache\",99\n"
	if string(raw) != want {
		t.Errorf("csv = %q, want %q", raw, want)
	}
	if err := writeCSV(filepath.Join(t.TempDir(), "no", "dir", "x.csv"), nil); err == nil {
		t.Error("an uncreatable path should be an error")
	}
}

func TestMergeUsage_LaterReportsFillInButNeverErase(t *testing.T) {
	t.Parallel()
	n := func(v int) *int { return &v }
	var u providers.Usage
	mergeUsage(&u, providers.Usage{InputTokens: n(10), CacheReadTokens: n(20), CacheWriteTokens: n(30)})
	mergeUsage(&u, providers.Usage{OutputTokens: n(5), InputTokens: n(11)})
	if deref(u.InputTokens) != 11 || deref(u.CacheReadTokens) != 20 || deref(u.CacheWriteTokens) != 30 || deref(u.OutputTokens) != 5 {
		t.Errorf("merged = in %d read %d write %d out %d", deref(u.InputTokens), deref(u.CacheReadTokens), deref(u.CacheWriteTokens), deref(u.OutputTokens))
	}
}
