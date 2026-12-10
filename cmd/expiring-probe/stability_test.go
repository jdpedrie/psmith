package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/server/costforecast"
	"github.com/jdpedrie/psmith/server/providers"
)

type recorder struct {
	providers.Provider
	wires [][]providers.WireMessage
}

func (r *recorder) Send(_ context.Context, req providers.SendRequest) (<-chan providers.Chunk, error) {
	r.wires = append(r.wires, append([]providers.WireMessage(nil), req.Messages...))
	ch := make(chan providers.Chunk, 1)
	in := 1
	b, _ := json.Marshal(providers.Usage{InputTokens: &in})
	ch <- providers.Chunk{Type: providers.ChunkUsage, Payload: b}
	close(ch)
	return ch, nil
}

// Stripping every turn may only change the wire from the one reply that
// just expired. Everything before it has to match the previous send
// message for message, or the measured cost is the probe's fault.
func TestRunPolicy_EagerOnlyChangesTheNewlyExpiredReply(t *testing.T) {
	rec := &recorder{}
	o := options{turns: 30, recapWords: 50, bodyWords: 40, systemWords: 100, after: 2}
	if _, err := runPolicy(context.Background(), rec, "m", "eager", o, rates{input: 1, read: 0.1}); err != nil {
		t.Fatal(err)
	}
	for turn := 2; turn <= len(rec.wires); turn++ {
		prev, cur := rec.wires[turn-2], rec.wires[turn-1]
		same := 0
		for same < len(prev) && prev[same].Role == cur[same].Role && prev[same].Content == cur[same].Content {
			same++
		}
		// Wire index: 0 system, then user k at 2k-1 and reply k at 2k.
		// On the send for turn n, reply k has n-1-k replies after it, so
		// with after=2 the one that just expired is n-4.
		want := len(prev)
		if turn >= 5 {
			want = 2 * (turn - 4)
		}
		if same != want {
			t.Errorf("turn %d: first %d messages match the previous send, want %d of %d", turn, same, want, len(prev))
		}
	}
}

// The shipped rule reads the provider's cache kind. With a free tail the
// choices shape strips every turn; without one it waits.
func TestRunPolicy_LazyFollowsTheCacheKind(t *testing.T) {
	strips := func(cache costforecast.CachePolicy) int {
		t.Helper()
		o := options{turns: 12, recapWords: 20, bodyWords: 60, systemWords: 100, after: 0, blockAtEnd: true, cache: cache}
		rs, err := runPolicy(context.Background(), &recorder{}, "m", "lazy", o, rates{input: 0.25, read: 0.025})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range rs {
			if r.strippedMessages > 0 {
				n++
			}
		}
		return n
	}
	// Turn 3 is the first with a reply past its lifetime.
	if got := strips(costforecast.CachePolicy{FreeTailTokens: 2000}); got != 10 {
		t.Errorf("free tail: stripped on %d turns, want 10", got)
	}
	if got := strips(costforecast.CachePolicy{}); got != 0 {
		t.Errorf("no free tail: stripped on %d turns, want 0", got)
	}
}

// flaky fails its first n sends with a stream error, then answers.
type flaky struct {
	recorder
	failures, sends int
}

func (f *flaky) Send(ctx context.Context, req providers.SendRequest) (<-chan providers.Chunk, error) {
	f.sends++
	if f.sends <= f.failures {
		ch := make(chan providers.Chunk, 1)
		ch <- providers.Chunk{Type: providers.ChunkError, Payload: []byte("dropped")}
		close(ch)
		return ch, nil
	}
	return f.recorder.Send(ctx, req)
}

func TestSendOnce_ReportsAStreamErrorAndMissingUsage(t *testing.T) {
	if _, err := sendOnce(context.Background(), &flaky{failures: 1}, providers.SendRequest{}); err == nil || err.Error() != "dropped" {
		t.Errorf("stream error: got %v", err)
	}
	if _, err := sendOnce(context.Background(), silent{}, providers.SendRequest{}); err == nil {
		t.Error("a stream with no usage should be an error")
	}
	if _, err := sendOnce(context.Background(), refusing{}, providers.SendRequest{}); err == nil {
		t.Error("a refused send should be an error")
	}
}

type silent struct{ providers.Provider }

func (silent) Send(context.Context, providers.SendRequest) (<-chan providers.Chunk, error) {
	ch := make(chan providers.Chunk)
	close(ch)
	return ch, nil
}

type refusing struct{ providers.Provider }

func (refusing) Send(context.Context, providers.SendRequest) (<-chan providers.Chunk, error) {
	return nil, errors.New("refused")
}

// A cancelled context ends the retry wait at once; the first failure is not
// retried into a second send.
func TestSend_StopsRetryingWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &flaky{failures: 5}
	if _, err := send(ctx, f, providers.SendRequest{}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	if f.sends != 1 {
		t.Errorf("sent %d times, want 1", f.sends)
	}
}

// -cold-at lets the cache lapse before one turn. The shipped rule strips
// there even on a marker-only cache that makes it wait on every other turn.
func TestRunPolicy_ColdTurnStripsOnAMarkerOnlyCache(t *testing.T) {
	o := options{
		turns: 10, recapWords: 40, bodyWords: 40, systemWords: 100, after: 0,
		coldAt: 6, coldWait: time.Millisecond,
		cache: costforecast.CachePolicy{MarkerOnly: true},
	}
	rs, err := runPolicy(context.Background(), &recorder{}, "m", "lazy", o, rates{input: 2, read: 0.1, write: 2.5})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		switch {
		case r.turn == 6 && (r.strippedMessages != 4 || r.reason != string(costforecast.StripColdCache)):
			t.Errorf("cold turn: stripped %d (%s), want 4 (cold_cache)", r.strippedMessages, r.reason)
		case r.turn != 6 && r.strippedMessages != 0:
			t.Errorf("turn %d stripped %d on a warm marker cache", r.turn, r.strippedMessages)
		}
	}
}

// -block-at-end moves the block behind the reply's text and nowhere else.
func TestRunPolicy_BlockAtEndClosesTheReply(t *testing.T) {
	for _, atEnd := range []bool{false, true} {
		rec := &recorder{}
		o := options{turns: 2, recapWords: 5, bodyWords: 5, systemWords: 10, after: 2, blockAtEnd: atEnd}
		if _, err := runPolicy(context.Background(), rec, "m", "never", o, rates{input: 1, read: 0.1}); err != nil {
			t.Fatal(err)
		}
		reply := rec.wires[1][2].Content
		opens, closes := reply[:len("<expires")] == "<expires", reply[len(reply)-len("</expires>"):] == "</expires>"
		if opens == atEnd || closes != atEnd {
			t.Errorf("blockAtEnd=%v: reply %q", atEnd, reply)
		}
	}
}

func TestSend_RetriesADroppedStream(t *testing.T) {
	old := retryWait
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = old })

	twice := &flaky{failures: 2}
	if _, err := send(context.Background(), twice, providers.SendRequest{}); err != nil || twice.sends != 3 {
		t.Errorf("two failures then success: err %v after %d sends", err, twice.sends)
	}
	always := &flaky{failures: 9}
	if _, err := send(context.Background(), always, providers.SendRequest{}); err == nil || always.sends != 3 {
		t.Errorf("three failures: err %v after %d sends, want an error after 3", err, always.sends)
	}
}
