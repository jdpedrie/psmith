package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/server/providers"
)

// prefixCache bills the way a byte-keyed prompt cache does: whatever the
// request shares with the previous one, from the first byte, is a cache
// read, and the rest is new.
type prefixCache struct {
	providers.Provider
	last     string
	writes   bool
	requests int
}

func (p *prefixCache) Send(_ context.Context, req providers.SendRequest) (<-chan providers.Chunk, error) {
	var sb strings.Builder
	for _, m := range req.Messages {
		sb.WriteString(m.Role + "\x00" + m.Content + "\x00")
	}
	cur := sb.String()
	common := 0
	for common < len(cur) && common < len(p.last) && cur[common] == p.last[common] {
		common++
	}
	p.last = cur
	p.requests++
	read, fresh, zero := common/4, (len(cur)-common)/4, 0
	u := providers.Usage{CacheReadTokens: &read, InputTokens: &fresh, CacheWriteTokens: &zero}
	if p.writes {
		u.InputTokens, u.CacheWriteTokens = &zero, &fresh
	}
	payload, _ := json.Marshal(u)
	ch := make(chan providers.Chunk, 1)
	ch <- providers.Chunk{Type: providers.ChunkUsage, Payload: payload}
	close(ch)
	return ch, nil
}

func totalOf(rs []turnResult) (cost float64, strips int) {
	for _, r := range rs {
		cost += r.costUSD
		if r.strippedMessages > 0 {
			strips++
		}
	}
	return
}

func TestRunPolicy_AgainstAPrefixCache(t *testing.T) {
	t.Parallel()
	o := options{turns: 40, recapWords: 300, bodyWords: 230, systemWords: 500, after: 2}
	for _, c := range []struct {
		name   string
		r      rates
		writes bool
	}{
		{"write premium", rates{input: 5, read: 0.5, write: 6.25}, true},
		{"implicit", rates{input: 2.5, read: 0.25}, false},
	} {
		run := func(policy string) (float64, int) {
			t.Helper()
			drv := &prefixCache{writes: c.writes}
			rs, err := runPolicy(context.Background(), drv, "m", policy, o, c.r)
			if err != nil || len(rs) != o.turns || drv.requests != o.turns {
				t.Fatalf("%s/%s: %d results, %d requests, err %v", c.name, policy, len(rs), drv.requests, err)
			}
			return totalOf(rs)
		}
		never, neverStrips := run("never")
		eager, eagerStrips := run("eager")
		lazy, lazyStrips := run("lazy")
		t.Logf("%s over %d turns: never $%.4f, eager $%.4f (%d strips), lazy $%.4f (%d strips)",
			c.name, o.turns, never, eager, eagerStrips, lazy, lazyStrips)

		if neverStrips != 0 {
			t.Errorf("%s: never stripped %d times", c.name, neverStrips)
		}
		// A block with after=2 expires once three later replies exist, so
		// eager strips on every turn from the fifth.
		if want := o.turns - 4; eagerStrips != want {
			t.Errorf("%s: eager stripped on %d turns, want %d", c.name, eagerStrips, want)
		}
		if lazyStrips == 0 || lazyStrips >= eagerStrips {
			t.Errorf("%s: lazy stripped on %d turns, want some but fewer than eager's %d", c.name, lazyStrips, eagerStrips)
		}
		if lazy >= eager {
			t.Errorf("%s: lazy $%.4f should cost less than eager $%.4f", c.name, lazy, eager)
		}
		if lazy >= never {
			t.Errorf("%s: lazy $%.4f should cost less than never $%.4f by turn %d", c.name, lazy, never, o.turns)
		}
	}
}

func TestRunPolicy_RejectsAnUnknownPolicy(t *testing.T) {
	t.Parallel()
	if _, err := runPolicy(context.Background(), &prefixCache{}, "m", "sometimes", options{turns: 1}, rates{input: 1, read: 1}); err == nil {
		t.Fatal("want an error")
	}
}
