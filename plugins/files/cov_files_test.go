package files

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
)

func covToolNames(defs []pluginapi.ToolDef) []string {
	out := make([]string, 0, len(defs))
	for _, d := range defs {
		out = append(out, d.Name)
	}
	return out
}

func TestFiles_MalformedConfigRejected(t *testing.T) {
	t.Parallel()
	if _, err := newFiles(json.RawMessage(`{"enabled":`)); err == nil || !strings.Contains(err.Error(), "files: parse config") {
		t.Fatalf("err = %v", err)
	}
}

// Stored configs from when the plugin was named "obsidian" keep applying.
func TestFiles_LegacyObsidianKeysAreRenamed(t *testing.T) {
	t.Parallel()
	p := newFilesForTest(t, `{"enabled":{
		"obsidian_append_note": true,
		"obsidian_read_note": true,
		"files_read_note": false
	}}`)
	want := map[string]bool{"files_append_note": true, "files_read_note": false}
	if !reflect.DeepEqual(p.cfg.Enabled, want) {
		t.Errorf("enabled = %v, want %v (old keys renamed, a new key wins over its old twin)", p.cfg.Enabled, want)
	}
	names := covToolNames(p.Tools())
	if !contains(names, "files_append_note") {
		t.Errorf("legacy toggle did not enable files_append_note: %v", names)
	}
	if contains(names, "files_read_note") {
		t.Errorf("explicit files_read_note=false was overridden by the legacy key: %v", names)
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestFiles_ToolsCarryValidSchemas(t *testing.T) {
	t.Parallel()
	p := newFilesForTest(t, "")
	tools := p.Tools()
	var wantNames []string
	for _, c := range filesCatalog {
		if c.defaultEnabled {
			wantNames = append(wantNames, c.name)
		}
	}
	if got := covToolNames(tools); !reflect.DeepEqual(got, wantNames) {
		t.Errorf("default tools = %v, want %v", got, wantNames)
	}
	for _, d := range tools {
		var schema map[string]any
		if err := json.Unmarshal(d.InputSchema, &schema); err != nil || schema["type"] != "object" {
			t.Errorf("%s: schema %s invalid: %v", d.Name, d.InputSchema, err)
		}
		if d.Description == "" {
			t.Errorf("%s: empty description", d.Name)
		}
	}
}

func TestFiles_ToolsForClient(t *testing.T) {
	t.Parallel()
	p := newFilesForTest(t, `{"enabled":{"files_search_text":false}}`)

	if got, want := covToolNames(p.ToolsForClient(nil)), covToolNames(p.Tools()); !reflect.DeepEqual(got, want) {
		t.Errorf("nil supported set = %v, want every enabled tool %v", got, want)
	}

	supported := map[string]struct{}{
		"files_read_note":   {},
		"files_search_text": {}, // supported by the client but disabled here
		"files_append_note": {}, // supported but off by default
	}
	got := p.ToolsForClient(supported)
	if names := covToolNames(got); !reflect.DeepEqual(names, []string{"files_read_note"}) {
		t.Errorf("tools = %v, want only files_read_note", names)
	}
	if len(got) == 1 && !json.Valid(got[0].InputSchema) {
		t.Errorf("schema not carried through: %s", got[0].InputSchema)
	}

	if got := p.ToolsForClient(map[string]struct{}{}); len(got) != 0 {
		t.Errorf("a client supporting nothing still got %v", covToolNames(got))
	}
}

func TestFiles_ExecuteTool_NoBrokerInContext(t *testing.T) {
	t.Parallel()
	p := newFilesForTest(t, "")
	_, err := p.ExecuteTool(t.Context(), "files_read_note", json.RawMessage(`{"path":"a.md"}`))
	if err == nil || !strings.Contains(err.Error(), "no DeviceToolBroker") {
		t.Fatalf("err = %v", err)
	}
}

func TestFiles_ExecuteTool_BrokerErrorPassesThrough(t *testing.T) {
	t.Parallel()
	p := newFilesForTest(t, "")
	boom := errors.New("device went away")
	broker := &stubDeviceToolBroker{err: boom, resp: json.RawMessage(`{"ignored":true}`)}
	res, err := p.ExecuteTool(host.WithDeviceToolBroker(t.Context(), broker), "files_read_note", json.RawMessage(`{"path":"a.md"}`))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the broker's error", err)
	}
	if res.Output != nil {
		t.Errorf("output = %s on a failed invoke", res.Output)
	}
	if broker.lastTool != "files_read_note" {
		t.Errorf("broker saw tool %q", broker.lastTool)
	}
}
