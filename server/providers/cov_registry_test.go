package providers

import (
	"encoding/json"
	"errors"
	"testing"
)

type statefulFake struct{ fakeProvider }

func (s *statefulFake) Stateful() bool { return true }

func TestIsRegistered(t *testing.T) {
	resetRegistry()
	t.Cleanup(resetRegistry)

	if IsRegistered("known") {
		t.Fatal("IsRegistered true before registration")
	}
	Register("known", func(_ Deps, _ json.RawMessage) (Provider, error) {
		return &fakeProvider{name: "known"}, nil
	})
	if !IsRegistered("known") {
		t.Error("IsRegistered false after registration")
	}
	if IsRegistered("unknown") {
		t.Error("IsRegistered true for a type nobody registered")
	}
}

func TestIsStateful(t *testing.T) {
	resetRegistry()
	t.Cleanup(resetRegistry)

	gotCfg := json.RawMessage(`sentinel`)
	Register("stateful", func(_ Deps, cfg json.RawMessage) (Provider, error) {
		gotCfg = cfg
		return &statefulFake{fakeProvider{name: "stateful"}}, nil
	})
	Register("stateless", func(_ Deps, _ json.RawMessage) (Provider, error) {
		return &fakeProvider{name: "stateless"}, nil
	})
	Register("needs-config", func(_ Deps, _ json.RawMessage) (Provider, error) {
		return nil, errors.New("api_key required")
	})

	cases := map[string]bool{
		"stateful":     true,
		"stateless":    false,
		"needs-config": false,
		"unregistered": false,
	}
	for name, want := range cases {
		if got := IsStateful(name); got != want {
			t.Errorf("IsStateful(%q)=%v want %v", name, got, want)
		}
	}
	if gotCfg != nil {
		t.Errorf("IsStateful built the driver with config %q, want nil", gotCfg)
	}
}

func TestThinkingEffort(t *testing.T) {
	on := map[ThinkingEffort]bool{
		ThinkingEffortUnset: false, ThinkingEffortOff: false,
		ThinkingEffortLow: true, ThinkingEffortMedium: true,
		ThinkingEffortHigh: true, ThinkingEffortXHigh: true,
	}
	for e, want := range on {
		if e.On() != want {
			t.Errorf("%q.On()=%v want %v", e, e.On(), want)
		}
	}

	budgets := map[ThinkingEffort]int{
		ThinkingEffortUnset: 0, ThinkingEffortOff: 0,
		ThinkingEffortLow: 2048, ThinkingEffortMedium: 8192,
		ThinkingEffortHigh: 16384, ThinkingEffortXHigh: 24576,
	}
	for e, want := range budgets {
		if got := BudgetTokensForEffort(e); got != want {
			t.Errorf("BudgetTokensForEffort(%q)=%d want %d", e, got, want)
		}
	}

	if got := (CallSettings{}).ThinkingEffort(); got != ThinkingEffortUnset {
		t.Errorf("nil Thinking effort=%q want unset", got)
	}
	s := CallSettings{Thinking: &ThinkingSettings{Effort: ThinkingEffortHigh}}
	if got := s.ThinkingEffort(); got != ThinkingEffortHigh {
		t.Errorf("effort=%q want high", got)
	}
}
