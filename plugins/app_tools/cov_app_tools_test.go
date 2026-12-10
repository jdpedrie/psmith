package apptools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAppTools_MalformedConfigRejected(t *testing.T) {
	t.Parallel()
	pl, err := newAppTools(json.RawMessage(`{"enabled":`))
	if err == nil || !strings.Contains(err.Error(), "app_tools: parse config") {
		t.Fatalf("err = %v", err)
	}
	if pl != nil {
		t.Errorf("a plugin was returned alongside the error: %v", pl)
	}
}
