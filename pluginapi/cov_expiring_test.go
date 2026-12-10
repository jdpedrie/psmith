package pluginapi

import (
	"reflect"
	"testing"
)

var covScratch = []ExpiringRule{{Open: "<scratch>", Close: "</scratch>", After: 0, Hidden: true}}

func covAge(n int32) *int32 { return &n }

func TestFindExpiredOnChain(t *testing.T) {
	t.Parallel()

	t.Run("nothing expired", func(t *testing.T) {
		got := FindExpiredOnChain([]ChainMessage{
			{Content: "hi"},
			{Reply: true, Content: "A<scratch>x</scratch>"},
		}, covScratch)
		if !reflect.DeepEqual(got, ExpiredOnChain{}) {
			t.Errorf("got %+v, want zero", got)
		}
	})

	t.Run("one expired block moves everything after it", func(t *testing.T) {
		chain := []ChainMessage{
			{Content: "hi"},
			// Two later replies: age 2, lifetime 0, so expired.
			{Reply: true, Content: "A<scratch>xx</scratch>B"},
			{Content: "next"},
			// Already stripped at age 1: contributes its stripped wire form.
			{Reply: true, Content: "C<scratch>y</scratch>", StrippedAge: covAge(1)},
			{Content: "q"},
			// Newest reply: age 0, block still live, sent whole.
			{Reply: true, Content: "D<scratch>z</scratch>"},
		}
		got := FindExpiredOnChain(chain, covScratch)
		want := ExpiredOnChain{
			Messages:     []int{1},
			Ages:         []int32{2},
			ExpiredBytes: len("<scratch>xx</scratch>"),
			TailBytes:    len("B") + len("next") + len("C") + len("q") + len("D<scratch>z</scratch>"),
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got  %+v\nwant %+v", got, want)
		}
	})

	t.Run("second expired message adds what it keeps to the tail", func(t *testing.T) {
		chain := []ChainMessage{
			{Reply: true, Content: "A<scratch>xx</scratch>B"},
			{Content: "u"},
			{Reply: true, Content: "C<scratch>y</scratch>E"},
			{Content: "u2"},
			{Reply: true, Content: "end"},
		}
		got := FindExpiredOnChain(chain, covScratch)
		want := ExpiredOnChain{
			Messages:     []int{0, 2},
			Ages:         []int32{2, 1},
			ExpiredBytes: len("<scratch>xx</scratch>") + len("<scratch>y</scratch>"),
			TailBytes:    len("B") + len("u") + len("CE") + len("u2") + len("end"),
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got  %+v\nwant %+v", got, want)
		}
	})

	t.Run("a user message is never scanned for blocks", func(t *testing.T) {
		got := FindExpiredOnChain([]ChainMessage{
			{Content: "quote: <scratch>x</scratch>"},
			{Reply: true, Content: "one"},
			{Reply: true, Content: "two"},
		}, covScratch)
		if len(got.Messages) != 0 || got.ExpiredBytes != 0 || got.TailBytes != 0 {
			t.Errorf("got %+v", got)
		}
	})
}

func TestFindExpiringBlocks_FenceEdges(t *testing.T) {
	t.Parallel()
	// An unterminated fence on the last line, with no newline after it, ends
	// the scan: the block before it is still found.
	blocks := FindExpiringBlocks("<scratch>a</scratch>\n```", covScratch)
	if len(blocks) != 1 || blocks[0].Start != 0 || blocks[0].End != len("<scratch>a</scratch>") {
		t.Errorf("blocks = %+v", blocks)
	}
	// Two backticks are not a fence, so the block on the next line counts.
	blocks = FindExpiringBlocks("``x\n<scratch>a</scratch>\n``x", covScratch)
	if len(blocks) != 1 || blocks[0].Start != 4 {
		t.Errorf("two-backtick line treated as a fence: %+v", blocks)
	}
	// Three are, so the same block inside one does not.
	if blocks := FindExpiringBlocks("```\n<scratch>a</scratch>\n```", covScratch); len(blocks) != 0 {
		t.Errorf("block found inside a fence: %+v", blocks)
	}
}

func TestUnwrapExpiringBlocks_BlockEndingALineTakesItsLeadingSpace(t *testing.T) {
	t.Parallel()
	got := UnwrapExpiringBlocks("Hello <scratch>x</scratch>\nNext", covScratch)
	if got != "Hello\nNext" {
		t.Errorf("got %q", got)
	}
}

func TestUnwrapExpiringBlocksStreaming_OpenTagAfterClosedFence(t *testing.T) {
	t.Parallel()
	rules := []ExpiringRule{{Inline: true, After: 1}}
	got := UnwrapExpiringBlocksStreaming("```\ncode\n```\n<expires after=\"1\" hidden>secret so f", rules)
	if got != "```\ncode\n```" {
		t.Errorf("closed fence: got %q", got)
	}
	// Inside a fence that is still open the tag is literal text.
	in := "```\ncode\n<expires after=\"1\" hidden>secret"
	if got := UnwrapExpiringBlocksStreaming(in, rules); got != in {
		t.Errorf("open fence: got %q", got)
	}
}
