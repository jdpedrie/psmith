package history

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/server/store"
)

type choicesRulePlugin struct{}

func (choicesRulePlugin) Name() string        { return "test-rule" }
func (choicesRulePlugin) DisplayName() string { return "Test Rule" }
func (choicesRulePlugin) Description() string { return "test" }
func (choicesRulePlugin) ExpiringBlockRules() []pluginapi.ExpiringRule {
	return []pluginapi.ExpiringRule{{Open: "<c>", Close: "</c>", After: 0}, {Inline: true, After: -1}}
}

func markStripped(t *testing.T, q *store.Queries, id uuid.UUID, age int32) {
	t.Helper()
	if err := q.SetMessagesBlocksStrippedAge(context.Background(), store.SetMessagesBlocksStrippedAgeParams{
		Ids: []uuid.UUID{id}, Ages: []int32{age},
	}); err != nil {
		t.Fatalf("SetMessagesBlocksStrippedAge: %v", err)
	}
}

// Position never strips a block. Only the recorded decision does, and then
// only the blocks whose lifetime is below the recorded age.
func TestBuild_ExpiringBlocks_StripOnlyWhatWasRecorded(t *testing.T) {
	t.Parallel()
	f := seedConversation(t)

	status := "<expires after=\"1\">\nStatus: day 3.\n</expires>"
	plan := "<expires after=\"4\">plan</expires>"
	sys := insertMessage(t, f.q, f.ctxRow.ID, nil, "system", "sys")
	u1 := insertMessage(t, f.q, f.ctxRow.ID, &sys.ID, "user", "<expires after=\"0\">typed by the user</expires>")
	a1 := insertMessage(t, f.q, f.ctxRow.ID, &u1.ID, "assistant", status+"\n\nOne.\n\n"+plan)
	u2 := insertMessage(t, f.q, f.ctxRow.ID, &a1.ID, "user", "go on")
	a2 := insertMessage(t, f.q, f.ctxRow.ID, &u2.ID, "assistant", status+"\n\nTwo. <c>A) x</c>")
	u3 := insertMessage(t, f.q, f.ctxRow.ID, &a2.ID, "user", "and then")
	a3 := insertMessage(t, f.q, f.ctxRow.ID, &u3.ID, "assistant", "Three.")

	build := func() []string {
		t.Helper()
		wire, err := Build(context.Background(), f.q, Params{
			Conversation: f.conv, LeafMessageID: &a3.ID, DestProviderType: "anthropic",
			Plugins: pluginapi.Pipeline{choicesRulePlugin{}},
		})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		out := make([]string, len(wire))
		for i, w := range wire {
			out[i] = w.Content
		}
		return out
	}

	before := build()
	if before[2] != a1.Content || before[4] != a2.Content {
		t.Fatalf("nothing is recorded, so nothing may be stripped: %q / %q", before[2], before[4])
	}

	// a1 stripped at age 2: its after=1 block goes, its after=4 block stays.
	// a2 stripped at age 1: the plugin's after=0 block goes, after=1 stays.
	markStripped(t, f.q, a1.ID, 2)
	markStripped(t, f.q, a2.ID, 1)
	// A user message is never stripped, recorded or not.
	markStripped(t, f.q, u1.ID, 9)

	after := build()
	if want := "One.\n\n" + plan; after[2] != want {
		t.Errorf("a1 = %q, want %q", after[2], want)
	}
	if want := status + "\n\nTwo."; after[4] != want {
		t.Errorf("a2 = %q, want %q", after[4], want)
	}
	if after[1] != u1.Content {
		t.Errorf("user message changed: %q", after[1])
	}
	// A profile with no plugin declaring the tag sends it as written, even
	// where a strip was recorded while one was attached.
	bare, err := Build(context.Background(), f.q, Params{
		Conversation: f.conv, LeafMessageID: &a3.ID, DestProviderType: "anthropic",
	})
	if err != nil {
		t.Fatalf("Build without plugins: %v", err)
	}
	if bare[2].Content != a1.Content || bare[4].Content != a2.Content {
		t.Errorf("no rules, so nothing may be stripped: %q / %q", bare[2].Content, bare[4].Content)
	}

	again := build()
	for i := range after {
		if after[i] != again[i] {
			t.Errorf("message %d differs between two builds: %q vs %q", i, after[i], again[i])
		}
	}
}
