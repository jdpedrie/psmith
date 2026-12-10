package shared

import (
	"reflect"
	"sort"
	"sync"
	"testing"
)

func toolUse(ids ...string) *AssistantMessage {
	m := &AssistantMessage{Model: "m", Content: []ContentBlock{&TextBlock{Text: "working"}}}
	for _, id := range ids {
		m.Content = append(m.Content, &ToolUseBlock{ToolUseID: id, Name: "Bash"})
	}
	return m
}

func toolResult(ids ...string) *UserMessage {
	blocks := []ContentBlock{&TextBlock{Text: "results"}}
	for _, id := range ids {
		blocks = append(blocks, &ToolResultBlock{ToolUseID: id, Content: "ok"})
	}
	return &UserMessage{Content: blocks}
}

func sortedPending(s StreamStats) []string {
	p := append([]string{}, s.PendingTools...)
	sort.Strings(p)
	return p
}

func TestStreamValidator_Fresh(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()
	if v.HasIssues() {
		t.Error("fresh validator has issues")
	}
	if issues := v.GetIssues(); issues == nil || len(issues) != 0 {
		t.Errorf("GetIssues() = %#v, want an empty non-nil slice", issues)
	}
	stats := v.GetStats()
	want := StreamStats{PendingTools: []string{}}
	if !reflect.DeepEqual(stats, want) {
		t.Errorf("stats = %+v, want %+v", stats, want)
	}
}

func TestStreamValidator_CompleteStream(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()

	v.TrackMessage(toolUse("a", "b"))
	stats := v.GetStats()
	if stats.ToolsRequested != 2 || stats.ToolsReceived != 0 || stats.HasResult || stats.StreamEnded {
		t.Errorf("after requests: %+v", stats)
	}
	if got := sortedPending(stats); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("pending = %v, want [a b]", got)
	}

	v.TrackMessage(toolResult("a"))
	stats = v.GetStats()
	if stats.ToolsReceived != 1 || !reflect.DeepEqual(stats.PendingTools, []string{"b"}) {
		t.Errorf("after one result: %+v", stats)
	}

	v.TrackMessage(toolResult("b"))
	v.TrackMessage(&ResultMessage{Subtype: "success"})
	v.MarkStreamEnd()

	stats = v.GetStats()
	want := StreamStats{ToolsRequested: 2, ToolsReceived: 2, PendingTools: []string{}, HasResult: true, StreamEnded: true}
	if !reflect.DeepEqual(stats, want) {
		t.Errorf("final stats = %+v, want %+v", stats, want)
	}
	if v.HasIssues() {
		t.Errorf("complete stream reported issues: %+v", v.GetIssues())
	}
}

func TestStreamValidator_MissingToolResult(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()
	v.TrackMessage(toolUse("a", "b"))
	v.TrackMessage(toolResult("a"))
	v.TrackMessage(&ResultMessage{})

	if v.HasIssues() {
		t.Errorf("issues before the stream ended: %+v", v.GetIssues())
	}
	v.MarkStreamEnd()

	want := []StreamIssue{{
		Type:        "missing_tool_result",
		Description: "Tool was requested but result was never received",
		ToolUseID:   "b",
	}}
	if got := v.GetIssues(); !reflect.DeepEqual(got, want) {
		t.Errorf("issues = %+v, want %+v", got, want)
	}
	if !v.HasIssues() {
		t.Error("HasIssues() = false")
	}
}

func TestStreamValidator_MissingResultMessage(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()
	v.TrackMessage(toolUse("a"))
	v.TrackMessage(toolResult("a"))
	v.MarkStreamEnd()

	want := []StreamIssue{{Type: "missing_result_message", Description: "Stream ended without result message"}}
	if got := v.GetIssues(); !reflect.DeepEqual(got, want) {
		t.Errorf("issues = %+v, want %+v", got, want)
	}
}

func TestStreamValidator_NoToolsNoResultIsFine(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()
	v.TrackMessage(&AssistantMessage{Content: []ContentBlock{&TextBlock{Text: "hi"}}})
	v.TrackMessage(&UserMessage{Content: "plain string content"})
	v.TrackMessage(&SystemMessage{Subtype: "init"})
	v.TrackMessage(&StreamEvent{})
	v.TrackMessage(nil)
	v.MarkStreamEnd()

	if v.HasIssues() {
		t.Errorf("a tool-free stream without a result reported issues: %+v", v.GetIssues())
	}
	stats := v.GetStats()
	if stats.ToolsRequested != 0 || stats.ToolsReceived != 0 || stats.HasResult || !stats.StreamEnded {
		t.Errorf("stats = %+v", stats)
	}
}

func TestStreamValidator_ExtraToolResult(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()
	v.TrackMessage(toolUse("a"))
	v.TrackMessage(toolResult("ghost", "a"))

	want := []StreamIssue{{
		Type:        "extra_tool_result",
		Description: "Received tool result without corresponding tool request",
		ToolUseID:   "ghost",
	}}
	if got := v.GetIssues(); !reflect.DeepEqual(got, want) {
		t.Errorf("issues = %+v, want %+v", got, want)
	}
	stats := v.GetStats()
	if stats.ToolsRequested != 1 || stats.ToolsReceived != 2 || len(stats.PendingTools) != 0 {
		t.Errorf("stats = %+v, want 1 requested, 2 received, none pending", stats)
	}
}

func TestStreamValidator_AllIssuesTogether(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()
	v.TrackMessage(toolUse("a", "b"))
	v.TrackMessage(toolResult("ghost"))
	v.MarkStreamEnd()

	byType := map[string][]string{}
	for _, issue := range v.GetIssues() {
		byType[issue.Type] = append(byType[issue.Type], issue.ToolUseID)
	}
	sort.Strings(byType["missing_tool_result"])
	want := map[string][]string{
		"extra_tool_result":      {"ghost"},
		"missing_tool_result":    {"a", "b"},
		"missing_result_message": {""},
	}
	if !reflect.DeepEqual(byType, want) {
		t.Errorf("issues by type = %v, want %v", byType, want)
	}
}

func TestStreamValidator_DuplicateIDsCountOnce(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()
	v.TrackMessage(toolUse("a"))
	v.TrackMessage(toolUse("a"))
	v.TrackMessage(toolResult("a"))
	v.TrackMessage(toolResult("a"))

	stats := v.GetStats()
	if stats.ToolsRequested != 1 || stats.ToolsReceived != 1 || len(stats.PendingTools) != 0 {
		t.Errorf("stats = %+v, want each id counted once", stats)
	}
	if v.HasIssues() {
		t.Errorf("issues = %+v", v.GetIssues())
	}
}

func TestStreamValidator_GetIssuesReturnsCopy(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()
	v.TrackMessage(toolResult("ghost"))

	issues := v.GetIssues()
	issues[0].Type = "tampered"
	if got := v.GetIssues()[0].Type; got != "extra_tool_result" {
		t.Errorf("mutating the returned slice changed validator state: %q", got)
	}
}

func TestStreamValidator_Concurrent(t *testing.T) {
	t.Parallel()
	v := NewStreamValidator()
	ids := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v.TrackMessage(toolUse(id))
			_ = v.GetStats()
			_ = v.HasIssues()
			v.TrackMessage(toolResult(id))
			_ = v.GetIssues()
		}()
	}
	wg.Wait()
	v.TrackMessage(&ResultMessage{})
	v.MarkStreamEnd()

	stats := v.GetStats()
	if stats.ToolsRequested != len(ids) || stats.ToolsReceived != len(ids) || len(stats.PendingTools) != 0 {
		t.Errorf("stats = %+v", stats)
	}
	if v.HasIssues() {
		t.Errorf("issues = %+v", v.GetIssues())
	}
}
