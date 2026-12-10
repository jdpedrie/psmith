package memory

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
)

func TestMemory_ConfigParsing(t *testing.T) {
	t.Parallel()
	if _, err := newMemory(json.RawMessage(`{"default_count":`)); err == nil || !strings.Contains(err.Error(), "memory: parse config") {
		t.Errorf("malformed config: err = %v", err)
	}
	for _, cfg := range []string{`{"default_count":0}`, `{"default_count":-3}`} {
		pl, err := newMemory(json.RawMessage(cfg))
		if err != nil {
			t.Fatalf("%s: %v", cfg, err)
		}
		if got := pl.(*memory).cfg.DefaultCount; got != 5 {
			t.Errorf("%s: default_count = %d, want the default 5", cfg, got)
		}
	}
	pl, err := newMemory(json.RawMessage(`{"default_count":9,"max_distance":0.3,"include_active_context":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := pl.(*memory).cfg; got != (memoryConfig{DefaultCount: 9, MaxDistance: 0.3, IncludeActiveContext: true}) {
		t.Errorf("cfg = %+v", got)
	}
}

// The form's defaults must match what an unconfigured plugin actually does.
func TestMemory_ConfigFieldDefaultsMatchRuntimeDefaults(t *testing.T) {
	t.Parallel()
	pl := newMemoryForTest(t)
	byName := map[string]pluginapi.ConfigField{}
	for _, f := range pl.ConfigFields() {
		byName[f.Name] = f
	}
	if len(byName) != 3 {
		t.Fatalf("fields = %v", byName)
	}
	if byName["default_count"].Default != pl.cfg.DefaultCount || byName["default_count"].Type != pluginapi.ConfigFieldNumber {
		t.Errorf("default_count = %+v, runtime default %d", byName["default_count"], pl.cfg.DefaultCount)
	}
	if byName["max_distance"].Default != pl.cfg.MaxDistance {
		t.Errorf("max_distance default = %v, runtime default %v", byName["max_distance"].Default, pl.cfg.MaxDistance)
	}
	if byName["include_active_context"].Default != pl.cfg.IncludeActiveContext || byName["include_active_context"].Type != pluginapi.ConfigFieldBoolean {
		t.Errorf("include_active_context = %+v", byName["include_active_context"])
	}
}

func TestMemory_ExecuteTool_MalformedInputRejectedBeforeSearch(t *testing.T) {
	t.Parallel()
	stub := &stubSearcher{}
	ctx := host.WithCallerInfo(host.WithSearcher(t.Context(), stub), host.CallerInfo{UserID: uuid.New()})
	_, err := newMemoryForTest(t).ExecuteTool(ctx, memoryToolName, json.RawMessage(`{"query":`))
	if err == nil || !strings.Contains(err.Error(), "memory: parse input") {
		t.Fatalf("err = %v", err)
	}
	if stub.wasCalled {
		t.Error("search ran on unparseable input")
	}
}

func TestMemory_ExecuteTool_ConfiguredDefaultsReachTheSearcher(t *testing.T) {
	t.Parallel()
	pl, err := newMemory(json.RawMessage(`{"default_count":9,"max_distance":0.3}`))
	if err != nil {
		t.Fatal(err)
	}
	stub := &stubSearcher{}
	user := uuid.New()
	ctx := host.WithCallerInfo(host.WithSearcher(t.Context(), stub), host.CallerInfo{UserID: user})
	// A non-positive count from the model falls back to the configured one.
	res, err := pl.(*memory).ExecuteTool(ctx, memoryToolName, json.RawMessage(`{"query":"launch date","count":0}`))
	if err != nil {
		t.Fatalf("ExecuteTool: %v", err)
	}
	if stub.lastLimit != 9 || stub.lastMaxDist != 0.3 || stub.lastUserID != user || stub.lastQuery != "launch date" {
		t.Errorf("search got limit=%d dist=%v user=%v query=%q", stub.lastLimit, stub.lastMaxDist, stub.lastUserID, stub.lastQuery)
	}
	var out memoryToolOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if out.Query != "launch date" || len(out.Hits) != 0 || out.Skipped != nil {
		t.Errorf("output = %+v", out)
	}
}
