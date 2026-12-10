package control

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

type hookCall struct {
	input     any
	toolUseID *string
	hookCtx   HookContext
}

func recordingHook(result HookJSONOutput, err error) (HookCallback, <-chan hookCall) {
	calls := make(chan hookCall, 8)
	return func(_ context.Context, input any, toolUseID *string, hookCtx HookContext) (HookJSONOutput, error) {
		calls <- hookCall{input, toolUseID, hookCtx}
		return result, err
	}, calls
}

// taggedHook answers with its tag as the stop reason, so a reply identifies
// which callback ran.
func taggedHook(tag string) HookCallback {
	return func(context.Context, any, *string, HookContext) (HookJSONOutput, error) {
		return HookJSONOutput{StopReason: &tag}, nil
	}
}

func hookRequest(id, callbackID string, fields map[string]any) map[string]any {
	req := map[string]any{"subtype": "hook_callback", "callback_id": callbackID}
	for k, v := range fields {
		req[k] = v
	}
	return controlRequest(id, req)
}

func TestHookCallbackInputParsing(t *testing.T) {
	t.Parallel()
	base := map[string]any{
		"session_id":      "sess-1",
		"transcript_path": "/tmp/t.jsonl",
		"cwd":             "/work",
		"permission_mode": "plan",
	}
	wantBase := BaseHookInput{SessionID: "sess-1", TranscriptPath: "/tmp/t.jsonl", Cwd: "/work", PermissionMode: "plan"}
	with := func(extra map[string]any) map[string]any {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	instructions := "keep the plan"

	tests := []struct {
		name  string
		input map[string]any
		want  any
	}{
		{
			"PreToolUse",
			with(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}}),
			&PreToolUseHookInput{BaseHookInput: wantBase, HookEventName: "PreToolUse", ToolName: "Bash", ToolInput: map[string]any{"command": "ls"}},
		},
		{
			"PreToolUse without tool input",
			map[string]any{"hook_event_name": "PreToolUse", "tool_name": 3, "session_id": 9},
			&PreToolUseHookInput{HookEventName: "PreToolUse", ToolInput: map[string]any{}},
		},
		{
			"PostToolUse",
			with(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Read", "tool_input": map[string]any{"file_path": "/a"}, "tool_response": map[string]any{"ok": true}}),
			&PostToolUseHookInput{BaseHookInput: wantBase, HookEventName: "PostToolUse", ToolName: "Read", ToolInput: map[string]any{"file_path": "/a"}, ToolResponse: map[string]any{"ok": true}},
		},
		{
			"UserPromptSubmit",
			with(map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "hello"}),
			&UserPromptSubmitHookInput{BaseHookInput: wantBase, HookEventName: "UserPromptSubmit", Prompt: "hello"},
		},
		{
			"Stop",
			with(map[string]any{"hook_event_name": "Stop", "stop_hook_active": true}),
			&StopHookInput{BaseHookInput: wantBase, HookEventName: "Stop", StopHookActive: true},
		},
		{
			"Stop with non-bool flag",
			with(map[string]any{"hook_event_name": "Stop", "stop_hook_active": "yes"}),
			&StopHookInput{BaseHookInput: wantBase, HookEventName: "Stop"},
		},
		{
			"SubagentStop",
			with(map[string]any{"hook_event_name": "SubagentStop", "stop_hook_active": true}),
			&SubagentStopHookInput{BaseHookInput: wantBase, HookEventName: "SubagentStop", StopHookActive: true},
		},
		{
			"PreCompact with instructions",
			with(map[string]any{"hook_event_name": "PreCompact", "trigger": "manual", "custom_instructions": "keep the plan"}),
			&PreCompactHookInput{BaseHookInput: wantBase, HookEventName: "PreCompact", Trigger: "manual", CustomInstructions: &instructions},
		},
		{
			"PreCompact without instructions",
			with(map[string]any{"hook_event_name": "PreCompact", "trigger": "auto"}),
			&PreCompactHookInput{BaseHookInput: wantBase, HookEventName: "PreCompact", Trigger: "auto"},
		},
		{
			"unknown event passes the raw input",
			map[string]any{"hook_event_name": "SessionStart", "source": "resume"},
			map[string]any{"hook_event_name": "SessionStart", "source": "resume"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cb, calls := recordingHook(HookJSONOutput{}, nil)
			_, ft := newStarted(t, WithHookCallbacks(map[string]HookCallback{"hook_0": cb}))
			ft.deliver(t, hookRequest("h1", "hook_0", map[string]any{"input": tc.input, "tool_use_id": "toolu_1"}))
			wantSuccessPayload(t, ft.nextWrite(t), "h1", map[string]any{})

			got := <-calls
			if !reflect.DeepEqual(got.input, tc.want) {
				t.Fatalf("input = %#v\nwant    %#v", got.input, tc.want)
			}
			if got.toolUseID == nil || *got.toolUseID != "toolu_1" {
				t.Fatalf("toolUseID = %v, want toolu_1", got.toolUseID)
			}
			if got.hookCtx.Signal == nil {
				t.Fatal("hook context has no signal")
			}
		})
	}
}

func TestHookCallbackWithoutInputOrToolUseID(t *testing.T) {
	t.Parallel()
	cb, calls := recordingHook(HookJSONOutput{}, nil)
	_, ft := newStarted(t, WithHookCallbacks(map[string]HookCallback{"hook_0": cb}))
	ft.deliver(t, hookRequest("h1", "hook_0", nil))
	wantSuccessPayload(t, ft.nextWrite(t), "h1", map[string]any{})

	got := <-calls
	if m, ok := got.input.(map[string]any); !ok || m == nil || len(m) != 0 {
		t.Fatalf("input = %#v, want an empty non-nil map", got.input)
	}
	if got.toolUseID != nil {
		t.Fatalf("toolUseID = %q, want nil", *got.toolUseID)
	}
}

func TestHookCallbackResponseShape(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	stop, decision, sysMsg, reason := "budget exhausted", "block", "heads up", "too risky"
	deny, why := "deny", "rm is blocked"

	tests := []struct {
		name   string
		result HookJSONOutput
		want   map[string]any
	}{
		{"empty", HookJSONOutput{}, map[string]any{}},
		{
			"every field",
			HookJSONOutput{
				Continue: &no, SuppressOutput: &yes, StopReason: &stop,
				Decision: &decision, SystemMessage: &sysMsg, Reason: &reason,
				HookSpecificOutput: PreToolUseHookSpecificOutput{
					HookEventName:            "PreToolUse",
					PermissionDecision:       &deny,
					PermissionDecisionReason: &why,
					UpdatedInput:             map[string]any{"command": "true"},
				},
			},
			map[string]any{
				"continue": false, "suppressOutput": true, "stopReason": "budget exhausted",
				"decision": "block", "systemMessage": "heads up", "reason": "too risky",
				"hookSpecificOutput": map[string]any{
					"hookEventName":            "PreToolUse",
					"permissionDecision":       "deny",
					"permissionDecisionReason": "rm is blocked",
					"updatedInput":             map[string]any{"command": "true"},
				},
			},
		},
		{"false flags are still sent", HookJSONOutput{Continue: &yes, SuppressOutput: &no},
			map[string]any{"continue": true, "suppressOutput": false}},
		{
			"post tool use output",
			HookJSONOutput{HookSpecificOutput: PostToolUseHookSpecificOutput{HookEventName: "PostToolUse", AdditionalContext: &sysMsg}},
			map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PostToolUse", "additionalContext": "heads up"}},
		},
		{
			"user prompt submit output",
			HookJSONOutput{HookSpecificOutput: UserPromptSubmitHookSpecificOutput{HookEventName: "UserPromptSubmit"}},
			map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "UserPromptSubmit"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cb, _ := recordingHook(tc.result, nil)
			_, ft := newStarted(t, WithHookCallbacks(map[string]HookCallback{"hook_0": cb}))
			ft.deliver(t, hookRequest("h2", "hook_0", map[string]any{"input": map[string]any{"hook_event_name": "PreToolUse"}}))
			wantSuccessPayload(t, ft.nextWrite(t), "h2", tc.want)
		})
	}
}

func TestHookCallbackErrors(t *testing.T) {
	t.Parallel()
	failing, failCalls := recordingHook(HookJSONOutput{}, errors.New("hook exploded"))
	panicking := func(context.Context, any, *string, HookContext) (HookJSONOutput, error) {
		panic("boom")
	}
	p, ft := newStarted(t, WithHookCallbacks(map[string]HookCallback{"hook_0": failing, "hook_1": panicking}))

	ft.deliver(t, hookRequest("e1", "hook_7", nil))
	wantErrorReply(t, ft.nextWrite(t), "e1", "callback not found: hook_7")

	ft.deliver(t, controlRequest("e2", map[string]any{"subtype": "hook_callback"}))
	wantErrorReply(t, ft.nextWrite(t), "e2", "missing callback_id")

	ft.deliver(t, controlRequest("e3", map[string]any{"subtype": "hook_callback", "callback_id": 4}))
	wantErrorReply(t, ft.nextWrite(t), "e3", "missing callback_id")

	if len(failCalls) != 0 {
		t.Fatal("callback ran for a request that named no registered callback")
	}

	ft.deliver(t, hookRequest("e4", "hook_0", nil))
	wantErrorReply(t, ft.nextWrite(t), "e4", "callback error: hook exploded")

	ft.deliver(t, hookRequest("e5", "hook_1", nil))
	wantErrorReply(t, ft.nextWrite(t), "e5", "callback error: hook callback panicked: boom")
	syncLoop(t, p, ft)
}

func TestHookCallbackNoneRegistered(t *testing.T) {
	t.Parallel()
	_, ft := newStarted(t)
	ft.deliver(t, hookRequest("e1", "hook_0", nil))
	wantErrorReply(t, ft.nextWrite(t), "e1", "callback not found: hook_0")
}

func TestSendHookResponseMarshalFailure(t *testing.T) {
	t.Parallel()
	ft := newFakeTransport()
	p := NewProtocol(ft)
	err := p.sendHookResponse(t.Context(), "h", HookJSONOutput{HookSpecificOutput: make(chan int)})
	if err == nil || !strings.HasPrefix(err.Error(), "failed to marshal hook response: ") {
		t.Fatalf("err = %v", err)
	}
	ft.assertNoWrites(t)
}

func TestInitializeSendsHooksConfigAndRoutesCallbacks(t *testing.T) {
	t.Parallel()
	timeout := 30.0
	hooks := map[HookEvent][]HookMatcher{
		HookEventPreToolUse: {
			{Matcher: "Bash", Hooks: []HookCallback{taggedHook("bash-a"), taggedHook("bash-b")}, Timeout: &timeout},
			{Matcher: "", Hooks: []HookCallback{taggedHook("any")}},
		},
	}
	p, ft := newStarted(t, WithHooks(hooks))

	out, done := sendAsync(t, ft, func() (any, error) { return p.Initialize(t.Context()) })
	want := map[string]any{
		"subtype": "initialize",
		"hooks": map[string]any{
			"PreToolUse": []any{
				map[string]any{"matcher": "Bash", "hookCallbackIds": []any{"hook_0", "hook_1"}, "timeout": 30.0},
				map[string]any{"matcher": "", "hookCallbackIds": []any{"hook_2"}},
			},
		},
	}
	if !reflect.DeepEqual(out["request"], any(want)) {
		t.Fatalf("request = %#v\nwant      %#v", out["request"], want)
	}
	ft.deliver(t, successResponse(requestID(t, out), map[string]any{}))
	if r := await(t, done); r.err != nil {
		t.Fatalf("Initialize: %v", r.err)
	}

	for id, tag := range map[string]string{"hook_0": "bash-a", "hook_1": "bash-b", "hook_2": "any"} {
		ft.deliver(t, hookRequest("call-"+id, id, nil))
		wantSuccessPayload(t, ft.nextWrite(t), "call-"+id, map[string]any{"stopReason": tag})
	}
}

func TestBuildHooksConfigAcrossEvents(t *testing.T) {
	t.Parallel()
	hooks := map[HookEvent][]HookMatcher{
		HookEventPreToolUse:  {{Matcher: "Write", Hooks: []HookCallback{taggedHook("PreToolUse")}}},
		HookEventPostToolUse: {{Matcher: "Write", Hooks: []HookCallback{taggedHook("PostToolUse")}}},
		HookEventStop:        {{Hooks: []HookCallback{taggedHook("Stop")}}},
		HookEventPreCompact:  {},
	}
	p, ft := newStarted(t, WithHooks(hooks))
	config := p.buildHooksConfig()

	if _, has := config["PreCompact"]; has {
		t.Fatal("event with no matchers appears in the config")
	}
	if len(config) != 3 {
		t.Fatalf("config has %d events, want 3: %v", len(config), config)
	}
	// Map iteration decides which event gets which id, so check the set of ids
	// and that each id reaches the callback registered under its event.
	var ids []string
	for event, matchers := range config {
		if len(matchers) != 1 || len(matchers[0].HookCallbackIDs) != 1 {
			t.Fatalf("%s: matchers = %+v", event, matchers)
		}
		id := matchers[0].HookCallbackIDs[0]
		ids = append(ids, id)
		ft.deliver(t, hookRequest("r-"+id, id, nil))
		wantSuccessPayload(t, ft.nextWrite(t), "r-"+id, map[string]any{"stopReason": event})
	}
	sort.Strings(ids)
	if want := []string{"hook_0", "hook_1", "hook_2"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	if config["PreToolUse"][0].Matcher != "Write" || config["Stop"][0].Matcher != "" {
		t.Fatalf("matchers not carried over: %+v", config)
	}
}

func TestBuildHooksConfigKeepsPreRegisteredCallbacks(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t,
		WithHookCallbacks(map[string]HookCallback{"custom": taggedHook("pre-registered")}),
		WithHooks(map[HookEvent][]HookMatcher{HookEventStop: {{Hooks: []HookCallback{taggedHook("generated")}}}}),
	)
	p.buildHooksConfig()
	ft.deliver(t, hookRequest("a", "custom", nil))
	wantSuccessPayload(t, ft.nextWrite(t), "a", map[string]any{"stopReason": "pre-registered"})
	ft.deliver(t, hookRequest("b", "hook_0", nil))
	wantSuccessPayload(t, ft.nextWrite(t), "b", map[string]any{"stopReason": "generated"})
}

func TestHooksConfigOmittedWhenNoHooks(t *testing.T) {
	t.Parallel()
	if got := NewProtocol(newFakeTransport()).buildHooksConfig(); got != nil {
		t.Fatalf("config = %v, want nil", got)
	}

	p, ft := newStarted(t, WithHooks(map[HookEvent][]HookMatcher{}))
	out, done := sendAsync(t, ft, func() (any, error) { return p.Initialize(t.Context()) })
	if want := map[string]any{"subtype": "initialize"}; !reflect.DeepEqual(out["request"], any(want)) {
		t.Fatalf("request = %v, want %v", out["request"], want)
	}
	ft.deliver(t, successResponse(requestID(t, out), nil))
	if r := await(t, done); r.err != nil {
		t.Fatal(r.err)
	}
}

func TestGenerateHookRegistrations(t *testing.T) {
	t.Parallel()
	if got := NewProtocol(newFakeTransport()).generateHookRegistrations(); got != nil {
		t.Fatalf("registrations without hooks = %v, want nil", got)
	}

	timeout := 12.5
	p, ft := newStarted(t, WithHooks(map[HookEvent][]HookMatcher{
		HookEventPreToolUse: {
			{Matcher: "Bash", Hooks: []HookCallback{taggedHook("first"), taggedHook("second")}, Timeout: &timeout},
			{Matcher: "Edit|Write", Hooks: []HookCallback{taggedHook("third")}},
			{Matcher: "Never"},
		},
	}))
	got := p.generateHookRegistrations()
	want := []HookRegistration{
		{CallbackID: "hook_0", Matcher: "Bash", Timeout: &timeout},
		{CallbackID: "hook_1", Matcher: "Bash", Timeout: &timeout},
		{CallbackID: "hook_2", Matcher: "Edit|Write"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registrations = %+v\nwant            %+v", got, want)
	}
	for id, tag := range map[string]string{"hook_0": "first", "hook_1": "second", "hook_2": "third"} {
		ft.deliver(t, hookRequest("g-"+id, id, nil))
		wantSuccessPayload(t, ft.nextWrite(t), "g-"+id, map[string]any{"stopReason": tag})
	}

	// Ids keep counting up, so a second pass never reuses one.
	again := p.generateHookRegistrations()
	if len(again) != 3 || again[0].CallbackID != "hook_3" || again[2].CallbackID != "hook_5" {
		t.Fatalf("second pass = %+v", again)
	}
}
