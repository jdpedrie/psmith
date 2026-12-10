import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// A reply's row driven through its own controls: the choices a plugin
/// draws in it, the footer an older reply keeps, and its action row.
@MainActor
final class MessageRowFakeTests: FakeServerCase {
    private func choices(_ items: [(String, String)]) -> PsmithUIFragment {
        let json = try! JSONSerialization.data(withJSONObject: ["items": items.map { ["label": $0.0, "action": $0.1] }])
        return PsmithUIFragment(component: "choice_list", props: json, key: "choices")
    }

    private func rig(_ messages: [PsmithMessage]) -> (ConversationViewModel, ConversationUIState) {
        let vm = SnapshotStubs.makeConversationViewModel(conversation: PagesBoard.conversation, client: app.client,
                                                         messages: messages, contexts: PagesBoard.contexts,
                                                         availableModels: PagesBoard.models, providerLabels: PagesBoard.labels,
                                                         providerTypes: PagesBoard.types)
        return (vm, ConversationUIState())
    }

    private let clipboard = RecordingClipboard()

    private func show(_ message: PsmithMessage, _ vm: ConversationViewModel, _ ui: ConversationUIState,
                      previous: PsmithMessage? = nil, modelChanged: Bool = false) {
        mount(ScrollView {
            MessageRow(message: message, previousMessage: previous, model: vm, ui: ui, modelChanged: modelChanged)
                .padding(16)
        }.environment(\.clipboard, clipboard), app: app, convos: convos)
    }

    private func reply(_ id: String, parent: String?, _ text: String = "Pick one.", fragments: [PsmithUIFragment] = [],
                       finish: String? = nil, model: String = "claude-opus-4-7") -> PsmithMessage {
        PsmithMessage(id: id, contextID: "ctx-c-scroll", parentID: parent, role: .assistant, content: text,
                      providerID: PagesBoard.anthropic, modelID: model, finishReason: finish, uiFragments: fragments)
    }

    private func user(_ id: String, parent: String?, _ text: String = "Question") -> PsmithMessage {
        PsmithMessage(id: id, contextID: "ctx-c-scroll", parentID: parent, role: .user, content: text)
    }

    // MARK: Fragment choices

    func testAComposeChoiceGoesIntoTheDraftAndASecondOneOnItsOwnLine() async throws {
        let last = reply("m2", parent: "m1", fragments: [choices([("Summarise", "compose:Summarise that"), ("Expand", "compose:Say more")])])
        let (vm, ui) = rig([user("m1", parent: nil), last])
        show(last, vm, ui)
        await press("Summarise")
        XCTAssertEqual(vm.draft, "Summarise that")
        await press("Expand")
        XCTAssertEqual(vm.draft, "Summarise that\nSay more", "a second choice must not run into the first")
        XCTAssertNil(ui.pendingFork)
    }

    /// A choice on an earlier reply would send onto a branch the user has
    /// moved past, so it asks before forking there.
    func testASendChoiceOnAnEarlierReplyAsksBeforeForking() async throws {
        let early = reply("m2", parent: "m1", fragments: [choices([("Option B", "send:B")])])
        let (vm, ui) = rig([user("m1", parent: nil), early, user("m3", parent: "m2"), reply("m4", parent: "m3", "Latest.")])
        show(early, vm, ui)
        await press("Option B")
        XCTAssertEqual(ui.pendingFork?.messageID, "m2")
        XCTAssertEqual(ui.pendingFork?.text, "B")
        XCTAssertEqual(vm.draft, "", "the choice must not be sent or drafted before the confirm")
        await waitForLabel("Submit choice on an earlier message?")
        XCTAssertEqual(fake.count("ConversationsService/SendMessage"), 0)

        await press("Cancel")
        XCTAssertNil(ui.pendingFork)
        await waitFor("the fork card stayed") { !self.hasText("Submit choice on an earlier message?") }
    }

    // MARK: Footers and headers

    func testAnOlderReplyKeepsItsUnexpectedStop() async throws {
        let cut = reply("m2", parent: "m1", "It was cut", finish: "max_tokens")
        let (vm, ui) = rig([user("m1", parent: nil), cut, user("m3", parent: "m2"), reply("m4", parent: "m3", "Latest.")])
        show(cut, vm, ui)
        await waitForLabel("Stopped: max tokens")
    }

    func testAModelChangeIsNamedAboveTheReply() async throws {
        let changed = reply("m2", parent: "m1", "From the small model.", model: "claude-haiku-4-5")
        let (vm, ui) = rig([user("m1", parent: nil), changed])
        show(changed, vm, ui, modelChanged: true)
        await waitForLabel("Claude Haiku 4.5 from here")

        show(changed, vm, ui, modelChanged: false)
        await waitForLabel("From the small model.")
        XCTAssertFalse(hasText("from here"))
    }

    func testUnexpectedStopLabel() {
        func stop(_ reason: String?) -> String? { reply("m", parent: nil, finish: reason).unexpectedStopLabel }
        XCTAssertNil(stop(nil))
        XCTAssertNil(stop(""))
        XCTAssertNil(stop("  "))
        for clean in ["stop", "end_turn", "tool_use", "tool_calls", "STOP", " End_Turn "] {
            XCTAssertNil(stop(clean), "\(clean) is an ordinary finish")
        }
        XCTAssertEqual(stop("max_tokens"), "Stopped: max tokens")
        XCTAssertEqual(stop("CONTENT_FILTER"), "Stopped: content filter")
        XCTAssertEqual(stop("length"), "Stopped: length")
    }

    // MARK: Action row

    func testTheLatestReplysActionsCopyAndOpenUsage() async throws {
        let last = PsmithMessage(id: "m2", contextID: "ctx-c-scroll", parentID: "m1", role: .assistant,
                                 content: "The answer is 42.", providerID: PagesBoard.anthropic, modelID: "claude-opus-4-7",
                                 usage: PsmithMessageUsage(inputTokens: 100, outputTokens: 40, cacheReadTokens: 900))
        let (vm, ui) = rig([user("m1", parent: nil), last])
        show(last, vm, ui)
        await press("Copy")
        XCTAssertEqual(clipboard.written, ["The answer is 42."])

        await press("Usage and cost")
        XCTAssertTrue(ui.usageExpanded.contains(last.id))
        await waitForElement("Hide usage and cost")
        await press("Hide usage and cost")
        XCTAssertFalse(ui.usageExpanded.contains(last.id))
    }

    func testRegenerateIsHeldWhileAReplyStreams() async throws {
        let last = reply("m2", parent: "m1", "Done.")
        let vm = SnapshotStubs.makeConversationViewModel(conversation: PagesBoard.conversation, client: app.client,
                                                         messages: [user("m1", parent: nil), last],
                                                         contexts: PagesBoard.contexts, streamRunID: "run-1",
                                                         streamingText: "Still going")
        let ui = ConversationUIState()
        show(last, vm, ui)
        await waitForElement("Regenerate")
        let button = try XCTUnwrap(element("Regenerate"))
        XCTAssertTrue(button.accessibilityTraits.contains(.notEnabled), "regenerating mid-stream would race the reply in flight")
        XCTAssertTrue(try XCTUnwrap(element("Read aloud")).accessibilityTraits.contains(.notEnabled))
    }
}
