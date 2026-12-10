import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// What a row sends when it's pressed: forking from an earlier reply's
/// choice, branch switching, regenerate and retry, the delete card, the
/// system strip, and the edit card's save paths. Each test reads back the
/// request the fake psmithd received.
@MainActor
final class MessageRowActionsFakeTests: FakeServerCase {
    private func rig(_ messages: [PsmithMessage]) -> (ConversationViewModel, ConversationUIState) {
        let vm = SnapshotStubs.makeConversationViewModel(conversation: PagesBoard.conversation, client: app.client,
                                                         messages: messages, contexts: PagesBoard.contexts,
                                                         availableModels: PagesBoard.models, providerLabels: PagesBoard.labels,
                                                         providerTypes: PagesBoard.types)
        return (vm, ConversationUIState())
    }

    private func show(_ message: PsmithMessage, _ vm: ConversationViewModel, _ ui: ConversationUIState) {
        mount(ScrollView { MessageRow(message: message, model: vm, ui: ui).padding(16) }, app: app, convos: convos)
    }

    private func user(_ id: String, parent: String?, _ text: String = "Question") -> PsmithMessage {
        PsmithMessage(id: id, contextID: "ctx-c-scroll", parentID: parent, role: .user, content: text)
    }

    private func reply(_ id: String, parent: String?, _ text: String = "Answer.", error: String? = nil,
                       fragments: [PsmithUIFragment] = []) -> PsmithMessage {
        PsmithMessage(id: id, contextID: "ctx-c-scroll", parentID: parent, role: .assistant, content: text,
                      providerID: PagesBoard.anthropic, modelID: "claude-opus-4-7", errorText: error, uiFragments: fragments)
    }

    private func choices(_ items: [(String, String)]) -> PsmithUIFragment {
        let json = try! JSONSerialization.data(withJSONObject: ["items": items.map { ["label": $0.0, "action": $0.1] }])
        return PsmithUIFragment(component: "choice_list", props: json, key: "choices")
    }

    private func sends() -> [Psmith_V1_SendMessageRequest] {
        fake.calls("ConversationsService/SendMessage").compactMap { try? Psmith_V1_SendMessageRequest(serializedBytes: $0) }
    }

    private func edits() -> [Psmith_V1_EditMessageRequest] {
        fake.calls("ConversationsService/EditMessage").compactMap { try? Psmith_V1_EditMessageRequest(serializedBytes: $0) }
    }

    // MARK: Choices

    func testConfirmingAForkSendsTheChoiceFromThatReply() async throws {
        let early = reply("m2", parent: "m1", fragments: [choices([("Option B", "send:B")])])
        let (vm, ui) = rig([user("m1", parent: nil), early, user("m3", parent: "m2"), reply("m4", parent: "m3")])
        show(early, vm, ui)
        await press("Option B")
        await press("Fork and Send")
        XCTAssertNil(ui.pendingFork)
        await waitForCall("ConversationsService/SendMessage")
        let req = try XCTUnwrap(sends().last)
        XCTAssertEqual(req.content, "B")
        XCTAssertEqual(req.parentMessageID, "m2")
    }

    func testASendChoiceOnTheLatestReplySendsAtOnce() async throws {
        let last = reply("m2", parent: "m1", fragments: [choices([("Go on", "send:Go on")])])
        let (vm, ui) = rig([user("m1", parent: nil), last])
        show(last, vm, ui)
        await press("Go on")
        XCTAssertNil(ui.pendingFork, "the latest reply sends without asking")
        await waitForCall("ConversationsService/SendMessage")
        XCTAssertEqual(sends().last?.content, "Go on")
    }

    // MARK: Branches

    func testTheBranchPillSwitchesToTheOtherBranchAndWraps() async throws {
        let first = reply("m2", parent: "m1", "First take.")
        let second = reply("m2b", parent: "m1", "Second take.")
        let tree = [user("m1", parent: nil), first, second, user("m5", parent: "m2b"), reply("m6", parent: "m5")]
        let (vm, ui) = rig([user("m1", parent: nil), first])
        vm.treeMessages = tree
        show(first, vm, ui)
        await waitForLabel("1 of 2")
        await press("Next branch")
        await waitForCall("ConversationsService/SetCurrentLeaf")
        var req: Psmith_V1_SetCurrentLeafRequest = try XCTUnwrap(fake.last("ConversationsService/SetCurrentLeaf"))
        XCTAssertEqual(req.messageID, "m6", "switching lands on the deepest reply of the other branch")

        // The switch reloads from the fake, which has no tree; put it back
        // and stand on the second branch.
        vm.treeMessages = tree
        show(second, vm, ui)
        await waitForLabel("2 of 2")
        await press("Next branch")
        await waitForCall("ConversationsService/SetCurrentLeaf", count: 2)
        req = try XCTUnwrap(fake.last("ConversationsService/SetCurrentLeaf"))
        XCTAssertEqual(req.messageID, "m2", "next from the last branch wraps round to the first")

        vm.treeMessages = tree
        show(second, vm, ui)
        await press("Previous branch")
        await waitForCall("ConversationsService/SetCurrentLeaf", count: 3)
        req = try XCTUnwrap(fake.last("ConversationsService/SetCurrentLeaf"))
        XCTAssertEqual(req.messageID, "m2")
    }

    // MARK: Regenerate and retry

    func testRegenerateAsksAgainFromTheMessageBefore() async throws {
        let last = reply("m2", parent: "m1")
        let (vm, ui) = rig([user("m1", parent: nil), last])
        show(last, vm, ui)
        await press("Regenerate")
        await waitForCall("ConversationsService/SendMessage")
        let req = try XCTUnwrap(sends().last)
        XCTAssertTrue(req.regenerate)
        XCTAssertEqual(req.parentMessageID, "m1")
    }

    func testAFailedReplyShowsItsErrorAndPartialOutputAndRetries() async throws {
        let failed = reply("m2", parent: "m1", "Half an ans", error: "upstream returned 529")
        let (vm, ui) = rig([user("m1", parent: nil), failed])
        show(failed, vm, ui)
        await waitForLabel("upstream returned 529")
        XCTAssertFalse(hasText("Half an ans"), "the partial output starts folded")
        await press(containing: "Partial output before the failure")
        await waitForLabel("Half an ans")

        await press("Retry")
        await waitForCall("ConversationsService/SendMessage")
        let req = try XCTUnwrap(sends().last)
        XCTAssertTrue(req.regenerate)
        XCTAssertEqual(req.parentMessageID, "m1")
    }

    // MARK: Delete

    func testDeleteFromHereCountsTheRepliesThatGoWithIt() async throws {
        let q = user("m1", parent: nil)
        let (vm, ui) = rig([q, reply("m2", parent: "m1")])
        vm.treeMessages = [q, reply("m2", parent: "m1"), reply("m2b", parent: "m1")]
        ui.requestDelete(q, cascade: true)
        show(q, vm, ui)
        await waitForLabel("Delete from here?")
        await waitForLabel("This message and the 2 replies under it go.")

        vm.treeMessages = [q, reply("m2", parent: "m1")]
        show(q, vm, ui)
        await waitForLabel("This message and the 1 reply under it go.")

        await press("Delete")
        await waitForCall("ConversationsService/DeleteMessage")
        XCTAssertNil(ui.confirmingDelete)
    }

    // MARK: System strip

    /// The strip opens on a tap, which VoiceOver delivers as a touch at
    /// the element; there's no way to send one here, so both states are
    /// set and read.
    func testASystemMessageFoldsToItsFirstLineAndShowsInFullWhenOpen() async throws {
        let sys = PsmithMessage(id: "s1", contextID: "ctx-c-scroll", role: .system,
                                content: "## Be brief\nAnswer in two sentences.")
        let ctx = PsmithMessage(id: "c1", contextID: "ctx-c-scroll", role: .context, content: "\n")
        let (vm, ui) = rig([sys, ctx])
        show(sys, vm, ui)
        await waitForElement("Show the system message, Be brief")
        XCTAssertFalse(hasText("Answer in two sentences."))

        show(ctx, vm, ui)
        await waitForElement("Show the context message, (empty)")

        vm.expandedHeaderMessageIDs.insert("s1")
        show(sys, vm, ui)
        await waitForLabel("Answer in two sentences.")
        await waitForElement("Fold the system message")
    }

    // MARK: Edit

    private func editor(_ message: PsmithMessage, _ vm: ConversationViewModel) async {
        vm.editingMessage = message
        mount(MessageEditCard(message: message, model: vm).frame(height: 400).padding(16), app: app, convos: convos)
        await waitFor("the editor never showed") { !self.textViews().isEmpty }
    }

    func testSaveAndResendOnAReplySavesItThenRegeneratesFromIt() async throws {
        let answer = reply("m2", parent: "m1", "Old answer.")
        let (vm, _) = rig([user("m1", parent: nil), answer])
        await editor(answer, vm)
        let view = try XCTUnwrap(textViews().first)
        await typeText("  New answer.  ", into: view)
        await waitForLabel("15 characters")
        await press("Save and Resend")
        XCTAssertNil(vm.editingMessage)
        await waitForCall("ConversationsService/SendMessage")
        let edit = try XCTUnwrap(edits().last)
        XCTAssertEqual(edit.id, "m2")
        XCTAssertEqual(edit.content, "New answer.")
        XCTAssertFalse(edit.hasRole)
        let send = try XCTUnwrap(sends().last)
        XCTAssertTrue(send.regenerate)
        XCTAssertEqual(send.parentMessageID, "m2")
    }

    func testSaveAndResendOnYourMessageForksBesideIt() async throws {
        let q = user("m3", parent: "m2", "Old question")
        let (vm, _) = rig([user("m1", parent: nil), reply("m2", parent: "m1"), q])
        await editor(q, vm)
        await typeText("Better question", into: try XCTUnwrap(textViews().first))
        await press("Save and Resend")
        await waitForCall("ConversationsService/SendMessage")
        let send = try XCTUnwrap(sends().last)
        XCTAssertEqual(send.content, "Better question")
        XCTAssertEqual(send.parentMessageID, "m2")
        XCTAssertEqual(fake.count("ConversationsService/EditMessage"), 0, "a resend leaves the original as it was")
    }

    func testAnEmptyEditCannotBeSavedAndCancelLeavesIt() async throws {
        let q = user("m1", parent: nil, "Question")
        let (vm, _) = rig([q])
        await editor(q, vm)
        await typeText("   ", into: try XCTUnwrap(textViews().first))
        XCTAssertEqual(element("Save")?.accessibilityTraits.contains(.notEnabled), true)
        XCTAssertEqual(element("Save and Resend")?.accessibilityTraits.contains(.notEnabled), true)
        await press("Cancel")
        XCTAssertNil(vm.editingMessage)
        XCTAssertEqual(fake.count("ConversationsService/EditMessage"), 0)
    }
}
