import Testing
import Foundation
@testable import PsmithUI
import PsmithKit

/// Tests for `parseStreamingSegments` — the streaming-display parser
/// that splits a partial assistant body into [text, fragment,
/// pendingBlock] segments using the resolved component-tag list. This
/// is the user-facing behavior the inline-render feature depends on.
struct StreamingSegmentTests {
    /// Single configured component; helper for terse setup.
    private let sceneHeader = PsmithStreamingComponentTag(
        tag: "scene_header", component: "key_value"
    )

    /// Verifies the empty-config short-circuit. With no components,
    /// the parser must NOT hide tag-looking content — it returns the
    /// whole text as one prose segment.
    @Test func emptyComponentsReturnsTextVerbatim() {
        let body = #"<scene_header>{"x":1}</scene_header> hello"#
        let out = parseStreamingSegments(body, components: [], inlineExpiringTag: nil)
        #expect(out.count == 1)
        if case .text(let s) = out[0] {
            #expect(s == body)
        } else {
            Issue.record("expected single .text segment, got \(out)")
        }
    }

    /// Closed `<scene_header>{json}</scene_header>` should become a
    /// .fragment segment carrying the body bytes for the configured
    /// component renderer.
    @Test func closedBlockBecomesFragment() {
        let body = #"<scene_header>{"Location":"X","Time":"Y"}</scene_header>"#
        let out = parseStreamingSegments(body, components: [sceneHeader], inlineExpiringTag: nil)
        #expect(out.count == 1)
        guard case .fragment(let frag) = out[0] else {
            Issue.record("expected .fragment, got \(out)")
            return
        }
        #expect(frag.component == "key_value")
        // Body bytes should round-trip to the same JSON object.
        let decoded = try? JSONSerialization.jsonObject(with: frag.props, options: [])
        let dict = decoded as? [String: Any]
        #expect(dict?["Location"] as? String == "X")
        #expect(dict?["Time"] as? String == "Y")
    }

    /// An OPEN tag without a matching close (still streaming) should
    /// collapse to a .pendingBlock placeholder and stop scanning —
    /// nothing past the open tag should leak into the displayed text.
    @Test func openWithoutCloseBecomesPendingBlock() {
        // No `</scene_header>` yet.
        let body = #"prose before <scene_header>{"Loca"#
        let out = parseStreamingSegments(body, components: [sceneHeader], inlineExpiringTag: nil)
        #expect(out.count == 2)
        if case .text(let s) = out[0] {
            #expect(s == "prose before ")
        } else {
            Issue.record("expected .text(\"prose before \"), got \(out)")
        }
        if case .pendingBlock = out[1] {
            // ok
        } else {
            Issue.record("expected .pendingBlock as second segment, got \(out)")
        }
    }

    /// Mid-tag stream (open `<sc...` without yet finishing the open
    /// tag) should also produce .pendingBlock — no partial `<` should
    /// leak into the rendered prose either.
    @Test func midOpenTagBecomesPendingBlock() {
        let body = #"prose <sc"#
        let out = parseStreamingSegments(body, components: [sceneHeader], inlineExpiringTag: nil)
        #expect(out.count == 2)
        if case .text(let s) = out[0] {
            #expect(s == "prose ")
        } else {
            Issue.record("expected .text(\"prose \"), got \(out)")
        }
        if case .pendingBlock = out[1] {} else {
            Issue.record("expected .pendingBlock, got \(out)")
        }
    }

    /// A closed block followed by trailing prose should produce
    /// [.fragment, .text(trailing)].
    @Test func closedBlockPlusTrailingProse() {
        let body = #"<scene_header>{"a":1}</scene_header> and then prose."#
        let out = parseStreamingSegments(body, components: [sceneHeader], inlineExpiringTag: nil)
        #expect(out.count == 2)
        if case .fragment = out[0] {} else {
            Issue.record("expected first segment .fragment, got \(out)")
        }
        if case .text(let s) = out[1] {
            #expect(s == " and then prose.")
        } else {
            Issue.record("expected trailing .text, got \(out)")
        }
    }

    /// An unknown tag (not in the component list) should render as
    /// literal markdown prose — the parser doesn't hide arbitrary
    /// angle-bracket-shaped content the user might have in their text.
    @Test func unknownTagRendersAsLiteralProse() {
        let body = "before <other>x</other> after"
        let out = parseStreamingSegments(body, components: [sceneHeader], inlineExpiringTag: nil)
        #expect(out.count == 1)
        if case .text(let s) = out[0] {
            #expect(s == "before <other>x</other> after")
        } else {
            Issue.record("expected single .text with literal tags, got \(out)")
        }
    }

    /// Invalid JSON inside a closed block should collapse to
    /// .pendingBlock — better to hide than render a broken fragment
    /// mid-stream. The settled MessageRow at terminal renders raw
    /// tags via the standard fallback.
    @Test func invalidJSONBodyBecomesPendingBlock() {
        let body = "<scene_header>not json</scene_header>"
        let out = parseStreamingSegments(body, components: [sceneHeader], inlineExpiringTag: nil)
        #expect(out.count == 1)
        if case .pendingBlock = out[0] {} else {
            Issue.record("expected .pendingBlock for invalid JSON, got \(out)")
        }
    }

    /// lettered_choices in text mode advertises `choices` as the
    /// built-in `text` component. A closed block must fold its body
    /// into the surrounding prose with the delimiters gone, matching
    /// what the settled row shows after the DisplayTransformer runs.
    @Test func textComponentFoldsBodyIntoProse() {
        let choices = PsmithStreamingComponentTag(tag: "choices", component: "text")
        let body = "Pick one.\n\n<choices>\nA. Attack\nB. Flee\n</choices>\nGo on."
        let out = parseStreamingSegments(body, components: [choices], inlineExpiringTag: nil)
        #expect(out.count == 1)
        if case .text(let s) = out[0] {
            #expect(s == "Pick one.\n\n\nA. Attack\nB. Flee\n\nGo on.")
            #expect(!s.contains("<choices>"))
        } else {
            Issue.record("expected a single prose segment, got \(out)")
        }
    }

    /// An open `text` block still hides until the close lands, so the
    /// tag never flashes on screen while the model is typing it.
    @Test func textComponentOpenBlockHides() {
        let choices = PsmithStreamingComponentTag(tag: "choices", component: "text")
        let body = "Pick one.\n\n<choices>\nA. Att"
        let out = parseStreamingSegments(body, components: [choices], inlineExpiringTag: nil)
        #expect(out.count == 2)
        if case .text(let s) = out[0] {
            #expect(s == "Pick one.\n\n")
        } else {
            Issue.record("expected leading prose, got \(out)")
        }
        if case .pendingBlock = out[1] {} else {
            Issue.record("expected .pendingBlock for the open block, got \(out)")
        }
    }

    /// Realistic snapshot of a mid-stream tick: the user's reported
    /// scene_header body is JSON-valid, multi-line, includes em-dash
    /// + colons inside string values. Must produce one .fragment.
    @Test func realisticSceneHeaderBlockProducesFragment() {
        let body = """
        <scene_header>
        {
          "Location": "Langley, Virginia — CIA Headquarters, Room 6B-14",
          "Interaction Level": "/4",
          "Time": "Tuesday, October 12, 2024 — 14:00"
        }
        </scene_header>

        The HVAC vent above the table produces a steady, tuneless hum.
        """
        let out = parseStreamingSegments(body, components: [sceneHeader], inlineExpiringTag: nil)
        // Expect [.fragment(scene_header_body), .text(trailing prose)]
        #expect(out.count == 2)
        if case .fragment(let frag) = out[0] {
            #expect(frag.component == "key_value")
            let decoded = try? JSONSerialization.jsonObject(with: frag.props, options: [])
            let dict = decoded as? [String: Any]
            #expect(dict?["Location"] as? String == "Langley, Virginia — CIA Headquarters, Room 6B-14")
        } else {
            Issue.record("expected first segment .fragment, got \(out)")
        }
        if case .text(let s) = out[1] {
            #expect(s.contains("HVAC vent above"))
        } else {
            Issue.record("expected trailing prose .text, got \(out)")
        }
    }

    /// The Mac streaming row draws exactly these segments, so a tag or a
    /// hidden word in any of them is one on screen.
    @Test func expiringBlocksNeverReachASegment() {
        let full = "Intro.\n\n<expires after=\"2\">\nStatus: day 3.\n</expires>\n\n<expires after=\"1\" hidden>\nSECRET plan\n</expires>\n\nThe door opens."
        for components in [[], [sceneHeader]] {
            var prefix = ""
            for ch in full {
                prefix.append(ch)
                for segment in parseStreamingSegments(prefix, components: components, inlineExpiringTag: PsmithInlineExpiringTag()) {
                    guard case .text(let s) = segment else {
                        Issue.record("\(String(reflecting: prefix)) gave \(segment)")
                        return
                    }
                    for leak in ["<", ">", "expires", "SECRET"] where s.contains(leak) {
                        Issue.record("\(String(reflecting: prefix)) shows \(leak): \(String(reflecting: s))")
                        return
                    }
                }
            }
            let out = parseStreamingSegments(full, components: components, inlineExpiringTag: PsmithInlineExpiringTag())
            #expect(out.count == 1)
            if case .text(let s) = out.first {
                #expect(s == "Intro.\n\nStatus: day 3.\n\nThe door opens.")
            } else {
                Issue.record("expected one .text segment, got \(out)")
            }
        }
    }

    /// A component block inside a shown expiring block still renders live.
    @Test func componentInsideAShownExpiringBlockStillRenders() {
        let body = "<expires after=\"1\"><scene_header>{\"x\":1}</scene_header></expires> after"
        let out = parseStreamingSegments(body, components: [sceneHeader], inlineExpiringTag: PsmithInlineExpiringTag())
        #expect(out.count == 2)
        if case .fragment(let f) = out.first { #expect(f.component == "key_value") } else { Issue.record("got \(out)") }
    }

    /// In a conversation without the rule the tag is the user's text:
    /// nothing is unwrapped, hidden, or held back.
    @Test func expiringTagIsPlainTextWithoutTheRule() {
        let full = "Intro.\n\n<expires after=\"1\" hidden>\nSECRET plan\n</expires>\n\nThe door opens."
        var prefix = ""
        for ch in full {
            prefix.append(ch)
            let out = parseStreamingSegments(prefix, components: [], inlineExpiringTag: nil)
            guard out.count == 1, case .text(let s) = out[0], s == prefix else {
                Issue.record("\(String(reflecting: prefix)) gave \(out)")
                return
            }
        }
        // The component walk still runs on the untouched text.
        let body = "<expires after=\"1\"><scene_header>{\"x\":1}</scene_header></expires>"
        let out = parseStreamingSegments(body, components: [sceneHeader], inlineExpiringTag: nil)
        #expect(out.count == 3)
        if case .text(let s) = out.first { #expect(s == "<expires after=\"1\">") } else { Issue.record("got \(out)") }
        if case .text(let s) = out.last { #expect(s == "</expires>") } else { Issue.record("got \(out)") }
    }

    /// The conversation's defaults reach the parser: a bare tag is a
    /// block, hidden unless it says otherwise.
    @Test func expiringTagDefaultsApply() {
        let hiding = PsmithInlineExpiringTag(defaultAfter: 2, hiddenByDefault: true)
        let cases = [
            ("A\n\n<expires>\nsecret so f", "A"),
            ("A <expires hidden=\"false\">shown</expires>", "A shown"),
        ]
        for (body, want) in cases {
            let out = parseStreamingSegments(body, components: [], inlineExpiringTag: hiding)
            if out.count == 1, case .text(let s) = out[0] { #expect(s == want) } else { Issue.record("got \(out)") }
        }
    }
}
