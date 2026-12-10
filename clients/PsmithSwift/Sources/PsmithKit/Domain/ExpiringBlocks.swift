import Foundation

/// The inline `<expires after="N" [hidden]>…</expires>` tag, as the chat
/// shows it while a reply is still arriving. The server unwraps settled
/// messages; this is the same rule for text it hasn't seen whole yet.
/// The tag only means something in a conversation whose pipeline turns it
/// on (`PsmithConversation.inlineExpiringTag`); elsewhere it is text.
/// It must agree with `UnwrapExpiringBlocksStreaming` in
/// pluginapi/expiring.go, or a reply changes shape when it settles.
public enum ExpiringBlocks {
    /// A shown block becomes its body and a hidden block disappears. A
    /// block whose close hasn't streamed yet is treated as closed at the
    /// end, and a tag the model is halfway through typing is held back,
    /// so no delimiter and no hidden word reaches the screen. With no
    /// `tag` the text comes back exactly as given.
    public static func streamingDisplayText(_ text: String, tag: PsmithInlineExpiringTag?) -> String {
        guard let tag, text.utf8.contains(UInt8(ascii: "<")) else { return text }
        var content = Array(text.utf8)
        let cut = partialTag(content)
        if cut == nil, firstIndex(of: openName, in: content, from: 0) == nil { return text }
        if let cut { content.removeSubrange(cut...) }
        if let open = lastIndex(of: openName, in: content),
           firstIndex(of: closeTag, in: content, from: open) == nil,
           parseOpen(content, at: open, rule: tag) != nil,
           !insideFence(content[..<open]) {
            content += closeTag
        }
        // Every cut and splice lands on an ASCII byte, so this stays valid UTF-8.
        return String(decoding: unwrap(content, rule: tag), as: UTF8.self)
    }

    // MARK: - Bytes

    private static let openName = Array("<expires".utf8)
    private static let closeTag = Array("</expires>".utf8)
    private static let lt = UInt8(ascii: "<")
    private static let gt = UInt8(ascii: ">")
    private static let nl = UInt8(ascii: "\n")
    private static let space = UInt8(ascii: " ")
    private static let tab = UInt8(ascii: "\t")
    private static let dquote = UInt8(ascii: "\"")
    private static let squote = UInt8(ascii: "'")

    private static func isSpace(_ b: UInt8) -> Bool {
        b == space || b == tab || b == nl || b == 0x0C || b == 0x0D
    }

    private static func isLetter(_ b: UInt8) -> Bool {
        (b >= 0x41 && b <= 0x5A) || (b >= 0x61 && b <= 0x7A)
    }

    private static func hasPrefix(_ needle: [UInt8], in s: [UInt8], at i: Int) -> Bool {
        guard i + needle.count <= s.count else { return false }
        for k in 0..<needle.count where s[i + k] != needle[k] { return false }
        return true
    }

    private static func firstIndex(of needle: [UInt8], in s: [UInt8], from: Int) -> Int? {
        guard s.count >= needle.count else { return nil }
        var i = from
        while i + needle.count <= s.count {
            if s[i] == needle[0], hasPrefix(needle, in: s, at: i) { return i }
            i += 1
        }
        return nil
    }

    private static func lastIndex(of needle: [UInt8], in s: [UInt8]) -> Int? {
        var i = s.count - needle.count
        while i >= 0 {
            if s[i] == needle[0], hasPrefix(needle, in: s, at: i) { return i }
            i -= 1
        }
        return nil
    }

    // MARK: - Tags

    /// Where a trailing, unfinished `<expires …` or `</expires` starts.
    private static func partialTag(_ s: [UInt8]) -> Int? {
        guard let start = s.lastIndex(of: lt), !s[start...].contains(gt) else { return nil }
        let tail = Array(s[start...])
        if openName.starts(with: tail) || closeTag.starts(with: tail) { return start }
        if tail.starts(with: openName), [space, tab, nl].contains(tail[openName.count]) { return start }
        return nil
    }

    private struct OpenTag {
        var length: Int
        var hidden: Bool
    }

    /// Reads an opening tag at `i`. `rule` supplies what the tag leaves
    /// out. A tag with a bad `after`, or with none when `rule` has no
    /// default lifetime, is not a block: guessing a lifetime would hide
    /// text nobody marked.
    private static func parseOpen(_ s: [UInt8], at i: Int, rule: PsmithInlineExpiringTag) -> OpenTag? {
        guard hasPrefix(openName, in: s, at: i) else { return nil }
        var p = i + openName.count
        var after = rule.defaultAfter
        var hidden = rule.hiddenByDefault
        while true {
            let wsStart = p
            while p < s.count, isSpace(s[p]) { p += 1 }
            guard p < s.count else { return nil }
            if s[p] == gt {
                guard let after, after >= 0 else { return nil }
                return OpenTag(length: p + 1 - i, hidden: hidden)
            }
            guard p > wsStart else { return nil }
            let nameStart = p
            while p < s.count, isLetter(s[p]) { p += 1 }
            guard p > nameStart else { return nil }
            let name = String(decoding: s[nameStart..<p], as: UTF8.self).lowercased()

            var value = ""
            var q = p
            while q < s.count, isSpace(s[q]) { q += 1 }
            if q < s.count, s[q] == UInt8(ascii: "=") {
                q += 1
                while q < s.count, isSpace(s[q]) { q += 1 }
                guard q < s.count else { return nil }
                let valueStart: Int
                let valueEnd: Int
                if s[q] == dquote || s[q] == squote {
                    let quote = s[q]
                    valueStart = q + 1
                    var e = valueStart
                    while e < s.count, s[e] != quote {
                        if s[e] == lt || s[e] == gt { return nil }
                        e += 1
                    }
                    guard e < s.count else { return nil }
                    valueEnd = e
                    p = e + 1
                } else {
                    valueStart = q
                    var e = q
                    while e < s.count, !isSpace(s[e]), ![dquote, squote, lt, gt].contains(s[e]) { e += 1 }
                    guard e > valueStart else { return nil }
                    valueEnd = e
                    p = e
                }
                value = String(decoding: s[valueStart..<valueEnd], as: UTF8.self)
            }

            switch name {
            case "after":
                guard let n = Int(value.trimmingCharacters(in: .whitespacesAndNewlines)), n >= 0 else { return nil }
                after = n
            case "hidden":
                hidden = value.lowercased() != "false"
            default:
                break
            }
        }
    }

    // MARK: - Fences

    private struct Fence {
        var char: UInt8
        var count: Int

        func closes(_ open: Fence) -> Bool { char == open.char && count >= open.count }
    }

    /// The fence marker (three or more backticks or tildes) when the bytes
    /// from `i` begin a fence line, allowing the indentation Markdown does.
    private static func fence(_ s: ArraySlice<UInt8>, at i: Int) -> Fence? {
        var p = i
        while p < s.endIndex, s[p] == space { p += 1 }
        guard p - i <= 3, p < s.endIndex else { return nil }
        let c = s[p]
        guard c == UInt8(ascii: "`") || c == UInt8(ascii: "~") else { return nil }
        var n = 0
        while p + n < s.endIndex, s[p + n] == c { n += 1 }
        return n >= 3 ? Fence(char: c, count: n) : nil
    }

    /// Whether `text` ends inside an open fenced code block.
    private static func insideFence(_ text: ArraySlice<UInt8>) -> Bool {
        var open: Fence?
        var lineStart = text.startIndex
        while lineStart <= text.endIndex {
            if let f = fence(text, at: lineStart) {
                if let o = open {
                    if f.closes(o) { open = nil }
                } else {
                    open = f
                }
            }
            guard let next = text[lineStart...].firstIndex(of: nl) else { break }
            lineStart = next + 1
        }
        return open != nil
    }

    // MARK: - Blocks

    private struct Block {
        var start: Int
        var end: Int
        var bodyStart: Int
        var bodyEnd: Int
        var hidden: Bool
    }

    /// The closed blocks outside code fences, in order. Blocks don't nest:
    /// the outermost wins.
    private static func findBlocks(_ s: [UInt8], rule: PsmithInlineExpiringTag) -> [Block] {
        var out: [Block] = []
        var open: Fence?
        var lineStart = true
        var i = 0
        while i < s.count {
            if lineStart, let f = fence(s[...], at: i) {
                if let o = open {
                    if f.closes(o) { open = nil }
                } else {
                    open = f
                }
                guard let next = s[i...].firstIndex(of: nl) else { break }
                i = next + 1
                continue
            }
            lineStart = s[i] == nl
            if open == nil, s[i] == lt, let tag = parseOpen(s, at: i, rule: rule),
               let close = firstIndex(of: closeTag, in: s, from: i + tag.length) {
                out.append(Block(start: i, end: close + closeTag.count,
                                 bodyStart: i + tag.length, bodyEnd: close, hidden: tag.hidden))
                i = close + closeTag.count
                lineStart = false
                continue
            }
            i += 1
        }
        return out
    }

    private static func unwrap(_ s: [UInt8], rule: PsmithInlineExpiringTag) -> [UInt8] {
        let blocks = findBlocks(s, rule: rule)
        guard !blocks.isEmpty else { return s }
        let blank: Set<UInt8> = [space, tab]
        let blankOrNewline: Set<UInt8> = [space, tab, nl]
        var out: [UInt8] = []
        var last = 0
        for b in blocks {
            out += s[last..<b.start]
            last = b.end
            if !b.hidden {
                var body = s[b.bodyStart..<b.bodyEnd]
                while body.first == nl { body.removeFirst() }
                while body.last == nl { body.removeLast() }
                if !body.isEmpty {
                    out += body
                    continue
                }
            }
            // A removed block standing on its own lines takes the blank
            // lines around it. One ending a line takes the spaces before
            // it. One inside a sentence leaves the sentence as written.
            var leadEnd = out.count
            while leadEnd > 0, blank.contains(out[leadEnd - 1]) { leadEnd -= 1 }
            var trailStart = last
            while trailStart < s.count, blank.contains(s[trailStart]) { trailStart += 1 }
            guard trailStart == s.count || s[trailStart] == nl else { continue }
            if leadEnd > 0, out[leadEnd - 1] != nl {
                out.removeSubrange(leadEnd...)
                continue
            }
            var beforeEnd = leadEnd
            while beforeEnd > 0, blankOrNewline.contains(out[beforeEnd - 1]) { beforeEnd -= 1 }
            var afterStart = trailStart
            while afterStart < s.count, blankOrNewline.contains(s[afterStart]) { afterStart += 1 }
            out.removeSubrange(beforeEnd...)
            if beforeEnd > 0, afterStart < s.count { out += [nl, nl] }
            last = afterStart
        }
        out += s[last...]
        return out
    }
}
