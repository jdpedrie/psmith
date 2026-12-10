package control

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type permCall struct {
	toolName string
	input    map[string]any
	permCtx  ToolPermissionContext
}

// recordingPermission returns a callback that records its arguments and
// answers with the given result.
func recordingPermission(result PermissionResult, err error) (CanUseToolCallback, <-chan permCall) {
	calls := make(chan permCall, 8)
	return func(_ context.Context, toolName string, input map[string]any, permCtx ToolPermissionContext) (PermissionResult, error) {
		calls <- permCall{toolName, input, permCtx}
		return result, err
	}, calls
}

func canUseTool(id string, fields map[string]any) map[string]any {
	req := map[string]any{"subtype": "can_use_tool"}
	for k, v := range fields {
		req[k] = v
	}
	return controlRequest(id, req)
}

func TestCanUseToolAllow(t *testing.T) {
	t.Parallel()
	cb, calls := recordingPermission(NewPermissionResultAllow(), nil)
	_, ft := newStarted(t, WithCanUseToolCallback(cb))

	ft.deliver(t, canUseTool("p1", map[string]any{
		"tool_name": "Bash",
		"input":     map[string]any{"command": "ls -la"},
	}))
	wantSuccessPayload(t, ft.nextWrite(t), "p1", map[string]any{"behavior": "allow"})

	got := <-calls
	if got.toolName != "Bash" {
		t.Fatalf("toolName = %q", got.toolName)
	}
	if want := map[string]any{"command": "ls -la"}; !reflect.DeepEqual(got.input, want) {
		t.Fatalf("input = %v, want %v", got.input, want)
	}
	if got.permCtx.Suggestions != nil {
		t.Fatalf("suggestions = %v, want none", got.permCtx.Suggestions)
	}
}

func TestCanUseToolMissingInputBecomesEmptyMap(t *testing.T) {
	t.Parallel()
	cb, calls := recordingPermission(NewPermissionResultAllow(), nil)
	_, ft := newStarted(t, WithCanUseToolCallback(cb))

	ft.deliver(t, canUseTool("p1", map[string]any{"tool_name": "Read", "input": "not an object"}))
	wantSuccessPayload(t, ft.nextWrite(t), "p1", map[string]any{"behavior": "allow"})
	if got := <-calls; got.input == nil || len(got.input) != 0 {
		t.Fatalf("input = %#v, want an empty non-nil map", got.input)
	}
}

func TestCanUseToolAllowWithUpdates(t *testing.T) {
	t.Parallel()
	behavior, dest, rule := "allow", "session", "git status:*"
	result := PermissionResultAllow{
		Behavior:     "allow",
		UpdatedInput: map[string]any{"command": "ls", "timeout": 5},
		UpdatedPermissions: []PermissionUpdate{{
			Type: PermissionUpdateTypeAddRules,
			Rules: []PermissionRuleValue{
				{ToolName: "Bash", RuleContent: &rule},
				{ToolName: "Read"},
			},
			Behavior:    &behavior,
			Destination: &dest,
		}},
	}
	cb, _ := recordingPermission(result, nil)
	_, ft := newStarted(t, WithCanUseToolCallback(cb))

	ft.deliver(t, canUseTool("p2", map[string]any{"tool_name": "Bash"}))
	wantSuccessPayload(t, ft.nextWrite(t), "p2", map[string]any{
		"behavior":     "allow",
		"updatedInput": map[string]any{"command": "ls", "timeout": float64(5)},
		"updatedPermissions": []any{map[string]any{
			"type": "addRules",
			"rules": []any{
				map[string]any{"toolName": "Bash", "ruleContent": "git status:*"},
				map[string]any{"toolName": "Read"},
			},
			"behavior":    "allow",
			"destination": "session",
		}},
	})
}

func TestCanUseToolDeny(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		result PermissionResultDeny
		want   map[string]any
	}{
		{"with message", NewPermissionResultDeny("not in this repo"),
			map[string]any{"behavior": "deny", "message": "not in this repo"}},
		{"with interrupt", PermissionResultDeny{Behavior: "deny", Message: "stop", Interrupt: true},
			map[string]any{"behavior": "deny", "message": "stop", "interrupt": true}},
		{"bare", PermissionResultDeny{},
			map[string]any{"behavior": "deny"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cb, _ := recordingPermission(tc.result, nil)
			_, ft := newStarted(t, WithCanUseToolCallback(cb))
			ft.deliver(t, canUseTool("p3", map[string]any{"tool_name": "Write"}))
			wantSuccessPayload(t, ft.nextWrite(t), "p3", tc.want)
		})
	}
}

func TestCanUseToolCallbackError(t *testing.T) {
	t.Parallel()
	cb, _ := recordingPermission(nil, errors.New("policy service down"))
	_, ft := newStarted(t, WithCanUseToolCallback(cb))
	ft.deliver(t, canUseTool("p4", map[string]any{"tool_name": "Bash"}))
	wantErrorReply(t, ft.nextWrite(t), "p4", "callback error: policy service down")
}

func TestCanUseToolCallbackPanic(t *testing.T) {
	t.Parallel()
	cb := func(context.Context, string, map[string]any, ToolPermissionContext) (PermissionResult, error) {
		panic("kaboom")
	}
	p, ft := newStarted(t, WithCanUseToolCallback(cb))
	ft.deliver(t, canUseTool("p5", map[string]any{"tool_name": "Bash"}))
	wantErrorReply(t, ft.nextWrite(t), "p5", "callback error: permission callback panicked: kaboom")
	syncLoop(t, p, ft)
}

func TestCanUseToolNoCallbackDenies(t *testing.T) {
	t.Parallel()
	_, ft := newStarted(t)
	ft.deliver(t, canUseTool("p6", map[string]any{"tool_name": "Bash", "input": map[string]any{"command": "rm -rf /"}}))
	wantSuccessPayload(t, ft.nextWrite(t), "p6", map[string]any{
		"behavior": "deny", "message": "no permission callback registered",
	})
}

func TestCanUseToolMalformedRequest(t *testing.T) {
	t.Parallel()
	cb, calls := recordingPermission(NewPermissionResultAllow(), nil)
	p, ft := newStarted(t, WithCanUseToolCallback(cb))
	for i, fields := range []map[string]any{
		{},
		{"tool_name": ""},
		{"tool_name": 12},
	} {
		id := "bad" + string(rune('0'+i))
		ft.deliver(t, canUseTool(id, fields))
		wantErrorReply(t, ft.nextWrite(t), id, "missing tool_name")
	}
	syncLoop(t, p, ft)
	if len(calls) != 0 {
		t.Fatal("callback invoked for a request without a tool name")
	}
}

func TestCanUseToolPassesSuggestions(t *testing.T) {
	t.Parallel()
	cb, calls := recordingPermission(NewPermissionResultAllow(), nil)
	_, ft := newStarted(t, WithCanUseToolCallback(cb))

	ft.deliver(t, canUseTool("p7", map[string]any{
		"tool_name": "Edit",
		"permission_suggestions": []any{
			map[string]any{
				"type": "addRules",
				"rules": []any{
					map[string]any{"toolName": "Edit", "ruleContent": "src/**"},
					map[string]any{"toolName": "Read"},
					"skipped: not an object",
					map[string]any{"ruleContent": 9},
				},
				"behavior":    "allow",
				"destination": "projectSettings",
			},
			map[string]any{"type": "setMode", "mode": "acceptEdits"},
			map[string]any{"type": "addDirectories", "directories": []any{"/tmp/a", 3, "/tmp/b"}},
			"skipped: not an object",
			map[string]any{"type": 5, "rules": "x", "behavior": 1, "mode": 2, "directories": "x", "destination": 3},
		},
	}))
	wantSuccessPayload(t, ft.nextWrite(t), "p7", map[string]any{"behavior": "allow"})

	glob, allow, dest, mode := "src/**", "allow", "projectSettings", "acceptEdits"
	want := []PermissionUpdate{
		{
			Type: PermissionUpdateTypeAddRules,
			Rules: []PermissionRuleValue{
				{ToolName: "Edit", RuleContent: &glob},
				{ToolName: "Read"},
				{},
			},
			Behavior:    &allow,
			Destination: &dest,
		},
		{Type: PermissionUpdateTypeSetMode, Mode: &mode},
		{Type: PermissionUpdateTypeAddDirectories, Directories: []string{"/tmp/a", "/tmp/b"}},
		{},
	}
	if got := (<-calls).permCtx.Suggestions; !reflect.DeepEqual(got, want) {
		t.Fatalf("suggestions = %+v\nwant          %+v", got, want)
	}
}

func TestCanUseToolSuggestionsWrongTypeIgnored(t *testing.T) {
	t.Parallel()
	cb, calls := recordingPermission(NewPermissionResultAllow(), nil)
	_, ft := newStarted(t, WithCanUseToolCallback(cb))
	ft.deliver(t, canUseTool("p8", map[string]any{"tool_name": "Edit", "permission_suggestions": map[string]any{"type": "addRules"}}))
	wantSuccessPayload(t, ft.nextWrite(t), "p8", map[string]any{"behavior": "allow"})
	if got := (<-calls).permCtx.Suggestions; got != nil {
		t.Fatalf("suggestions = %v, want nil", got)
	}
}

func TestParsePermissionSuggestionsEmpty(t *testing.T) {
	t.Parallel()
	if got := parsePermissionSuggestions(nil); got != nil {
		t.Fatalf("got %v, want nil", got)
	}
	if got := parsePermissionSuggestions([]any{1, "x", nil}); got != nil {
		t.Fatalf("got %v, want nil", got)
	}
}

type alienPermissionResult struct{}

func (alienPermissionResult) permissionResult() {}

func TestSendPermissionResponseRejectsUnknownResultType(t *testing.T) {
	t.Parallel()
	ft := newFakeTransport()
	p := NewProtocol(ft)
	for _, result := range []PermissionResult{alienPermissionResult{}, nil} {
		err := p.sendPermissionResponse(t.Context(), "p9", result)
		if err == nil || !strings.HasPrefix(err.Error(), "unknown permission result type: ") {
			t.Fatalf("err = %v", err)
		}
	}
	ft.assertNoWrites(t)
}

func TestSendPermissionResponseMarshalFailure(t *testing.T) {
	t.Parallel()
	ft := newFakeTransport()
	p := NewProtocol(ft)
	result := PermissionResultAllow{UpdatedInput: map[string]any{"bad": make(chan int)}}
	err := p.sendPermissionResponse(t.Context(), "p10", result)
	if err == nil || !strings.HasPrefix(err.Error(), "failed to marshal permission response: ") {
		t.Fatalf("err = %v", err)
	}
	ft.assertNoWrites(t)
}

func TestPermissionResultConstructors(t *testing.T) {
	t.Parallel()
	if got := NewPermissionResultAllow(); !reflect.DeepEqual(got, PermissionResultAllow{Behavior: "allow"}) {
		t.Fatalf("allow = %+v", got)
	}
	if got := NewPermissionResultDeny("why"); got != (PermissionResultDeny{Behavior: "deny", Message: "why"}) {
		t.Fatalf("deny = %+v", got)
	}
}
