package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/claudesdk"
	"github.com/jdpedrie/psmith/server/providers"
)

func TestNew_ConfigAndIdentity(t *testing.T) {
	if _, err := New(providers.Deps{}, json.RawMessage(`{"cli_path":`)); err == nil || !strings.HasPrefix(err.Error(), "claudecode: parse config: ") {
		t.Errorf("err=%v, want a parse error", err)
	}

	for cfg, want := range map[string]int{``: 1, `{}`: 1, `{"max_turns":-3}`: 1, `{"max_turns":4}`: 4} {
		p, err := New(providers.Deps{}, json.RawMessage(cfg))
		if err != nil {
			t.Fatalf("New(%q): %v", cfg, err)
		}
		if got := p.(*Driver).cfg.MaxTurns; got != want {
			t.Errorf("config %q: MaxTurns=%d want %d", cfg, got, want)
		}
	}

	p, _ := New(providers.Deps{}, nil)
	if p.Type() != "claude-code-subprocess" || !p.Stateful() || !providers.IsStateful("claude-code-subprocess") {
		t.Errorf("Type=%q Stateful=%v", p.Type(), p.Stateful())
	}
	if got := p.RenderThinkingToText(json.RawMessage(`[{"type":"thinking","thinking":"x"}]`)); got != "" {
		t.Errorf("RenderThinkingToText=%q want empty", got)
	}
}

func TestStartSession_NeedsAModel(t *testing.T) {
	p, _ := New(providers.Deps{}, nil)
	d := p.(*Driver)
	h, err := d.StartSession(context.Background(), "", providers.SessionConfig{})
	if err == nil || err.Error() != "claudecode: modelID is required" {
		t.Errorf("handle=%q err=%v", h, err)
	}
	if _, err := d.StartSession(context.Background(), "a:b", providers.SessionConfig{}); err == nil || !strings.Contains(err.Error(), "must not contain ':'") {
		t.Errorf("colon model err=%v", err)
	}
	if len(d.pending) != 0 {
		t.Error("a rejected StartSession left provisional state behind")
	}
}

func TestResolveHandle_Malformed(t *testing.T) {
	p, _ := New(providers.Deps{}, nil)
	d := p.(*Driver)
	for _, h := range []string{durablePrefix + "modelonly", durablePrefix + ":sid", durablePrefix + "model:"} {
		if _, err := d.resolveHandle(h); err == nil || !strings.Contains(err.Error(), "malformed session handle") {
			t.Errorf("resolveHandle(%q) err=%v", h, err)
		}
	}
	// Session ids may themselves contain colons; only the first splits.
	got, err := d.resolveHandle(durablePrefix + "opus:a:b")
	if err != nil || got.model != "opus" || got.resumeID != "a:b" {
		t.Errorf("setup=%+v err=%v", got, err)
	}
}

func TestSendInSession_RejectsBeforeSpawning(t *testing.T) {
	p, _ := New(providers.Deps{}, json.RawMessage(`{"cli_path":"/nonexistent/claude"}`))
	d := p.(*Driver)
	cases := []struct {
		handle string
		msg    providers.WireMessage
		want   string
	}{
		{encodeHandle("m", "s"), providers.WireMessage{Role: "assistant", Content: "x"}, `only user messages can be sent in-session (got role "assistant")`},
		{encodeHandle("m", "s"), providers.WireMessage{Role: "user"}, "claudecode: empty message"},
		{"bogus", providers.WireMessage{Role: "user", Content: "x"}, "unrecognized session handle"},
	}
	for _, tc := range cases {
		ch, err := d.SendInSession(context.Background(), tc.handle, tc.msg, providers.CallSettings{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("err=%v want %q", err, tc.want)
		}
		if ch != nil {
			t.Error("rejected send returned a channel")
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The CLI's stderr reaches the logger at debug, and a result with no
// assistant messages before it still yields its text.
func TestSendInSession_StderrIsLoggedAndResultTextBackfills(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "claude")
	script := `#!/bin/bash
echo "cli warning: something" >&2
printf '{"type":"system","subtype":"init","session_id":"s1"}\n'
printf '{"type":"result","subtype":"success","duration_ms":1,"duration_api_ms":1,"is_error":false,"num_turns":1,"session_id":"s1","result":"only in result"}\n'
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	cfg, _ := json.Marshal(Config{CLIPath: fake})
	p, err := New(providers.Deps{
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	d := p.(*Driver)
	h, err := d.StartSession(context.Background(), "haiku", providers.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := d.SendInSession(context.Background(), h, providers.WireMessage{Role: "user", Content: "hi"}, providers.CallSettings{})
	if err != nil {
		t.Fatalf("SendInSession: %v", err)
	}
	r := drain(t, ch)
	if r.text != "only in result" || r.handle != encodeHandle("haiku", "s1") || !r.gotDone || r.errMsg != "" {
		t.Errorf("turn=%+v", r)
	}
	if r.usage != nil {
		t.Errorf("usage chunk emitted for a result that carried none: %+v", r.usage)
	}

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), "cli warning: something") {
		if time.Now().After(deadline) {
			t.Fatalf("stderr never reached the logger: %q", logs.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "level=DEBUG") || !strings.Contains(logs.String(), "claudecode: cli stderr") {
		t.Errorf("log=%q", logs.String())
	}
}

type step struct {
	msg claudesdk.Message
	err error
}

type scriptedIter struct {
	steps []step
	i     int
}

func (s *scriptedIter) Next(context.Context) (claudesdk.Message, error) {
	if s.i >= len(s.steps) {
		return nil, io.EOF
	}
	st := s.steps[s.i]
	s.i++
	return st.msg, st.err
}

func (s *scriptedIter) Close() error { return nil }

type chunkView struct {
	Type    providers.ChunkType
	Payload string
}

func assistant(blocks ...claudesdk.ContentBlock) step {
	return step{msg: &claudesdk.AssistantMessage{Content: blocks}}
}

func text(s string) claudesdk.ContentBlock { return &claudesdk.TextBlock{Text: s} }

func strp(s string) *string { return &s }

func runPump(t *testing.T, d *Driver, setup turnSetup, steps ...step) []chunkView {
	t.Helper()
	out := make(chan providers.Chunk, 16)
	d.pump(context.Background(), out, &scriptedIter{steps: steps}, setup)
	close(out)
	var got []chunkView
	for c := range out {
		got = append(got, chunkView{c.Type, string(c.Payload)})
	}
	return got
}

func TestPump_Translation(t *testing.T) {
	newD := func() *Driver {
		p, _ := New(providers.Deps{}, nil)
		return p.(*Driver)
	}
	setup := turnSetup{model: "opus"}

	t.Run("text blocks join, other blocks and messages are skipped", func(t *testing.T) {
		got := runPump(t, newD(), setup,
			step{msg: &claudesdk.SystemMessage{Subtype: "init"}},
			assistant(&claudesdk.ThinkingBlock{Thinking: "hidden"}),
			assistant(text("a"), &claudesdk.ThinkingBlock{Thinking: "hidden"}, text("b")),
			step{msg: &claudesdk.ResultMessage{SessionID: "s9", Result: strp("ab"), Usage: &map[string]any{
				"input_tokens": float64(11), "output_tokens": float64(7),
				"cache_read_input_tokens": float64(3), "cache_creation_input_tokens": float64(2),
				"service_tier": "standard",
			}}},
		)
		if len(got) != 4 {
			t.Fatalf("chunks=%+v", got)
		}
		want := []chunkView{
			{providers.ChunkText, `{"text":"ab"}`},
			{providers.ChunkSessionHandle, `{"session_id":"` + encodeHandle("opus", "s9") + `"}`},
		}
		if !reflect.DeepEqual(got[:2], want) || got[2].Type != providers.ChunkUsage || got[3] != (chunkView{providers.ChunkDone, `{}`}) {
			t.Errorf("chunks=%+v", got)
		}
		var u providers.Usage
		if err := json.Unmarshal([]byte(got[2].Payload), &u); err != nil {
			t.Fatal(err)
		}
		if *u.InputTokens != 11 || *u.OutputTokens != 7 || *u.CacheReadTokens != 3 || *u.CacheWriteTokens != 2 || *u.FinishReason != "end_turn" {
			t.Errorf("usage=%s", got[2].Payload)
		}
		if !strings.Contains(string(u.ProviderRaw), `"service_tier":"standard"`) {
			t.Errorf("provider_raw=%s should keep the CLI's blob", u.ProviderRaw)
		}
	})

	t.Run("usage with no recognised counters still reports", func(t *testing.T) {
		got := runPump(t, newD(), setup,
			step{msg: &claudesdk.ResultMessage{Usage: &map[string]any{"input_tokens": "eleven"}}},
		)
		if len(got) != 2 || got[0].Type != providers.ChunkUsage || got[1].Type != providers.ChunkDone {
			t.Fatalf("chunks=%+v, want usage and done with no handle for an empty session id", got)
		}
		var u providers.Usage
		_ = json.Unmarshal([]byte(got[0].Payload), &u)
		if u.InputTokens != nil || u.OutputTokens != nil || u.CacheReadTokens != nil || u.CacheWriteTokens != nil {
			t.Errorf("non-numeric counters were reported: %s", got[0].Payload)
		}
	})

	t.Run("unmarshalable usage is dropped", func(t *testing.T) {
		got := runPump(t, newD(), setup,
			step{msg: &claudesdk.ResultMessage{Usage: &map[string]any{"bad": make(chan int)}}},
		)
		if !reflect.DeepEqual(got, []chunkView{{providers.ChunkDone, `{}`}}) {
			t.Errorf("chunks=%+v", got)
		}
	})

	t.Run("error result without text", func(t *testing.T) {
		for _, res := range []*string{nil, strp("")} {
			got := runPump(t, newD(), setup, assistant(text("par")),
				step{msg: &claudesdk.ResultMessage{IsError: true, SessionID: "dead", Result: res}})
			want := []chunkView{
				{providers.ChunkText, `{"text":"par"}`},
				{providers.ChunkError, `{"message":"claudecode: harness reported an error"}`},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("chunks=%+v", got)
			}
		}
	})

	t.Run("stream ends without a result", func(t *testing.T) {
		for _, end := range []error{io.EOF, claudesdk.ErrNoMoreMessages} {
			got := runPump(t, newD(), setup, assistant(text("par")), step{err: end})
			want := []chunkView{
				{providers.ChunkText, `{"text":"par"}`},
				{providers.ChunkError, `{"message":"claudecode: stream ended without a result message"}`},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%v: chunks=%+v", end, got)
			}
		}
	})

	t.Run("iterator failure", func(t *testing.T) {
		d := newD()
		prov, _ := d.StartSession(context.Background(), "opus", providers.SessionConfig{})
		got := runPump(t, d, turnSetup{model: "opus", fromHandle: prov}, step{err: errors.New("cli exited 2")})
		if !reflect.DeepEqual(got, []chunkView{{providers.ChunkError, `{"message":"cli exited 2"}`}}) {
			t.Errorf("chunks=%+v", got)
		}
		if _, err := d.resolveHandle(prov); err != nil {
			t.Errorf("a failed first turn consumed the provisional handle: %v", err)
		}
	})
}

// With the consumer gone, the pump stops at whichever chunk it cannot
// deliver.
func TestPump_StopsWhenTheConsumerIsGone(t *testing.T) {
	result := step{msg: &claudesdk.ResultMessage{SessionID: "s", Result: strp("r"), Usage: &map[string]any{"input_tokens": float64(1)}}}
	cases := []struct {
		name  string
		steps []step
		read  []providers.ChunkType // read these, then walk away
	}{
		{"at assistant text", []step{assistant(text("a")), result}, nil},
		{"at backfilled result text", []step{result}, nil},
		{"at handle", []step{result}, []providers.ChunkType{providers.ChunkText}},
		{"at usage", []step{result}, []providers.ChunkType{providers.ChunkText, providers.ChunkSessionHandle}},
		{"at done", []step{result}, []providers.ChunkType{providers.ChunkText, providers.ChunkSessionHandle, providers.ChunkUsage}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := New(providers.Deps{}, nil)
			d := p.(*Driver)
			prov, _ := d.StartSession(context.Background(), "opus", providers.SessionConfig{})
			iter := &scriptedIter{steps: tc.steps}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := make(chan providers.Chunk)
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				d.pump(ctx, out, iter, turnSetup{model: "opus", fromHandle: prov})
			}()

			handleDelivered := false
			for _, want := range tc.read {
				select {
				case c := <-out:
					if c.Type != want {
						t.Fatalf("read %q, want %q", c.Type, want)
					}
					handleDelivered = handleDelivered || c.Type == providers.ChunkSessionHandle
				case <-time.After(5 * time.Second):
					t.Fatalf("no %q chunk", want)
				}
			}
			cancel()
			select {
			case <-returned:
			case <-time.After(5 * time.Second):
				t.Fatal("pump kept running after its consumer left")
			}

			_, err := d.resolveHandle(prov)
			if handleDelivered == (err == nil) {
				t.Errorf("handle delivered=%v but provisional resolve err=%v", handleDelivered, err)
			}
		})
	}
}
