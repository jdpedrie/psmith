package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/codexsdk"
	"github.com/jdpedrie/psmith/server/providers"
)

func TestNew_ConfigAndIdentity(t *testing.T) {
	if _, err := New(providers.Deps{}, json.RawMessage(`{"cli_path":`)); err == nil || !strings.HasPrefix(err.Error(), "codex: parse config: ") {
		t.Errorf("err=%v, want a parse error", err)
	}

	p, err := providers.Build("codex-app-server", providers.Deps{}, nil)
	if err != nil {
		t.Fatalf("Build with no config: %v", err)
	}
	if p.Type() != "codex-app-server" {
		t.Errorf("Type=%q", p.Type())
	}
	if !p.Stateful() || !providers.IsStateful("codex-app-server") {
		t.Error("codex holds the transcript and must report stateful")
	}
	if got := p.RenderThinkingToText(json.RawMessage(`[{"text":"x"}]`)); got != "" {
		t.Errorf("RenderThinkingToText=%q want empty", got)
	}
	models, err := p.DiscoverModels(context.Background())
	if err != nil || models != nil {
		t.Errorf("DiscoverModels=%v, %v; want nothing", models, err)
	}
	if _, ok := p.(providers.StatefulProvider); !ok {
		t.Error("driver does not implement StatefulProvider")
	}
	if err := p.(*Driver).Close(); err != nil {
		t.Errorf("Close on a driver that never started a subprocess: %v", err)
	}
}

func TestStartSession_NeedsAModel(t *testing.T) {
	d := newDriver(t, `{}`)
	h, err := d.StartSession(context.Background(), "", providers.SessionConfig{})
	if err == nil || err.Error() != "codex: modelID is required" {
		t.Errorf("handle=%q err=%v", h, err)
	}
	if len(d.pending) != 0 {
		t.Error("a rejected StartSession left provisional state behind")
	}
}

func TestSendInSession_UnknownHandleNeverSpawns(t *testing.T) {
	d := newDriver(t, `{"cli_path":"/nonexistent/codex"}`)
	_, err := d.SendInSession(context.Background(), "bogus",
		providers.WireMessage{Role: "user", Content: "hi"}, providers.CallSettings{})
	if err == nil || !strings.Contains(err.Error(), "unrecognized session handle") {
		t.Errorf("err=%v", err)
	}
	if d.client != nil {
		t.Error("a bad handle started the app-server")
	}
}

func TestSendInSession_MissingBinary(t *testing.T) {
	d := newDriver(t, `{"cli_path":"/nonexistent/codex"}`)
	ch, err := d.SendInSession(context.Background(), encodeHandle("m", "th", "t"),
		providers.WireMessage{Role: "user", Content: "hi"}, providers.CallSettings{})
	if err == nil || !strings.HasPrefix(err.Error(), "codex: start app-server: ") {
		t.Fatalf("err=%v", err)
	}
	if ch != nil {
		t.Error("failed send returned a channel")
	}
	if d.client != nil {
		t.Error("a failed start was cached as the shared client")
	}
}

// failingServer rejects the method named in $CODEX_FAIL_METHOD and greets
// on stderr.
const failingServer = `package main

import ("bufio";"encoding/json";"fmt";"os")

func main() {
	fail := os.Getenv("CODEX_FAIL_METHOD")
	fmt.Fprintln(os.Stderr, "warming up")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			ID     int64  ` + "`json:\"id\"`" + `
			Method string ` + "`json:\"method\"`" + `
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil { continue }
		switch {
		case req.Method == fail:
			fmt.Printf("{\"id\":%d,\"error\":{\"code\":-32000,\"message\":\"denied by test\"}}\n", req.ID)
		case req.Method == "thread/start" || req.Method == "thread/fork":
			fmt.Printf("{\"id\":%d,\"result\":{\"thread\":{\"id\":\"th-1\"}}}\n", req.ID)
		default:
			fmt.Printf("{\"id\":%d,\"result\":{}}\n", req.ID)
		}
	}
}
`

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

func TestSendInSession_UpstreamRejections(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(failingServer), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "codex")
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("build fake: %v\n%s", err, out)
	}

	cases := []struct {
		failMethod  string
		provisional bool
		wantPrefix  string
	}{
		{"initialize", false, "codex: start app-server: "},
		{"thread/start", true, "codex: start thread: "},
		{"thread/fork", false, `codex: fork thread th-parent at turn "turn-3": `},
		{"turn/start", false, "codex: start turn: "},
	}
	for _, tc := range cases {
		t.Run(tc.failMethod, func(t *testing.T) {
			t.Setenv("CODEX_FAIL_METHOD", tc.failMethod)
			logs := &syncBuffer{}
			p, err := New(providers.Deps{
				Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			}, json.RawMessage(`{"cli_path":`+strconv.Quote(bin)+`}`))
			if err != nil {
				t.Fatal(err)
			}
			d := p.(*Driver)
			defer d.Close()

			handle := encodeHandle("m", "th-parent", "turn-3")
			if tc.provisional {
				if handle, err = d.StartSession(context.Background(), "m", providers.SessionConfig{}); err != nil {
					t.Fatal(err)
				}
			}
			ch, err := d.SendInSession(context.Background(), handle,
				providers.WireMessage{Role: "user", Content: "hi"}, providers.CallSettings{})
			if err == nil || !strings.HasPrefix(err.Error(), tc.wantPrefix) || !strings.Contains(err.Error(), "denied by test") {
				t.Fatalf("err=%v, want prefix %q carrying the upstream message", err, tc.wantPrefix)
			}
			if ch != nil {
				t.Error("failed send returned a channel")
			}
			if tc.failMethod == "turn/start" {
				first := d.client
				_, err := d.SendInSession(context.Background(), handle,
					providers.WireMessage{Role: "user", Content: "again"}, providers.CallSettings{})
				if err == nil || !strings.HasPrefix(err.Error(), tc.wantPrefix) {
					t.Errorf("second send err=%v", err)
				}
				if first == nil || d.client != first {
					t.Error("second send did not reuse the running app-server")
				}
			}
			if tc.provisional {
				if _, err := d.resolveHandle(handle); err != nil {
					t.Errorf("a turn that never started consumed the provisional handle: %v", err)
				}
			}

			deadline := time.Now().Add(5 * time.Second)
			for !strings.Contains(logs.String(), "warming up") {
				if time.Now().After(deadline) {
					t.Fatalf("app-server stderr never reached the logger: %q", logs.String())
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !strings.Contains(logs.String(), "level=DEBUG") {
				t.Errorf("stderr should log at debug: %q", logs.String())
			}
		})
	}
}

type chunkView struct {
	Type    providers.ChunkType
	Payload string
}

func runPump(t *testing.T, ctx context.Context, d *Driver, setup turnSetup, events ...codexsdk.Event) []chunkView {
	t.Helper()
	in := make(chan codexsdk.Event, len(events))
	for _, e := range events {
		in <- e
	}
	close(in)
	out := make(chan providers.Chunk, 16)
	d.pump(ctx, out, in, setup, "th-9")
	close(out)
	var got []chunkView
	for c := range out {
		got = append(got, chunkView{c.Type, string(c.Payload)})
	}
	return got
}

func TestPump_TranslatesATurn(t *testing.T) {
	d := newDriver(t, `{}`)
	prov, err := d.StartSession(context.Background(), "gpt-x", providers.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	got := runPump(t, context.Background(), d, turnSetup{model: "gpt-x", fromHandle: prov},
		codexsdk.Event{Kind: codexsdk.EventThinking, Text: "hmm", TurnID: "turn-1"},
		codexsdk.Event{Kind: codexsdk.EventText, Text: "hello", TurnID: "turn-2"},
		codexsdk.Event{Kind: codexsdk.EventUsage, Usage: codexsdk.Usage{InputTokens: 9, CachedInputTokens: 4, OutputTokens: 3, ReasoningTokens: 2}},
		codexsdk.Event{Kind: codexsdk.EventDone},
	)
	if len(got) != 5 {
		t.Fatalf("chunks=%+v", got)
	}
	want := []chunkView{
		{providers.ChunkThinking, `{"text":"hmm"}`},
		{providers.ChunkText, `{"text":"hello"}`},
		// The last turn id seen names the fork point for the next message.
		{providers.ChunkSessionHandle, `{"session_id":"codex-v1:gpt-x:th-9:turn-2"}`},
	}
	if !reflect.DeepEqual(got[:3], want) {
		t.Errorf("chunks=%+v\nwant %+v", got[:3], want)
	}
	if got[3].Type != providers.ChunkUsage || got[4] != (chunkView{providers.ChunkDone, `{}`}) {
		t.Errorf("tail=%+v, want usage then done", got[3:])
	}
	var u providers.Usage
	if err := json.Unmarshal([]byte(got[3].Payload), &u); err != nil {
		t.Fatal(err)
	}
	if *u.InputTokens != 9 || *u.OutputTokens != 3 || *u.CacheReadTokens != 4 || *u.ReasoningTokens != 2 || *u.FinishReason != "end_turn" {
		t.Errorf("usage=%s", got[3].Payload)
	}
	if _, err := d.resolveHandle(prov); err == nil {
		t.Error("provisional handle survived the turn that superseded it")
	}
}

func TestPump_NoUsageStillTerminates(t *testing.T) {
	got := runPump(t, context.Background(), newDriver(t, `{}`), turnSetup{model: "m"},
		codexsdk.Event{Kind: codexsdk.EventText, Text: "x"},
	)
	want := []chunkView{
		{providers.ChunkText, `{"text":"x"}`},
		{providers.ChunkSessionHandle, `{"session_id":"codex-v1:m:th-9:"}`},
		{providers.ChunkDone, `{}`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("chunks=%+v\nwant %+v", got, want)
	}
}

// A failed turn must not hand out a handle: the next message would fork
// from a broken point.
func TestPump_ErrorEmitsNoHandle(t *testing.T) {
	d := newDriver(t, `{}`)
	prov, _ := d.StartSession(context.Background(), "m", providers.SessionConfig{})
	got := runPump(t, context.Background(), d, turnSetup{model: "m", fromHandle: prov},
		codexsdk.Event{Kind: codexsdk.EventText, Text: "par", TurnID: "turn-1"},
		codexsdk.Event{Kind: codexsdk.EventError, Err: "model overloaded"},
		codexsdk.Event{Kind: codexsdk.EventUsage, Usage: codexsdk.Usage{InputTokens: 1}},
		codexsdk.Event{Kind: codexsdk.EventDone},
	)
	want := []chunkView{
		{providers.ChunkText, `{"text":"par"}`},
		{providers.ChunkError, `{"message":"model overloaded"}`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("chunks=%+v\nwant %+v", got, want)
	}
	if _, err := d.resolveHandle(prov); err != nil {
		t.Errorf("a failed first turn consumed the provisional handle: %v", err)
	}
}

// With the consumer gone, the pump stops at whichever chunk it cannot
// deliver, and a provisional handle whose replacement never reached the
// caller stays valid. The channel is unbuffered and the consumer cancels
// after reading `read` chunks, so ctx.Done is the only ready select case
// at the chunk under test.
func TestPump_StopsWhenTheConsumerIsGone(t *testing.T) {
	usage := codexsdk.Event{Kind: codexsdk.EventUsage, Usage: codexsdk.Usage{InputTokens: 1}}

	cases := []struct {
		name   string
		events []codexsdk.Event
		want   []providers.ChunkType
	}{
		{"at text", []codexsdk.Event{{Kind: codexsdk.EventText, Text: "a"}, {Kind: codexsdk.EventText, Text: "b"}}, nil},
		{"at thinking", []codexsdk.Event{{Kind: codexsdk.EventThinking, Text: "a"}}, nil},
		{"at error", []codexsdk.Event{{Kind: codexsdk.EventError, Err: "x"}}, nil},
		{"at handle", []codexsdk.Event{usage}, nil},
		{"at usage", []codexsdk.Event{usage}, []providers.ChunkType{providers.ChunkSessionHandle}},
		{"at done", []codexsdk.Event{usage}, []providers.ChunkType{providers.ChunkSessionHandle, providers.ChunkUsage}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d := newDriver(t, `{}`)
			prov, _ := d.StartSession(ctx, "m", providers.SessionConfig{})

			in := make(chan codexsdk.Event, len(tc.events))
			for _, e := range tc.events {
				in <- e
			}
			close(in)
			out := make(chan providers.Chunk)
			typesCh := make(chan []providers.ChunkType, 1)
			go func() {
				var types []providers.ChunkType
				for range tc.want {
					types = append(types, (<-out).Type)
				}
				cancel()
				typesCh <- types
			}()
			d.pump(ctx, out, in, turnSetup{model: "m", fromHandle: prov}, "th-9")

			if types := <-typesCh; !reflect.DeepEqual(types, tc.want) {
				t.Errorf("delivered %v, want %v", types, tc.want)
			}
			_, err := d.resolveHandle(prov)
			if delivered := len(tc.want) > 0; delivered == (err == nil) {
				t.Errorf("handle delivered=%v but provisional resolve err=%v", delivered, err)
			}
		})
	}
}
