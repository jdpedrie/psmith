import XCTest
@testable import PsmithiOS
import PsmithKit

/// Platform helpers that need no screen: the on-device titler's clean-up
/// of what the model wrote, and which home-screen icon a theme gets.
final class PlatformPureTests: XCTestCase {
    /// The transcript's rows read this from the environment; it has to
    /// compare equal from one body run of the screen to the next.
    @MainActor
    func testTheOpenPageActionIsTheSameActionForTheSameOwner() {
        let a = ConversationUIState(), b = ConversationUIState()
        var opened: [ConversationPage] = []
        let first = OpenConversationPage(for: a) { opened.append($0) }
        XCTAssertEqual(first, OpenConversationPage(for: a) { _ in })
        XCTAssertNotEqual(first, OpenConversationPage(for: b) { _ in })
        let loose = OpenConversationPage { _ in }
        XCTAssertNotEqual(loose, loose, "an action with no owner can't be told apart from a new one, so it never matches")
        first(.info)
        XCTAssertEqual(opened.count, 1)
    }

    func testATitleIsTrimmedUnquotedAndCollapsed() {
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize("  Scroll architecture review \n"), "Scroll architecture review")
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize("\"Scroll review\""), "Scroll review")
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize("'Scroll review'"), "Scroll review")
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize("\" padded \""), "padded")
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize("Scroll\n\n  review\ttoday"), "Scroll review today")
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize("\"Unbalanced"), "\"Unbalanced", "a lone quote is part of the title")
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize("\""), "\"")
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize("   "), "")
    }

    /// Over 80 characters the title is cut at the last whole word, unless
    /// that would throw away more than half of it.
    func testALongTitleIsCutAtAWordBoundary() {
        let words = Array(repeating: "architecture", count: 10).joined(separator: " ")
        let cut = PsmithiOS.AppleFoundationTitler.sanitize(words)
        XCTAssertLessThanOrEqual(cut.count, 80)
        XCTAssertTrue(cut.hasSuffix("architecture"), "cut mid-word: \(cut)")
        XCTAssertEqual(cut, Array(repeating: "architecture", count: 6).joined(separator: " "))

        let unbroken = String(repeating: "a", count: 120)
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize(unbroken), String(repeating: "a", count: 80))

        let earlySpace = "ab " + String(repeating: "c", count: 120)
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.sanitize(earlySpace).count, 80,
                       "a space near the start isn't a boundary worth cutting back to")
    }

    func testTitlerErrorsSayWhy() {
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.LocalTitlerError.unavailable(reason: "model not ready").description,
                       "Apple Foundation Models unavailable: model not ready")
        XCTAssertEqual(PsmithiOS.AppleFoundationTitler.LocalTitlerError.emptyResult.description,
                       "Apple Foundation Models returned no usable text")
    }

    /// Where the on-device model isn't available, asking for a title
    /// fails with the reason instead of hanging or returning nothing.
    func testWithoutTheOnDeviceModelATitleRequestFailsWithTheReason() async throws {
        let titler = PsmithiOS.AppleFoundationTitler()
        XCTAssertEqual(titler.isAvailable, AppleFoundation.isAvailable)
        try XCTSkipIf(titler.isAvailable, "this simulator has the on-device model; the failure path can't be reached")
        do {
            _ = try await titler.generateTitle(transcript: "user: hi\nassistant: hello", guide: "short")
            XCTFail("a title came back with no model to write it")
        } catch let error as PsmithiOS.AppleFoundationTitler.LocalTitlerError {
            guard case .unavailable(let reason) = error else { return XCTFail("\(error)") }
            XCTAssertFalse(reason.isEmpty)
        }
    }

    func testEachThemeButSystemHasItsOwnIcon() {
        XCTAssertEqual(AppIconSync.iconName(forThemeID: "sage"), "AppIcon-Sage")
        XCTAssertEqual(AppIconSync.iconName(forThemeID: "clay"), "AppIcon-Clay")
        XCTAssertEqual(AppIconSync.iconName(forThemeID: "slate"), "AppIcon-Slate")
        XCTAssertEqual(AppIconSync.iconName(forThemeID: "aubergine"), "AppIcon-Aubergine")
        XCTAssertEqual(AppIconSync.iconName(forThemeID: "nordic"), "AppIcon-Nordic")
        XCTAssertNil(AppIconSync.iconName(forThemeID: "system"))
        XCTAssertNil(AppIconSync.iconName(forThemeID: "unknown"))
    }
}
