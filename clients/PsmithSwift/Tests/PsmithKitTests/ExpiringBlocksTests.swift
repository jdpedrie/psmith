import Foundation
import Testing
@testable import PsmithKit

/// Pure tests for the streaming unwrap of `<expires>` blocks. The cases
/// mirror `TestUnwrapExpiringBlocksStreaming_*` and the `TestInlineTag_*`
/// cases in pluginapi/expiring_test.go: the two must agree, or a reply changes
/// shape when it settles. No server.
@Suite("Expiring blocks")
struct ExpiringBlocksTests {
    /// The tag switched on with no defaults.
    private let on = PsmithInlineExpiringTag()

    private func check(_ cases: [(name: String, in: String, want: String)]) {
        for c in cases {
            let got = ExpiringBlocks.streamingDisplayText(c.in, tag: on)
            #expect(got == c.want, "\(c.name): got \(String(reflecting: got))")
        }
    }

    @Test func noPrefixOfAStreamingReplyLeaks() {
        let full = "Intro.\n\n<expires after=\"2\">\nStatus: day 3.\n</expires>\n\n<expires after=\"1\" hidden>\nSECRET plan\n</expires>\n\nThe door opens."
        var prefix = ""
        for ch in full {
            prefix.append(ch)
            let got = ExpiringBlocks.streamingDisplayText(prefix, tag: on)
            for leak in ["<", ">", "expires", "SECRET", "after=", "hidden"] where got.contains(leak) {
                Issue.record("prefix \(String(reflecting: prefix)) shows \(leak): \(String(reflecting: got))")
                return
            }
        }
        #expect(ExpiringBlocks.streamingDisplayText(full, tag: on) == "Intro.\n\nStatus: day 3.\n\nThe door opens.")
    }

    @Test func streamingCases() {
        check([
            ("shown block still open shows its body", "A\n\n<expires after=\"2\">\nStatus: da", "A\n\nStatus: da"),
            ("hidden block still open shows nothing", "A\n\n<expires after=\"2\" hidden>\nplan so f", "A"),
            ("other tags are not held back", "a <b", "a <b"),
            ("less-than in prose", "if a < b then", "if a < b then"),
            ("a tag with a bad lifetime is text", "<expires after=\"x\">kept", "<expires after=\"x\">kept"),
            ("open fence is left alone", "```\n<expires after=\"1\">x", "```\n<expires after=\"1\">x"),
            ("no blocks", "plain", "plain"),
            ("empty", "", ""),
        ])
    }

    @Test func aTagBeingTypedIsHeldBack() {
        for tail in ["<", "<e", "<exp", "<expires", "<expires ", "<expires after", "<expires after=\"2\"",
                     "<expires after=\"2\" hidden", "<expires\tafter=1", "<expires\nafter=1"] {
            #expect(ExpiringBlocks.streamingDisplayText("Intro. " + tail, tag: on) == "Intro. ", "\(String(reflecting: tail))")
        }
        for tail in ["</", "</e", "</expi", "</expires"] {
            let got = ExpiringBlocks.streamingDisplayText("A <expires after=\"1\">body" + tail, tag: on)
            #expect(got == "A body", "\(String(reflecting: tail))")
        }
        // Not a prefix of the tag, so not ours to hold.
        check([
            ("another tag name", "a <expiresoon", "a <expiresoon"),
            ("another close", "a </exit", "a </exit"),
            ("an earlier less-than", "1 < 2 and <b>bold</b>", "1 < 2 and <b>bold</b>"),
        ])
    }

    @Test func completeBlocks() {
        check([
            ("shown keeps its body", "A\n\n<expires after=\"2\">\nStatus: day 3.\n</expires>\n\nB", "A\n\nStatus: day 3.\n\nB"),
            ("shown mid-sentence", "The key <expires after=\"1\">(brass)</expires> turns.", "The key (brass) turns."),
            ("hidden goes", "A\n\n<expires after=\"2\" hidden>\nplan\n</expires>\n\nB", "A\n\nB"),
            ("hidden at the end", "A\n\n<expires after=\"2\" hidden>plan</expires>", "A"),
            ("hidden at the start", "<expires after=\"2\" hidden>plan</expires>\n\nB", "B"),
            ("hidden mid-sentence", "The key <expires after=\"0\" hidden>(brass)</expires> turns.", "The key  turns."),
            ("hidden ending a line", "The key turns. <expires after=\"0\" hidden>plan</expires>\nNext.", "The key turns.\nNext."),
            ("only a hidden block", "<expires after=\"0\" hidden>only</expires>", ""),
            ("two blocks", "<expires after=\"1\" hidden>a</expires>\n\nMid\n\n<expires after=\"1\">b</expires>", "Mid\n\nb"),
            ("a block swallows a tag inside it", "<expires after=\"1\">a <expires after=\"2\" hidden>b</expires> c", "a <expires after=\"2\" hidden>b c"),
            ("other markup untouched", "plain <b>text</b>", "plain <b>text</b>"),
            ("text past ASCII survives", "Zoë — 日本 <expires after=\"1\" hidden>秘密</expires> 🙂 fin", "Zoë — 日本  🙂 fin"),
        ])
    }

    @Test func attributes() {
        // Shown blocks unwrap to "x", hidden ones to nothing, and a tag
        // that isn't a block is left as written.
        let shown = [
            "<expires after=\"2\">x</expires>",
            "<expires after='3'>x</expires>",
            "<expires after=4>x</expires>",
            "<expires after=\"0\">x</expires>",
            "<expires after = \"2\" >x</expires>",
            "<expires after=\"2\" hidden=\"false\">x</expires>",
            "<expires after=\"2\" hidden=FALSE>x</expires>",
            "<expires after=\"2\" why=\"status\">x</expires>",
            "<expires AFTER=\"2\">x</expires>",
        ]
        for tag in shown { #expect(ExpiringBlocks.streamingDisplayText(tag, tag: on) == "x", "\(tag)") }

        let hidden = [
            "<expires after=\"2\" hidden>x</expires>",
            "<expires after=\"2\" hidden=\"true\">x</expires>",
            "<expires hidden after=\"1\">x</expires>",
            "<expires after=2 hidden>x</expires>",
            "<expires after='2' hidden=''>x</expires>",
        ]
        for tag in hidden { #expect(ExpiringBlocks.streamingDisplayText(tag, tag: on) == "", "\(tag)") }

        let text = [
            "<expires>x</expires>",
            "<expires after=\"\">x</expires>",
            "<expires after=\"-1\">x</expires>",
            "<expires after=\"soon\">x</expires>",
            "<expires after=\"2\" after=\"x\">x</expires>",
            "<expires after=>x</expires>",
            "<expires after=\"2\"hidden>x</expires>",
            "<expires after=\"2\" 9>x</expires>",
            "<expiresoon after=\"2\">x</expires>",
        ]
        for tag in text { #expect(ExpiringBlocks.streamingDisplayText(tag, tag: on) == tag, "\(tag)") }
    }

    @Test func codeFencesAreLeftAlone() {
        let fenced = "Use it like this:\n\n```xml\n<expires after=\"2\">x</expires>\n```\n\n"
        let tilde = "\n\n~~~~\n<expires after=\"2\" hidden>y</expires>\n~~~\nstill fenced <expires after=\"2\">z</expires>\n~~~~\n"
        #expect(ExpiringBlocks.streamingDisplayText(fenced + "<expires after=\"1\">real</expires>" + tilde, tag: on) == fenced + "real" + tilde)

        check([
            ("unterminated fence, closed block", "```\n<expires after=\"1\">x</expires>", "```\n<expires after=\"1\">x</expires>"),
            ("unterminated fence, hidden open block", "~~~\n<expires after=\"1\" hidden>x", "~~~\n<expires after=\"1\" hidden>x"),
            ("indented fence", "   ```\n<expires after=\"1\">x</expires>\n   ```", "   ```\n<expires after=\"1\">x</expires>\n   ```"),
            ("four spaces is not a fence", "    ```\n<expires after=\"1\">x</expires>", "    ```\nx"),
            ("a closed fence ends", "```\ncode\n```\n<expires after=\"1\" hidden>x", "```\ncode\n```"),
            ("a shorter fence doesn't close", "````\n```\n<expires after=\"1\" hidden>x", "````\n```\n<expires after=\"1\" hidden>x"),
            ("the other fence character doesn't close", "```\n~~~\n<expires after=\"1\" hidden>x", "```\n~~~\n<expires after=\"1\" hidden>x"),
        ])
    }

    @Test func withoutARuleTheTagIsPlainText() {
        let full = "Intro.\n\n<expires after=\"2\">\nStatus: day 3.\n</expires>\n\n<expires after=\"1\" hidden>\nSECRET plan\n</expires>\n\nThe door opens."
        var prefix = ""
        for ch in full {
            prefix.append(ch)
            #expect(ExpiringBlocks.streamingDisplayText(prefix, tag: nil) == prefix)
        }
        for s in ["A <expires aft", "A\n\n<expires after=\"0\" hidden>plan</expires>\n\nB",
                  "<expires after=\"2\" hidden>plan so f", "<expires>x</expires>", "body</expi", "plain", ""] {
            #expect(ExpiringBlocks.streamingDisplayText(s, tag: nil) == s, "\(String(reflecting: s))")
        }
    }

    @Test func theRuleSuppliesWhatATagLeavesOut() {
        let lifetime = PsmithInlineExpiringTag(defaultAfter: 3)
        let hiding = PsmithInlineExpiringTag(defaultAfter: 3, hiddenByDefault: true)
        let hidingOnly = PsmithInlineExpiringTag(hiddenByDefault: true)
        let cases: [(name: String, in: String, tag: PsmithInlineExpiringTag, want: String)] = [
            ("bare tag unwraps", "<expires>x</expires>", lifetime, "x"),
            ("bare tag mid-sentence", "The key <expires>(brass)</expires> turns.", lifetime, "The key (brass) turns."),
            ("bare tag still open shows its body", "A\n\n<expires>\nStatus: da", lifetime, "A\n\nStatus: da"),
            ("explicit hidden still hides", "A <expires hidden>x</expires>", lifetime, "A"),
            ("default lifetime of zero", "<expires>x</expires>", PsmithInlineExpiringTag(defaultAfter: 0), "x"),
            ("hidden default hides a bare tag", "A\n\n<expires>x</expires>\n\nB", hiding, "A\n\nB"),
            ("hidden default hides a tag with a lifetime", "<expires after=\"1\">x</expires>", hiding, ""),
            ("hidden default, still open", "A\n\n<expires>\nsecret so f", hiding, "A"),
            ("hidden=false overrides", "<expires hidden=\"false\">x</expires>", hiding, "x"),
            ("hidden=false with a lifetime", "<expires after=\"0\" hidden=\"false\">x</expires>", hiding, "x"),
            ("hidden default without a lifetime, explicit after", "<expires after=\"1\">x</expires>", hidingOnly, ""),
            ("hidden default without a lifetime, bare tag is text", "<expires>x</expires>", hidingOnly, "<expires>x</expires>"),
            ("no default lifetime, bare tag is text", "<expires>x</expires>", on, "<expires>x</expires>"),
            ("bad after is text despite a default", "<expires after=\"soon\">x</expires>", hiding, "<expires after=\"soon\">x</expires>"),
            ("negative after is text despite a default", "<expires after=\"-1\">x</expires>", lifetime, "<expires after=\"-1\">x</expires>"),
            ("empty after is text despite a default", "<expires after=\"\">x</expires>", lifetime, "<expires after=\"\">x</expires>"),
            ("a negative default is no default", "<expires>x</expires>", PsmithInlineExpiringTag(defaultAfter: -1), "<expires>x</expires>"),
            ("bare tag in a fence is left alone", "```\n<expires>x</expires>\n```", hiding, "```\n<expires>x</expires>\n```"),
        ]
        for c in cases {
            let got = ExpiringBlocks.streamingDisplayText(c.in, tag: c.tag)
            #expect(got == c.want, "\(c.name): got \(String(reflecting: got))")
        }
    }

    @Test func noPrefixOfABareHiddenBlockLeaks() {
        let hiding = PsmithInlineExpiringTag(defaultAfter: 3, hiddenByDefault: true)
        let full = "Intro.\n\n<expires>\nSECRET plan\n</expires>\n\nThe door opens."
        var prefix = ""
        for ch in full {
            prefix.append(ch)
            let got = ExpiringBlocks.streamingDisplayText(prefix, tag: hiding)
            for leak in ["<", ">", "expires", "SECRET"] where got.contains(leak) {
                Issue.record("prefix \(String(reflecting: prefix)) shows \(leak): \(String(reflecting: got))")
                return
            }
        }
        #expect(ExpiringBlocks.streamingDisplayText(full, tag: hiding) == "Intro.\n\nThe door opens.")
    }

    @Test func conversationCarriesTheRuleFromTheProto() {
        var p = Psmith_V1_Conversation()
        p.id = "c1"
        #expect(PsmithConversation(from: p).inlineExpiringTag == nil)

        p.inlineExpiringTag = Psmith_V1_InlineExpiringTag()
        #expect(PsmithConversation(from: p).inlineExpiringTag == PsmithInlineExpiringTag(defaultAfter: nil, hiddenByDefault: false))

        p.inlineExpiringTag.hiddenByDefault = true
        #expect(PsmithConversation(from: p).inlineExpiringTag == PsmithInlineExpiringTag(defaultAfter: nil, hiddenByDefault: true))

        p.inlineExpiringTag.defaultAfter = 0
        #expect(PsmithConversation(from: p).inlineExpiringTag == PsmithInlineExpiringTag(defaultAfter: 0, hiddenByDefault: true))

        p.inlineExpiringTag.defaultAfter = 4
        p.inlineExpiringTag.hiddenByDefault = false
        #expect(PsmithConversation(from: p).inlineExpiringTag == PsmithInlineExpiringTag(defaultAfter: 4, hiddenByDefault: false))
    }

    @Test func textWithoutTheTagComesBackUntouched() {
        for s in ["", "plain", "a < b", "<b>bold</b> and <i>it", "```\n<div>\n```", "a <b", "</div"] {
            #expect(ExpiringBlocks.streamingDisplayText(s, tag: on) == s)
        }
    }
}
