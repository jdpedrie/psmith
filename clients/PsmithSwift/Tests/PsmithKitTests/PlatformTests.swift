import Foundation
import SwiftUI
import Testing
@testable import PsmithKit

/// The platform seams: the clipboard and notifier environment values,
/// the on-device titler's prompt and clean-up, and the availability
/// wording.
@Suite("Platform")
struct PlatformTests {

    final class RecordingClipboard: Clipboard, @unchecked Sendable {
        var text: String?
        func write(_ text: String) { self.text = text }
        func read() -> String? { text }
    }

    final class RecordingNotifier: Notifier, @unchecked Sendable {
        var calls: [(String, String?, String, String)] = []
        @MainActor
        func generationCompleted(conversationID: String, conversationTitle: String?, messageID: String, preview: String) {
            calls.append((conversationID, conversationTitle, messageID, preview))
        }
    }

    @Test("the clipboard environment value defaults to one that stores nothing and takes a replacement")
    func clipboardEnvironment() {
        var env = EnvironmentValues()
        #expect(env.clipboard is NoopClipboard)
        env.clipboard.write("dropped")
        #expect(env.clipboard.read() == nil)

        let mine = RecordingClipboard()
        env.clipboard = mine
        env.clipboard.write("kept")
        #expect(env.clipboard.read() == "kept")
        #expect(mine.text == "kept")
    }

    @Test("the notifier environment value defaults to a silent one and takes a replacement")
    @MainActor
    func notifierEnvironment() {
        var env = EnvironmentValues()
        #expect(env.notifier is NoopNotifier)
        env.notifier.generationCompleted(conversationID: "c", conversationTitle: nil, messageID: "m", preview: "p")

        let mine = RecordingNotifier()
        env.notifier = mine
        env.notifier.generationCompleted(conversationID: "c", conversationTitle: "T", messageID: "m", preview: "p")
        #expect(mine.calls.count == 1)
        #expect(mine.calls.first?.0 == "c")
        #expect(mine.calls.first?.1 == "T")
        #expect(mine.calls.first?.3 == "p")
    }

    @Test("availability wording", arguments: [
        (AppleFoundation.Availability.available, nil as String?),
        (.notSupported, "Not available on this device"),
        (.unavailable(reason: "modelNotReady"), "Not available — modelNotReady"),
    ])
    func unavailabilityMessage(availability: AppleFoundation.Availability, expected: String?) {
        #expect(AppleFoundation.unavailabilityMessage(for: availability) == expected)
    }

    @Test("the live availability, its flag, its message and the titler agree with each other")
    func availabilityConsistency() {
        let availability = AppleFoundation.availability
        #expect(AppleFoundation.isAvailable == (availability == .available))
        #expect((AppleFoundation.unavailabilityMessage == nil) == AppleFoundation.isAvailable)
        #expect(AppleFoundation.unavailabilityMessage == AppleFoundation.unavailabilityMessage(for: availability))
        #expect(AppleFoundationTitler().isAvailable == AppleFoundation.isAvailable)
    }

    @Test("titler instructions carry the profile's guide only when there is one")
    func titlerInstructions() {
        let base = "You write very short titles for chat conversations. "
            + "Reply with only the title — 2 to 5 words, no quotes, no punctuation, no preamble."
        #expect(AppleFoundationTitler.buildInstructions(guide: nil) == base)
        #expect(AppleFoundationTitler.buildInstructions(guide: "") == base)
        #expect(AppleFoundationTitler.buildInstructions(guide: "Use British spelling")
            == base + " Additional guidance from the user: Use British spelling")
        #expect(AppleFoundationTitler.buildPrompt(transcript: "[user]: hi")
            == "Write a 2–5 word title for the following exchange:\n\n[user]: hi")
    }

    @Test("sanitize: trims, strips one layer of matching quotes, collapses whitespace", arguments: [
        ("  Plain title \n", "Plain title"),
        ("\"Quoted title\"", "Quoted title"),
        ("'Single quoted'", "Single quoted"),
        ("\" spaced inside \"", "spaced inside"),
        ("\"\"Double wrapped\"\"", "\"Double wrapped\""),
        ("\"Mismatched'", "\"Mismatched'"),
        ("Tabs\tand\n\nnewlines   here", "Tabs and newlines here"),
        ("\"", "\""),
        ("", ""),
        ("   ", ""),
    ])
    func sanitize(raw: String, expected: String) {
        #expect(AppleFoundationTitler.sanitize(raw) == expected)
    }

    @Test("sanitize: over 80 characters cuts back to a word boundary past the halfway mark")
    func sanitizeLength() {
        let words = Array(repeating: "seven77", count: 20).joined(separator: " ")
        let cut = AppleFoundationTitler.sanitize(words)
        // Ten 7-letter words and nine spaces are 79 characters; the 80th is a space.
        #expect(cut == Array(repeating: "seven77", count: 10).joined(separator: " "))

        let unbroken = String(repeating: "x", count: 120)
        #expect(AppleFoundationTitler.sanitize(unbroken) == String(repeating: "x", count: 80))

        // A lone early space is before the halfway mark: keep the hard cut.
        let earlySpace = "ab " + String(repeating: "y", count: 120)
        #expect(AppleFoundationTitler.sanitize(earlySpace) == "ab " + String(repeating: "y", count: 77))

        #expect(AppleFoundationTitler.sanitize(String(repeating: "z", count: 80)).count == 80)
    }

    @Test("titler errors describe themselves")
    func titlerErrors() {
        #expect(String(describing: AppleFoundationTitler.LocalTitlerError.unavailable(reason: "OS < 26"))
            == "Apple Foundation Models unavailable: OS < 26")
        #expect(String(describing: AppleFoundationTitler.LocalTitlerError.emptyResult)
            == "Apple Foundation Models returned no usable text")
    }

    @Test("a build with no stamped commit reports dev")
    func buildInfo() {
        // The test host's bundle carries no PsmithBuildCommit key.
        #expect(Bundle.main.object(forInfoDictionaryKey: "PsmithBuildCommit") == nil)
        #expect(BuildInfo.commit == "dev")
    }
}
