package textinjector

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/pluginapi"
)

func TestTextInjector_Descriptor(t *testing.T) {
	t.Parallel()
	d, err := pluginapi.Describe(Name)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if d.Name != Name || d.DisplayName != "Text Injector" || !strings.Contains(d.Description, "wire prefix only") {
		t.Errorf("identity = %q / %q / %q", d.Name, d.DisplayName, d.Description)
	}
	if !d.Capabilities.SystemPrompter || !d.Capabilities.HistoryTransformer || !d.Capabilities.Configurable {
		t.Errorf("capabilities = %+v", d.Capabilities)
	}
	// Every field appends across config layers: a child profile adds to its
	// parent's text instead of replacing it.
	var names []string
	for _, f := range d.ConfigFields {
		names = append(names, f.Name)
		if f.Merge != pluginapi.MergeAppendString {
			t.Errorf("field %q merge = %q, want append", f.Name, f.Merge)
		}
	}
	want := []string{"system_prefix", "system_suffix", "user_prefix", "user_suffix", "user_head_reminder"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("fields = %v, want %v", names, want)
	}
}

func TestTextInjector_LayeredConfigsAppend(t *testing.T) {
	t.Parallel()
	merged, err := pluginapi.MergeLayeredConfigs(Name, [][]byte{
		[]byte(`{"system_prefix":"Parent rule.","user_suffix":"p"}`),
		[]byte(`{"system_prefix":"Child rule."}`),
	})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	ti := buildTextInjector(t, string(merged))
	if got := ti.PrependSystemMessage(); got != "Parent rule.\n\nChild rule." {
		t.Errorf("merged system prefix = %q", got)
	}
	if ti.cfg.UserSuffix != "p" {
		t.Errorf("user_suffix = %q", ti.cfg.UserSuffix)
	}
}
