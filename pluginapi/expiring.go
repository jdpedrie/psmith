package pluginapi

import (
	"regexp"
	"strconv"
	"strings"
)

// Expiring blocks: spans of an assistant message that are sent to the model
// for a few turns and then dropped from the wire prefix. The stored message
// keeps them. See docs/design/expiring-blocks.md.

// ExpiringRule declares a delimited region with a lifetime.
type ExpiringRule struct {
	// Open and Close are the literal delimiters. Both are part of the block.
	Open, Close string
	// After is how many later assistant replies the block outlives. 0 means
	// it is expired as soon as one later reply exists. -1 means it is never
	// worth sending back, even in the reply the user is answering.
	After int
	// Hidden keeps the block out of the chat entirely.
	Hidden bool
	// Inline makes this the rule for the `<expires after="N" [hidden]>` tag,
	// whose lifetime and visibility the model writes per block. Open and
	// Close are ignored. After and Hidden become the defaults for a tag that
	// leaves the attribute out; After -1 means there is no default lifetime
	// and such a tag is plain text. Without an Inline rule the tag is plain
	// text everywhere.
	Inline bool
	// Stub replaces a stripped block on the wire. Usually empty.
	Stub string
}

// ExpiringBlockProvider is implemented by plugins whose model output carries
// regions worth sending for only a few turns.
type ExpiringBlockProvider interface {
	ExpiringBlockRules() []ExpiringRule
}

// ExpiringRules collects every plugin's rules in pipeline order, dropping
// any that can't match. Only the first Inline rule is kept.
func (p Pipeline) ExpiringRules() []ExpiringRule {
	var out []ExpiringRule
	inline := false
	for _, pl := range p {
		if e, ok := pl.(ExpiringBlockProvider); ok {
			for _, r := range e.ExpiringBlockRules() {
				switch {
				case r.After < -1:
				case r.Inline:
					if !inline {
						inline = true
						out = append(out, ExpiringRule{Inline: true, After: r.After, Hidden: r.Hidden})
					}
				case r.Open != "" && r.Close != "":
					out = append(out, r)
				}
			}
		}
	}
	return out
}

// InlineExpiringRule returns the Inline rule in rules, if there is one.
func InlineExpiringRule(rules []ExpiringRule) (ExpiringRule, bool) {
	for _, r := range rules {
		if r.Inline {
			return r, true
		}
	}
	return ExpiringRule{}, false
}

// ExpiringBlock is one block found in a message. Offsets are bytes.
type ExpiringBlock struct {
	// Start and End span the block including its delimiters.
	Start, End int
	// BodyStart and BodyEnd span what sits between the delimiters.
	BodyStart, BodyEnd int
	After              int
	Hidden             bool
	Stub               string
	// Inline is true for the built-in `<expires>` tag, whose delimiters are
	// never shown. A plugin's own delimiters are left for its display code.
	Inline bool
}

const inlineExpiresClose = "</expires>"

var (
	inlineExpiresOpen = regexp.MustCompile(`^<expires((?:\s+[a-zA-Z]+(?:\s*=\s*(?:"[^"<>]*"|'[^'<>]*'|[^\s"'<>]+))?)*)\s*>`)
	inlineExpiresAttr = regexp.MustCompile(`([a-zA-Z]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'<>]+)))?`)
)

// parseInlineOpen reads an `<expires after="N" [hidden]>` tag at the start of
// s. def supplies what the tag leaves out. A tag with a bad `after`, or with
// none when def has no default lifetime, is not a block: the model wrote
// something else, and guessing a lifetime would delete text nobody marked.
func parseInlineOpen(s string, def ExpiringRule) (length, after int, hidden, ok bool) {
	m := inlineExpiresOpen.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, false, false
	}
	after, hidden = def.After, def.Hidden
	for _, a := range inlineExpiresAttr.FindAllStringSubmatch(m[1], -1) {
		val := a[2] + a[3] + a[4]
		switch strings.ToLower(a[1]) {
		case "after":
			n, err := strconv.Atoi(strings.TrimSpace(val))
			if err != nil || n < 0 {
				return 0, 0, false, false
			}
			after = n
		case "hidden":
			hidden = !strings.EqualFold(val, "false")
		}
	}
	if after < 0 {
		return 0, 0, false, false
	}
	return len(m[0]), after, hidden, true
}

// FindExpiringBlocks returns the blocks in content, in order. Text inside a
// fenced code block is never a block, and neither is an opening delimiter
// with no close after it. Blocks don't nest: the outermost wins.
func FindExpiringBlocks(content string, rules []ExpiringRule) []ExpiringBlock {
	if len(rules) == 0 {
		return nil
	}
	inline, hasInline := InlineExpiringRule(rules)
	if hasInline && len(rules) == 1 && !strings.Contains(content, "<expires") {
		return nil
	}
	var out []ExpiringBlock
	inFence := false
	fence := ""
	lineStart := true
	for i := 0; i < len(content); {
		if lineStart {
			if f := fenceAt(content[i:]); f != "" {
				switch {
				case !inFence:
					inFence, fence = true, f
				case strings.HasPrefix(f, fence):
					inFence = false
				}
				nl := strings.IndexByte(content[i:], '\n')
				if nl < 0 {
					break
				}
				i += nl + 1
				continue
			}
		}
		lineStart = content[i] == '\n'
		if inFence || !(hasInline && content[i] == '<') && !anyRuleOpensAt(content[i:], rules) {
			i++
			continue
		}
		if b, ok := blockAt(content, i, rules, inline, hasInline); ok {
			out = append(out, b)
			i = b.End
			lineStart = false
			continue
		}
		i++
	}
	return out
}

// fenceAt returns the fence marker (three or more backticks or tildes) when
// s begins a fence line, allowing the indentation Markdown does.
func fenceAt(s string) string {
	t := strings.TrimLeft(s, " ")
	if len(s)-len(t) > 3 || len(t) < 3 {
		return ""
	}
	c := t[0]
	if c != '`' && c != '~' {
		return ""
	}
	n := 0
	for n < len(t) && t[n] == c {
		n++
	}
	if n < 3 {
		return ""
	}
	return t[:n]
}

func anyRuleOpensAt(s string, rules []ExpiringRule) bool {
	for _, r := range rules {
		if !r.Inline && strings.HasPrefix(s, r.Open) {
			return true
		}
	}
	return false
}

func blockAt(content string, i int, rules []ExpiringRule, inline ExpiringRule, hasInline bool) (ExpiringBlock, bool) {
	rest := content[i:]
	if n, after, hidden, ok := parseInlineOpen(rest, inline); hasInline && ok {
		if c := strings.Index(rest[n:], inlineExpiresClose); c >= 0 {
			return ExpiringBlock{
				Start: i, End: i + n + c + len(inlineExpiresClose),
				BodyStart: i + n, BodyEnd: i + n + c,
				After: after, Hidden: hidden, Inline: true,
			}, true
		}
	}
	for _, r := range rules {
		if r.Inline || !strings.HasPrefix(rest, r.Open) {
			continue
		}
		if c := strings.Index(rest[len(r.Open):], r.Close); c >= 0 {
			return ExpiringBlock{
				Start: i, End: i + len(r.Open) + c + len(r.Close),
				BodyStart: i + len(r.Open), BodyEnd: i + len(r.Open) + c,
				After: r.After, Hidden: r.Hidden, Stub: r.Stub,
			}, true
		}
	}
	return ExpiringBlock{}, false
}

// StripExpiringBlocks is the wire form of a message whose blocks were
// stripped at strippedAge: every block with a lifetime below it is replaced
// by its stub. The same arguments always give the same bytes.
//
// A message that was nothing but blocks strips to ExpiredPlaceholder, since
// providers refuse an empty turn.
func StripExpiringBlocks(content string, rules []ExpiringRule, strippedAge int) string {
	out := stripExpiringBlocks(content, rules, strippedAge)
	if strings.TrimSpace(out) == "" && strings.TrimSpace(content) != "" {
		return ExpiredPlaceholder
	}
	return out
}

// ExpiredPlaceholder stands in for a message whose whole content expired.
const ExpiredPlaceholder = "[expired]"

func stripExpiringBlocks(content string, rules []ExpiringRule, strippedAge int) string {
	return rewriteBlocks(content, rules, func(b ExpiringBlock) (string, bool) {
		if b.After < strippedAge {
			return b.Stub, true
		}
		return "", false
	})
}

// PendingExpiredBlocks reports what a strip at the message's current age
// would remove beyond what strippedAge already has: the offset of the first
// such block and their total size in bytes. ok is false when there is none.
func PendingExpiredBlocks(content string, rules []ExpiringRule, age int, strippedAge *int32) (first, bytes int, ok bool) {
	for _, b := range FindExpiringBlocks(content, rules) {
		if b.After >= age || strippedAge != nil && b.After < int(*strippedAge) {
			continue
		}
		if !ok {
			first, ok = b.Start, true
		}
		bytes += b.End - b.Start - len(b.Stub)
	}
	return first, bytes, ok
}

// UnwrapExpiringBlocks is what the chat shows. Hidden blocks go. An inline
// tag's delimiters go and its body stays. A plugin's shown block is left
// whole, delimiters included, for that plugin's display code.
func UnwrapExpiringBlocks(content string, rules []ExpiringRule) string {
	return rewriteBlocks(content, rules, func(b ExpiringBlock) (string, bool) {
		switch {
		case b.Hidden:
			return "", true
		case b.Inline:
			return strings.Trim(content[b.BodyStart:b.BodyEnd], "\n"), true
		}
		return "", false
	})
}

// rewriteBlocks replaces each block for which replace returns true. A block
// replaced by nothing takes its surrounding blank lines with it, so removal
// leaves one paragraph break where the block stood and none at either end.
func rewriteBlocks(content string, rules []ExpiringRule, replace func(ExpiringBlock) (string, bool)) string {
	blocks := FindExpiringBlocks(content, rules)
	if len(blocks) == 0 {
		return content
	}
	var sb strings.Builder
	last := 0
	changed := false
	for _, b := range blocks {
		with, ok := replace(b)
		if !ok {
			continue
		}
		changed = true
		sb.WriteString(content[last:b.Start])
		last = b.End
		if with != "" {
			sb.WriteString(with)
			continue
		}
		// A block standing on its own lines takes the blank lines around it.
		// One ending a line takes the spaces before it. One inside a
		// sentence leaves the sentence as it was written.
		lead := strings.TrimRight(sb.String(), " \t")
		trail := strings.TrimLeft(content[last:], " \t")
		atLineEnd := trail == "" || strings.HasPrefix(trail, "\n")
		if !atLineEnd {
			continue
		}
		if lead != "" && !strings.HasSuffix(lead, "\n") {
			sb.Reset()
			sb.WriteString(lead)
			continue
		}
		before := strings.TrimRight(lead, " \t\n")
		after := strings.TrimLeft(trail, " \t\n")
		sb.Reset()
		sb.WriteString(before)
		if before != "" && after != "" {
			sb.WriteString("\n\n")
		}
		last = len(content) - len(after)
	}
	if !changed {
		return content
	}
	sb.WriteString(content[last:])
	return sb.String()
}

// UnwrapExpiringBlocksStreaming is UnwrapExpiringBlocks for a reply that is
// still arriving. A block whose close has not streamed yet is treated as if
// it closed at the end: a hidden one shows nothing, a shown one shows its
// body so far. A tag the model is halfway through typing is held back, so
// no delimiter ever flashes on screen.
func UnwrapExpiringBlocksStreaming(content string, rules []ExpiringRule) string {
	inline, ok := InlineExpiringRule(rules)
	if !ok {
		return UnwrapExpiringBlocks(content, rules)
	}
	if cut := partialExpiresTag(content); cut >= 0 {
		content = content[:cut]
	}
	// The last opening tag with no close after it, if it is a real one.
	if open := strings.LastIndex(content, "<expires"); open >= 0 && !strings.Contains(content[open:], inlineExpiresClose) {
		if _, _, _, ok := parseInlineOpen(content[open:], inline); ok && !insideFence(content[:open]) {
			content += inlineExpiresClose
		}
	}
	return UnwrapExpiringBlocks(content, rules)
}

// partialExpiresTag finds a trailing, unfinished `<expires ...` or
// `</expires` and returns where it starts, or -1.
func partialExpiresTag(content string) int {
	lt := strings.LastIndexByte(content, '<')
	if lt < 0 || strings.IndexByte(content[lt:], '>') >= 0 {
		return -1
	}
	tail := content[lt:]
	for _, full := range []string{"<expires", inlineExpiresClose} {
		if strings.HasPrefix(full, tail) {
			return lt
		}
	}
	if strings.HasPrefix(tail, "<expires") && (tail[len("<expires")] == ' ' || tail[len("<expires")] == '\t' || tail[len("<expires")] == '\n') {
		return lt
	}
	return -1
}

// insideFence reports whether text ends inside an open fenced code block.
func insideFence(text string) bool {
	in, fence := false, ""
	for _, line := range strings.Split(text, "\n") {
		f := fenceAt(line)
		switch {
		case f == "":
		case !in:
			in, fence = true, f
		case strings.HasPrefix(f, fence):
			in = false
		}
	}
	return in
}

// ChainMessage is one message of a branch as the wire will carry it, oldest
// first. Rows that never reach the wire are left out by the caller.
type ChainMessage struct {
	// Reply is true for an assistant message. Only a reply holds blocks, and
	// only replies count toward age.
	Reply   bool
	Content string
	// StrippedAge is the age recorded at this message's last strip.
	StrippedAge *int32
}

// ExpiredOnChain is what a strip would remove from a branch right now.
type ExpiredOnChain struct {
	// Messages indexes the chain entries holding expired, unstripped blocks.
	// Ages is the age each would be stripped at.
	Messages []int
	Ages     []int32
	// ExpiredBytes is what stripping removes. TailBytes is the content that
	// sits after the first removed block and stays: the part of a cached
	// prefix a strip would move.
	ExpiredBytes, TailBytes int
}

// FindExpiredOnChain walks a branch and reports its expired, unstripped
// blocks. A message's age is the number of replies after it.
func FindExpiredOnChain(chain []ChainMessage, rules []ExpiringRule) ExpiredOnChain {
	var out ExpiredOnChain
	ages := make([]int, len(chain))
	later := 0
	for i := len(chain) - 1; i >= 0; i-- {
		ages[i] = later
		if chain[i].Reply {
			later++
		}
	}
	found := false
	for i, m := range chain {
		wire := m.Content
		if m.Reply {
			if first, bytes, ok := PendingExpiredBlocks(m.Content, rules, ages[i], m.StrippedAge); ok {
				out.Messages = append(out.Messages, i)
				out.Ages = append(out.Ages, int32(ages[i]))
				out.ExpiredBytes += bytes
				if found {
					out.TailBytes += len(m.Content) - bytes
				} else {
					found = true
					out.TailBytes = len(m.Content) - first - bytes
				}
				continue
			}
			if m.StrippedAge != nil {
				wire = StripExpiringBlocks(m.Content, rules, int(*m.StrippedAge))
			}
		}
		if found {
			out.TailBytes += len(wire)
		}
	}
	return out
}
