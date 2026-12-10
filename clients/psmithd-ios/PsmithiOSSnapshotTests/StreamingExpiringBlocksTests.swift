import XCTest
@testable import PsmithiOS
import PsmithKit
import PsmithUI

/// `StreamingText` draws exactly the segments `StreamingSegments.parse`
/// returns, so a tag or a hidden word in any of them is one on screen.
final class StreamingExpiringBlocksTests: XCTestCase {
    private let full = "Intro.\n\n<expires after=\"2\">\nStatus: day 3.\n</expires>\n\n<expires after=\"1\" hidden>\nSECRET plan\n</expires>\n\nThe door opens."
    private let sceneHeader = PsmithStreamingComponentTag(tag: "scene_header", component: "key_value")
    private let on = PsmithInlineExpiringTag()

    func testNoPrefixOfAStreamingReplyShowsATagOrAHiddenWord() {
        for components in [[], [sceneHeader]] {
            var prefix = ""
            for ch in full {
                prefix.append(ch)
                for segment in StreamingSegments.parse(prefix, components: components, inlineExpiringTag: on) {
                    guard case .text(let s) = segment else {
                        return XCTFail("\(String(reflecting: prefix)) gave \(segment)")
                    }
                    for leak in ["<", ">", "expires", "SECRET"] where s.contains(leak) {
                        return XCTFail("\(String(reflecting: prefix)) shows \(leak): \(String(reflecting: s))")
                    }
                }
            }
        }
    }

    func testASettledLookingReplyShowsTheShownBodyAndDropsTheHiddenOne() {
        for components in [[], [sceneHeader]] {
            let out = StreamingSegments.parse(full, components: components, inlineExpiringTag: on)
            guard out.count == 1, case .text(let s) = out[0] else { return XCTFail("got \(out)") }
            XCTAssertEqual(s, "Intro.\n\nStatus: day 3.\n\nThe door opens.")
        }
    }

    func testAComponentInsideAShownBlockStillRenders() {
        let out = StreamingSegments.parse("<expires after=\"1\"><scene_header>{\"x\":1}</scene_header></expires> after",
                                          components: [sceneHeader], inlineExpiringTag: on)
        guard out.count == 2, case .fragment(let f) = out[0] else { return XCTFail("got \(out)") }
        XCTAssertEqual(f.component, "key_value")
    }

    func testWithoutTheRuleTheTagIsShownAsTyped() {
        for components in [[], [sceneHeader]] {
            var prefix = ""
            for ch in full {
                prefix.append(ch)
                let out = StreamingSegments.parse(prefix, components: components, inlineExpiringTag: nil)
                // With components on, a `<` with no `>` yet waits as a
                // pending segment; the prose before it is still exact.
                let shown = out.compactMap { seg -> String? in if case .text(let s) = seg { s } else { nil } }.joined()
                XCTAssertTrue(prefix.hasPrefix(shown), "\(String(reflecting: prefix)) gave \(String(reflecting: shown))")
                if components.isEmpty { XCTAssertEqual(shown, prefix) }
            }
            let out = StreamingSegments.parse(full, components: components, inlineExpiringTag: nil)
            guard out.count == 1, case .text(let s) = out[0] else { return XCTFail("got \(out)") }
            XCTAssertEqual(s, full)
        }
    }

    func testTheConversationDefaultsApply() {
        let hiding = PsmithInlineExpiringTag(defaultAfter: 2, hiddenByDefault: true)
        for (body, want) in [("A\n\n<expires>\nsecret so f", "A"), ("A <expires hidden=\"false\">shown</expires>", "A shown")] {
            let out = StreamingSegments.parse(body, components: [], inlineExpiringTag: hiding)
            guard out.count == 1, case .text(let s) = out[0] else { return XCTFail("got \(out)") }
            XCTAssertEqual(s, want)
        }
    }
}
