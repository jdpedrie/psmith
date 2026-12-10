package shared

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestBaseError(t *testing.T) {
	t.Parallel()
	cause := errors.New("dial tcp: refused")

	plain := &BaseError{message: "boom"}
	if plain.Error() != "boom" {
		t.Errorf("Error() = %q", plain.Error())
	}
	if plain.Unwrap() != nil {
		t.Errorf("Unwrap() = %v, want nil", plain.Unwrap())
	}
	if plain.Type() != "base_error" {
		t.Errorf("Type() = %q", plain.Type())
	}

	wrapped := &BaseError{message: "boom", cause: cause}
	if wrapped.Error() != "boom: dial tcp: refused" {
		t.Errorf("Error() = %q", wrapped.Error())
	}
	if wrapped.Unwrap() != cause {
		t.Errorf("Unwrap() = %v, want the cause", wrapped.Unwrap())
	}
}

func TestErrorTypes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err  SDKError
		want string
	}{
		{NewConnectionError("m", nil), "connection_error"},
		{NewCLINotFoundError("", "m"), "cli_not_found_error"},
		{NewProcessError("m", 1, ""), "process_error"},
		{NewJSONDecodeError("l", 0, nil), "json_decode_error"},
		{NewMessageParseError("m", nil), "message_parse_error"},
	}
	for _, tt := range tests {
		if got := tt.err.Type(); got != tt.want {
			t.Errorf("%T.Type() = %q, want %q", tt.err, got, tt.want)
		}
	}
}

func TestConnectionError(t *testing.T) {
	t.Parallel()
	cause := errors.New("pipe closed")
	err := NewConnectionError("failed to connect", cause)
	if err.Error() != "failed to connect: pipe closed" {
		t.Errorf("Error() = %q", err.Error())
	}
	if !errors.Is(err, cause) {
		t.Error("errors.Is does not find the cause")
	}
	if got := NewConnectionError("not connected", nil).Error(); got != "not connected" {
		t.Errorf("Error() without cause = %q", got)
	}
}

func TestCLINotFoundError(t *testing.T) {
	t.Parallel()
	err := NewCLINotFoundError("/usr/bin/claude", "CLI not found")
	if err.Error() != "CLI not found: /usr/bin/claude" {
		t.Errorf("Error() = %q", err.Error())
	}
	if err.Path != "/usr/bin/claude" {
		t.Errorf("Path = %q", err.Path)
	}

	err = NewCLINotFoundError("", "install it")
	if err.Error() != "install it" || err.Path != "" {
		t.Errorf("without path: Error() = %q, Path = %q", err.Error(), err.Path)
	}
}

func TestProcessError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		exitCode int
		stderr   string
		want     string
	}{
		{"message only", 0, "", "process failed"},
		{"exit code", 2, "", "process failed (exit code: 2)"},
		{"negative exit code", -1, "", "process failed (exit code: -1)"},
		{"stderr", 0, "permission denied", "process failed\nError output: permission denied"},
		{"exit code and stderr", 127, "not found", "process failed (exit code: 127)\nError output: not found"},
	}
	for _, tt := range tests {
		err := NewProcessError("process failed", tt.exitCode, tt.stderr)
		if err.Error() != tt.want {
			t.Errorf("%s: Error() = %q, want %q", tt.name, err.Error(), tt.want)
		}
		if err.ExitCode != tt.exitCode || err.Stderr != tt.stderr {
			t.Errorf("%s: fields = %d/%q", tt.name, err.ExitCode, err.Stderr)
		}
	}
}

func TestJSONDecodeError(t *testing.T) {
	t.Parallel()
	cause := errors.New("unexpected end of JSON input")

	err := NewJSONDecodeError(`{"type":`, 8, cause)
	if err.Error() != `Failed to decode JSON: {"type":...` {
		t.Errorf("Error() = %q", err.Error())
	}
	if err.Line != `{"type":` || err.Position != 8 {
		t.Errorf("Line/Position = %q/%d", err.Line, err.Position)
	}
	if err.OriginalError != cause || !errors.Is(err, cause) {
		t.Errorf("cause not preserved: OriginalError = %v", err.OriginalError)
	}
	if strings.Contains(err.Error(), cause.Error()) {
		t.Errorf("Error() %q includes the cause; it is exposed through Unwrap only", err.Error())
	}

	exact := strings.Repeat("a", 100)
	if got := NewJSONDecodeError(exact, 0, nil).Error(); got != "Failed to decode JSON: "+exact+"..." {
		t.Errorf("100-char line was altered: %q", got)
	}

	long := strings.Repeat("a", 100) + "TAIL"
	err = NewJSONDecodeError(long, 0, nil)
	if err.Error() != "Failed to decode JSON: "+strings.Repeat("a", 100)+"..." {
		t.Errorf("long line not truncated to 100 chars: %q", err.Error())
	}
	if err.Line != long {
		t.Errorf("Line was truncated; only the message should be")
	}
	if err.Unwrap() != nil {
		t.Errorf("Unwrap() = %v, want nil without a cause", err.Unwrap())
	}
}

func TestMessageParseError(t *testing.T) {
	t.Parallel()
	data := map[string]any{"type": "user"}
	err := NewMessageParseError("user message missing message field", data)
	if err.Error() != "user message missing message field" {
		t.Errorf("Error() = %q", err.Error())
	}
	if got, ok := err.Data.(map[string]any); !ok || got["type"] != "user" {
		t.Errorf("Data = %#v", err.Data)
	}
}

func TestIsAndAsHelpers(t *testing.T) {
	t.Parallel()
	conn := NewConnectionError("c", nil)
	notFound := NewCLINotFoundError("/p", "n")
	proc := NewProcessError("p", 3, "e")
	decode := NewJSONDecodeError("l", 1, nil)
	parse := NewMessageParseError("m", 7)
	all := []error{conn, notFound, proc, decode, parse}

	// kinds[i] reports whether an error is of the same kind as all[i].
	kinds := []struct {
		name string
		is   func(error) bool
		as   func(error) error
	}{
		{"connection", IsConnectionError, func(e error) error {
			if v := AsConnectionError(e); v != nil {
				return v
			}
			return nil
		}},
		{"cli not found", IsCLINotFoundError, func(e error) error {
			if v := AsCLINotFoundError(e); v != nil {
				return v
			}
			return nil
		}},
		{"process", IsProcessError, func(e error) error {
			if v := AsProcessError(e); v != nil {
				return v
			}
			return nil
		}},
		{"json decode", IsJSONDecodeError, func(e error) error {
			if v := AsJSONDecodeError(e); v != nil {
				return v
			}
			return nil
		}},
		{"message parse", IsMessageParseError, func(e error) error {
			if v := AsMessageParseError(e); v != nil {
				return v
			}
			return nil
		}},
	}

	for i, kind := range kinds {
		for j, err := range all {
			wrapped := fmt.Errorf("layer two: %w", fmt.Errorf("layer one: %w", err))
			for _, candidate := range []error{err, wrapped} {
				want := i == j
				if got := kind.is(candidate); got != want {
					t.Errorf("Is %s(%T) = %v, want %v", kind.name, err, got, want)
				}
				got := kind.as(candidate)
				if want && got != err {
					t.Errorf("As %s(%T) = %v, want the original error", kind.name, err, got)
				}
				if !want && got != nil {
					t.Errorf("As %s(%T) = %v, want nil", kind.name, err, got)
				}
			}
		}
		if kind.is(nil) || kind.as(nil) != nil {
			t.Errorf("%s helpers matched a nil error", kind.name)
		}
		if plain := errors.New("plain"); kind.is(plain) || kind.as(plain) != nil {
			t.Errorf("%s helpers matched a plain error", kind.name)
		}
	}

	if got := AsProcessError(fmt.Errorf("wrap: %w", proc)); got.ExitCode != 3 || got.Stderr != "e" {
		t.Errorf("AsProcessError fields = %d/%q", got.ExitCode, got.Stderr)
	}
	if got := AsCLINotFoundError(fmt.Errorf("wrap: %w", notFound)); got.Path != "/p" {
		t.Errorf("AsCLINotFoundError Path = %q", got.Path)
	}
}
