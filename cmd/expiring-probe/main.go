// expiring-probe measures what stripping expiring blocks really costs on a
// live provider, to check the arithmetic in docs/design/expiring-blocks.md
// against a bill.
//
// It replays one synthetic conversation three times against a provider row
// from a psmithd database, each time under a different policy:
//
//	never  every block stays on the wire
//	eager  a block is stripped the turn it expires
//	lazy   the shipped rule (costforecast.ShouldStripExpired) decides
//
// Replies are not taken from the model. Each turn sends the prefix the
// policy would build, asks for a few tokens, and records the usage the
// provider reports. The conversation is therefore the same bytes under
// every policy, and the only thing that differs is what was stripped.
//
// It spends real money: about turns^2 x reply-size input tokens per policy,
// most of it at the cache-read rate. Run with -dry-run first.
//
// Usage:
//
//	PSMITH_MASTER_KEY=... go run ./cmd/expiring-probe \
//	  -dsn postgres://... -user john -provider Anthropic -model claude-haiku-4-5
package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/server/costforecast"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/providerkit"
	"github.com/jdpedrie/psmith/server/providers"
	_ "github.com/jdpedrie/psmith/server/providers/anthropic"
	_ "github.com/jdpedrie/psmith/server/providers/google"
	_ "github.com/jdpedrie/psmith/server/providers/openai"
	"github.com/jdpedrie/psmith/server/store"
)

// inlineTag is the rule the expiring_blocks plugin registers with no
// defaults set.
var inlineTag = []pluginapi.ExpiringRule{{Inline: true, After: -1}}

type options struct {
	turns, recapWords, bodyWords, systemWords, after int
	policies                                         []string
	pause                                            time.Duration
	coldAt                                           int
	blockAtEnd                                       bool
	// cache is how the provider under test caches, as the server would
	// resolve it for a conversation with cache activity.
	cache    costforecast.CachePolicy
	coldWait time.Duration
	dryRun   bool
	csvPath  string
	// out receives the per-turn lines and the report; nil means os.Stdout.
	out io.Writer
}

func (o options) stdout() io.Writer {
	if o.out == nil {
		return os.Stdout
	}
	return o.out
}

type rates struct{ input, read, write float64 } // USD per million; write 0 = bills at input

type turnResult struct {
	policy                       string
	turn                         int
	input, cacheRead, cacheWrite int
	costUSD                      float64
	strippedMessages             int
	reason                       string
	predictedTailTokens          int
}

func main() {
	os.Exit(exitCode(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr)))
}

// errUsage marks a flag error the FlagSet has already reported.
var errUsage = errors.New("usage")

// exitCode reports err the way the flag package's ExitOnError and log.Fatal
// do: 0 for -h, 2 for a bad flag, 1 with the error logged for anything else.
func exitCode(err error) int {
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	}
	log.Print(err)
	return 1
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("expiring-probe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsn := fs.String("dsn", os.Getenv("PSMITH_DSN"), "psmithd database (default $PSMITH_DSN)")
	username := fs.String("user", "", "psmith username that owns the provider")
	provider := fs.String("provider", "", "provider label or id")
	model := fs.String("model", "", "model id")
	o := options{out: stdout}
	fs.IntVar(&o.turns, "turns", 30, "turns to replay per policy")
	fs.IntVar(&o.recapWords, "recap-words", 300, "words in each reply's expiring block (about 1.3 tokens a word)")
	fs.IntVar(&o.bodyWords, "body-words", 230, "words in the rest of each reply")
	fs.IntVar(&o.systemWords, "system-words", 2500, "words in the system prompt; keep it above the provider's minimum cacheable prefix")
	fs.IntVar(&o.after, "after", 2, "block lifetime in later replies")
	policies := fs.String("policies", "never,eager,lazy", "comma-separated policies to run")
	fs.DurationVar(&o.pause, "pause", 0, "wait between turns")
	fs.BoolVar(&o.blockAtEnd, "block-at-end", false, "put the expiring block after the reply's text, as a choices block sits")
	fs.IntVar(&o.coldAt, "cold-at", 0, "let the cache lapse before this turn (0 = never)")
	fs.DurationVar(&o.coldWait, "cold-wait", 5*time.Minute+30*time.Second, "how long to wait at -cold-at; longer than the provider's cache lifetime")
	fs.BoolVar(&o.dryRun, "dry-run", false, "print the plan and a cost ceiling, send nothing")
	fs.StringVar(&o.csvPath, "csv", "", "also write per-turn results to this file")
	inPrice := fs.Float64("input-price", 0, "USD per million input tokens (default: the model's stored price)")
	readPrice := fs.Float64("cache-read-price", 0, "USD per million cached tokens")
	writePrice := fs.Float64("cache-write-price", 0, "USD per million cache-write tokens")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}
	o.policies = strings.Split(*policies, ",")

	if *dsn == "" || *username == "" || *provider == "" || *model == "" {
		fs.Usage()
		return errUsage
	}
	pool, err := pgxpool.New(ctx, *dsn)
	if err != nil {
		return fmt.Errorf("connect: %v", err)
	}
	defer pool.Close()
	q := store.New(pool)

	var providerID uuid.UUID
	if err := pool.QueryRow(ctx, `
		SELECT p.id FROM user_model_providers p JOIN users u ON u.id = p.user_id
		WHERE u.username = $1 AND (p.label ILIKE $2 OR p.id::text = $2)
		ORDER BY p.created_at LIMIT 1`, *username, *provider).Scan(&providerID); err != nil {
		return fmt.Errorf("find provider %q for user %q: %v", *provider, *username, err)
	}
	row, err := q.GetUserModelProvider(ctx, providerID)
	if err != nil {
		return fmt.Errorf("load provider: %v", err)
	}

	r := rates{input: *inPrice, read: *readPrice, write: *writePrice}
	if m, err := q.GetUserModel(ctx, store.GetUserModelParams{UserModelProviderID: row.ID, ModelID: *model}); err == nil {
		if r.input == 0 && m.InputPricePerMillion != nil {
			r.input = *m.InputPricePerMillion
		}
		if r.read == 0 && m.CacheReadPerMillion != nil {
			r.read = *m.CacheReadPerMillion
		}
		if r.write == 0 && m.CacheWritePerMillion != nil {
			r.write = *m.CacheWritePerMillion
		}
	}
	if r.input == 0 {
		return fmt.Errorf("no input price for %s; enable the model or pass -input-price", *model)
	}
	if r.read == 0 {
		r.read = r.input
	}

	perReply := float64(o.recapWords+o.bodyWords) * 1.3
	ceilingTokens := float64(o.turns)*float64(o.systemWords)*1.3 + perReply*float64(o.turns*(o.turns-1))/2
	uncached := r.input
	if r.write > uncached {
		uncached = r.write
	}
	// LastCacheTokens: the probe's turns all follow a cached one.
	o.cache = costforecast.PolicyFor(costforecast.CacheFacts{ProviderType: row.Type, LastCacheTokens: 1})
	fmt.Fprintf(stdout, "provider %s (%s), model %s\n", row.Label, row.Type, *model)
	fmt.Fprintf(stdout, "cache: marker-only %v, free tail %d tokens\n", o.cache.MarkerOnly, o.cache.FreeTailTokens)
	fmt.Fprintf(stdout, "rates per million: input $%.4g, cache read $%.4g, cache write $%.4g\n", r.input, r.read, r.write)
	fmt.Fprintf(stdout, "%d turns x %d policies; each reply is a %d-word block (after=%d) plus %d words\n",
		o.turns, len(o.policies), o.recapWords, o.after, o.bodyWords)
	fmt.Fprintf(stdout, "cost ceiling if nothing caches: $%.2f. With caching expect roughly a fifth of that.\n\n",
		ceilingTokens*uncached/1e6*float64(len(o.policies)))
	if o.dryRun {
		return nil
	}

	cipher, err := loadCipher()
	if err != nil {
		return fmt.Errorf("master key: %v", err)
	}
	opener := providerkit.Opener{
		Queries: q, Cipher: cipher,
		Deps: providers.Deps{Catalog: modelmeta.NewLiveCatalog(nil), Logger: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))},
	}
	driver, err := opener.Build(ctx, row)
	if err != nil {
		return fmt.Errorf("build driver: %v", err)
	}
	stateless, ok := driver.(providers.StatelessProvider)
	if !ok {
		return fmt.Errorf("driver %s is a harness; it holds its own transcript and has nothing to strip", row.Type)
	}

	var all []turnResult
	for _, policy := range o.policies {
		results, err := runPolicy(ctx, stateless, *model, strings.TrimSpace(policy), o, r)
		all = append(all, results...)
		if err != nil {
			log.Printf("policy %s stopped: %v", policy, err)
		}
	}
	report(all, o, r)
	if o.csvPath != "" {
		if err := writeCSV(o.csvPath, all); err != nil {
			return fmt.Errorf("write csv: %v", err)
		}
	}
	return nil
}

func loadCipher() (crypto.Cipher, error) {
	key, _, err := crypto.LoadKey()
	if err != nil {
		return nil, err
	}
	if key == nil {
		return crypto.Nop{}, nil
	}
	return crypto.NewAESGCM(key)
}

var vocabulary = strings.Fields(`amber anchor archive basin beacon bramble canyon cedar cipher cobalt copper
	current delta drift ember engine fathom ferry field flint garden glacier granite harbor hollow horizon
	island jasper kettle lantern ledger lichen marble meadow mirror needle north orchard otter paper pebble
	quarry quiet radio raven ridge river saddle signal silver spruce station stone summit timber tunnel
	valley velvet vessel violet walnut water willow window winter yarrow zephyr`)

func words(rng *rand.Rand, n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(vocabulary[rng.Intn(len(vocabulary))])
	}
	return sb.String()
}

// runPolicy replays the conversation under one policy. The nonce opens the
// system prompt so no two runs share a cached prefix.
func runPolicy(ctx context.Context, driver providers.StatelessProvider, model, policy string, o options, r rates) ([]turnResult, error) {
	if policy != "never" && policy != "eager" && policy != "lazy" {
		return nil, fmt.Errorf("unknown policy %q", policy)
	}
	nonce := uuid.NewString()
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	system := "Run " + nonce + ". This is a billing probe. Whatever follows, reply with the single word OK.\n\n" + words(rng, o.systemWords)

	// The stored conversation, grown one reply per turn. Entry 2k is a user
	// message and 2k+1 the reply to it.
	var chain []pluginapi.ChainMessage
	maxOut := 32
	conversationID := uuid.NewString()
	var out []turnResult
	lastPrompt := 0

	for turn := 1; turn <= o.turns; turn++ {
		chain = append(chain, pluginapi.ChainMessage{Content: fmt.Sprintf("Turn %d. Continue.", turn)})

		cold := o.coldAt > 0 && turn == o.coldAt
		if cold {
			fmt.Fprintf(o.stdout(), "%-5s waiting %s for the cache to lapse\n", policy, o.coldWait)
			time.Sleep(o.coldWait)
		}
		res := turnResult{policy: policy, turn: turn}
		pending := pluginapi.FindExpiredOnChain(chain, inlineTag)
		res.predictedTailTokens = pending.TailBytes / costforecast.CharsPerToken
		strip := false
		switch {
		case len(pending.Messages) == 0 || policy == "never":
		case policy == "eager":
			strip, res.reason = true, "eager"
		default:
			// Turns run back to back, so the cache the last turn wrote is
			// live everywhere but the -cold-at turn.
			f := costforecast.Forecast{
				Available: true, InputPerMillion: r.input, CacheReadPerMillion: &r.read,
				CacheMarkerOnly: o.cache.MarkerOnly, CacheFreeTailTokens: o.cache.FreeTailTokens,
				CachedTokens: lastPrompt,
			}
			if !cold {
				expires := time.Now().Add(time.Minute)
				f.CacheExpiresAt = &expires
			}
			if r.write > 0 {
				f.CacheWritePerMillion = &r.write
			}
			d := costforecast.ShouldStripExpired(f,
				(pending.ExpiredBytes+costforecast.CharsPerToken-1)/costforecast.CharsPerToken, res.predictedTailTokens)
			strip, res.reason = d.Strip, string(d.Reason)
		}
		if strip {
			for i, idx := range pending.Messages {
				age := pending.Ages[i]
				chain[idx].StrippedAge = &age
			}
			res.strippedMessages = len(pending.Messages)
		}

		wire := []providers.WireMessage{{Role: "system", Content: system}}
		for _, m := range chain {
			role, content := "user", m.Content
			if m.Reply {
				role = "assistant"
				if m.StrippedAge != nil {
					content = pluginapi.StripExpiringBlocks(content, inlineTag, int(*m.StrippedAge))
				}
			}
			wire = append(wire, providers.WireMessage{Role: role, Content: content})
		}

		usage, err := send(ctx, driver, providers.SendRequest{
			ModelID: model, Messages: wire, ConversationID: conversationID,
			Settings: providers.CallSettings{MaxOutputTokens: &maxOut},
		})
		if err != nil {
			return out, fmt.Errorf("turn %d: %w", turn, err)
		}
		res.input, res.cacheRead, res.cacheWrite = deref(usage.InputTokens), deref(usage.CacheReadTokens), deref(usage.CacheWriteTokens)
		res.costUSD = r.cost(res)
		lastPrompt = res.input + res.cacheRead + res.cacheWrite
		out = append(out, res)
		fmt.Fprintf(o.stdout(), "%-5s turn %2d  input %6d  read %6d  write %6d  $%.5f  %s\n",
			policy, turn, res.input, res.cacheRead, res.cacheWrite, res.costUSD, stripNote(res))

		block := fmt.Sprintf("<expires after=\"%d\">\nStatus %d: %s\n</expires>", o.after, turn, words(rng, o.recapWords))
		body := fmt.Sprintf("Scene %d. %s", turn, words(rng, o.bodyWords))
		content := block + "\n\n" + body
		if o.blockAtEnd {
			content = body + "\n\n" + block
		}
		chain = append(chain, pluginapi.ChainMessage{Reply: true, Content: content})
		if o.pause > 0 {
			time.Sleep(o.pause)
		}
	}
	return out, nil
}

func stripNote(r turnResult) string {
	if r.strippedMessages > 0 {
		return fmt.Sprintf("stripped %d (%s), predicted re-bill %d tokens", r.strippedMessages, r.reason, r.predictedTailTokens)
	}
	if r.reason != "" {
		return r.reason
	}
	return ""
}

func (r rates) cost(t turnResult) float64 {
	write := r.write
	if write == 0 {
		write = r.input
	}
	return (float64(t.input)*r.input + float64(t.cacheRead)*r.read + float64(t.cacheWrite)*write) / 1e6
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// retryWait is how long send pauses before trying a failed turn again.
var retryWait = 5 * time.Second

// send retries a failed turn twice. One dropped stream would otherwise end a
// policy and leave the other two with nothing to compare against.
func send(ctx context.Context, driver providers.StatelessProvider, req providers.SendRequest) (providers.Usage, error) {
	var usage providers.Usage
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			log.Printf("retrying after: %v", err)
			select {
			case <-ctx.Done():
				return usage, ctx.Err()
			case <-time.After(retryWait):
			}
		}
		if usage, err = sendOnce(ctx, driver, req); err == nil {
			return usage, nil
		}
	}
	return usage, err
}

func sendOnce(ctx context.Context, driver providers.StatelessProvider, req providers.SendRequest) (providers.Usage, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	ch, err := driver.Send(ctx, req)
	if err != nil {
		return providers.Usage{}, err
	}
	var usage providers.Usage
	seen := false
	var sendErr error
	for c := range ch {
		switch c.Type {
		case providers.ChunkUsage:
			var u providers.Usage
			if err := json.Unmarshal(c.Payload, &u); err == nil {
				// A stream can report usage more than once; later reports
				// carry the final figures, and fields a later one omits
				// keep their earlier value.
				mergeUsage(&usage, u)
				seen = true
			}
		case providers.ChunkError:
			sendErr = errors.New(string(c.Payload))
		}
	}
	if sendErr != nil {
		return usage, sendErr
	}
	if !seen {
		return usage, errors.New("the provider reported no usage")
	}
	return usage, nil
}

func mergeUsage(dst *providers.Usage, u providers.Usage) {
	if u.InputTokens != nil {
		dst.InputTokens = u.InputTokens
	}
	if u.CacheReadTokens != nil {
		dst.CacheReadTokens = u.CacheReadTokens
	}
	if u.CacheWriteTokens != nil {
		dst.CacheWriteTokens = u.CacheWriteTokens
	}
	if u.OutputTokens != nil {
		dst.OutputTokens = u.OutputTokens
	}
}

func report(all []turnResult, o options, r rates) {
	out := o.stdout()
	type total struct {
		input, read, write, turns, strips int
		cost                              float64
	}
	totals := map[string]*total{}
	for _, t := range all {
		tt := totals[t.policy]
		if tt == nil {
			tt = &total{}
			totals[t.policy] = tt
		}
		tt.input += t.input
		tt.read += t.cacheRead
		tt.write += t.cacheWrite
		tt.cost += t.costUSD
		tt.turns++
		if t.strippedMessages > 0 {
			tt.strips++
		}
	}
	fmt.Fprintln(out, "\npolicy  turns  strips   uncached     cached    written   input cost")
	for _, p := range o.policies {
		p = strings.TrimSpace(p)
		if tt := totals[p]; tt != nil {
			fmt.Fprintf(out, "%-6s  %5d  %6d  %9d  %9d  %9d   $%.5f\n", p, tt.turns, tt.strips, tt.input, tt.read, tt.write, tt.cost)
		}
	}

	// Running totals show where a policy overtakes "never", if it does.
	running := map[string]float64{}
	byTurn := map[int]map[string]float64{}
	for _, t := range all {
		running[t.policy] += t.costUSD
		if byTurn[t.turn] == nil {
			byTurn[t.turn] = map[string]float64{}
		}
		byTurn[t.turn][t.policy] = running[t.policy]
	}
	for _, p := range []string{"eager", "lazy"} {
		if totals[p] == nil || totals["never"] == nil {
			continue
		}
		ahead := 0
		for turn := 1; turn <= o.turns; turn++ {
			row := byTurn[turn]
			if _, ok := row[p]; !ok {
				break
			}
			if row[p] < row["never"] {
				if ahead == 0 {
					ahead = turn
				}
			} else {
				ahead = 0
			}
		}
		if ahead > 0 {
			fmt.Fprintf(out, "%s is cheaper than never from turn %d on (cumulative)\n", p, ahead)
		} else {
			fmt.Fprintf(out, "%s never gets ahead of never within %d turns (cumulative)\n", p, o.turns)
		}
	}
}

func writeCSV(path string, all []turnResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"policy", "turn", "input_tokens", "cache_read_tokens", "cache_write_tokens", "cost_usd", "stripped_messages", "reason", "predicted_tail_tokens"})
	for _, t := range all {
		_ = w.Write([]string{t.policy, strconv.Itoa(t.turn), strconv.Itoa(t.input), strconv.Itoa(t.cacheRead), strconv.Itoa(t.cacheWrite),
			strconv.FormatFloat(t.costUSD, 'f', 6, 64), strconv.Itoa(t.strippedMessages), t.reason, strconv.Itoa(t.predictedTailTokens)})
	}
	w.Flush()
	return w.Error()
}
