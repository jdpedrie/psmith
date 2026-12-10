package basicgrounding

import (
	"strings"
	"testing"
)

func TestBasicGrounding_ConfigParsing(t *testing.T) {
	t.Parallel()
	if _, err := newBasicGrounding([]byte(`{"timezone":`)); err == nil || !strings.Contains(err.Error(), "basic_grounding: parse config") {
		t.Errorf("malformed config: err = %v", err)
	}
	// An explicit empty format means the default, not "no format".
	bg := newFixedClockGrounding(t, `{"time_format":""}`)
	if bg.cfg.TimeFormat != "datetime_iso" {
		t.Errorf("time_format = %q, want datetime_iso", bg.cfg.TimeFormat)
	}
}
