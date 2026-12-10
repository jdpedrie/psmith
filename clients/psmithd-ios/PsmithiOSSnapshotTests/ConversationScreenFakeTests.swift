import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// What the conversation screen wires up around its transcript: renaming
/// from the title, the pages it pushes, the app coming back to the
/// foreground, a changed cost threshold, and the notifier it hands its
/// view model. Mounted over a fake psmithd.
@MainActor
final class ConversationScreenFakeTests: FakeServerCase {
    private func conversation() -> Psmith_V1_Conversation {
        .with { $0.id = "c-1"; $0.profileID = "p-1"; $0.title = "Scroll review"; $0.activeContextID = "ctx-1" }
    }

    private func serveConversation() {
        let conv = conversation()
        fake.on("ConversationsService/GetConversation", .message(Psmith_V1_GetConversationResponse.with {
            $0.conversation = conv
            $0.activeContext = .with { $0.id = "ctx-1"; $0.conversationID = "c-1"; $0.messageCount = 2 }
        }))
        fake.on("ConversationsService/ListMessages", .message(Psmith_V1_ListMessagesResponse.with {
            $0.messages = [
                .with { $0.id = "m1"; $0.contextID = "ctx-1"; $0.role = .user; $0.content = "Why does it jump?" },
                .with { $0.id = "m2"; $0.contextID = "ctx-1"; $0.role = .assistant; $0.parentID = "m1"
                    $0.content = "A row changed height." },
            ]
        }))
        fake.on("ConversationsService/UpdateConversation") { body in
            let req = (try? Psmith_V1_UpdateConversationRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_UpdateConversationResponse.with {
                $0.conversation = conv
                $0.conversation.title = req.title
            })
        }
    }

    /// Mounts the conversation as ChatsRoot pushes it, with what the test
    /// wants in the environment, and waits for its first load.
    @discardableResult
    private func open<V: View>(_ wrap: (E2EChatsStack) -> V) async -> (ConversationViewModel, ConversationUIState) {
        serveConversation()
        let stack = E2EChatsStack(start: .conversation(PsmithConversation(from: conversation()))) { [weak self] m, ui in
            self?.built.append((m, ui))
        }
        mount(wrap(stack), app: app, convos: convos)
        await waitFor("the screen never built its model") { !self.built.isEmpty }
        let (vm, ui) = built[0]
        await waitFor("the messages never loaded") { vm.messages.count == 2 }
        return (vm, ui)
    }

    // MARK: Rename

    func testTheTitleRenamesTheConversationAndAnUnchangedTitleSendsNothing() async throws {
        let (_, ui) = await open { $0 }
        await press("Scroll review, rename conversation")
        XCTAssertTrue(ui.renaming)
        await waitFor("the title field never showed") { self.textFields().contains { $0.text == "Scroll review" } }

        // Done with the title as it was: nothing to send.
        await press("Done")
        XCTAssertFalse(ui.renaming)
        XCTAssertEqual(fake.count("ConversationsService/UpdateConversation"), 0)

        await press("Scroll review, rename conversation")
        await press("Clear title")
        XCTAssertEqual(ui.renameDraft, "")
        await press("Done")
        XCTAssertEqual(fake.count("ConversationsService/UpdateConversation"), 0, "an empty title isn't saved")

        await press("Scroll review, rename conversation")
        let field = try XCTUnwrap(textFields().first { $0.text == "Scroll review" })
        await type("  Why the transcript jumps  ", into: field)
        await press("Done")
        await waitForCall("ConversationsService/UpdateConversation")
        let req: Psmith_V1_UpdateConversationRequest = try XCTUnwrap(fake.last("ConversationsService/UpdateConversation"))
        XCTAssertEqual(req.id, "c-1")
        XCTAssertEqual(req.title, "Why the transcript jumps", "the saved title is trimmed")
    }

    // MARK: Pages

    func testEachPageTheScreenIsAskedForIsPushed() async throws {
        let (vm, ui) = await open { $0 }
        ui.page = .fullText(title: "Message text", markdown: "The whole reply, selectable.")
        await waitForLabel("The whole reply, selectable.")
        await waitForLabel("Message text")

        ui.page = nil
        await waitFor("the page never popped") { !self.hasText("The whole reply, selectable.") }
        ui.page = .callSettings
        await waitForLabel("Call settings")
        XCTAssertNotNil(vm.conversation.id)
    }

    // MARK: Foreground and settings changes

    func testReturningToTheForegroundRechecksTheConversation() async throws {
        let phase = Phase()
        await open { stack in PhaseHost(phase: phase) { stack } }
        let before = fake.count("ConversationsService/GetConversation")
        phase.value = .background
        await spin(0.3)
        XCTAssertEqual(fake.count("ConversationsService/GetConversation"), before, "going away doesn't reload")
        phase.value = .active
        await waitForCall("ConversationsService/GetConversation", count: before + 1)
    }

    func testAChangedCostThresholdRefreshesTheForecast() async throws {
        await open { $0 }
        let before = fake.count("ConversationsService/GetCostForecast")
        NotificationCenter.default.post(name: .psmithCostThresholdChanged, object: nil)
        await waitForCall("ConversationsService/GetCostForecast", count: before + 1)
        let req: Psmith_V1_GetCostForecastRequest = try XCTUnwrap(fake.last("ConversationsService/GetCostForecast"))
        XCTAssertEqual(req.conversationID, "c-1")
    }

    // MARK: Notifier

    /// A reply that finishes while the screen is up reaches the notifier
    /// the shell put in the environment, which decides whether to post.
    func testAFinishedReplyReachesTheNotifierInTheEnvironment() async throws {
        let notifier = RecordingNotifier()
        let (vm, _) = await open { $0.environment(\.notifier, notifier) }
        fake.on("ConversationsService/GetMessage", .message(Psmith_V1_GetMessageResponse.with {
            $0.message = .with { $0.id = "m3"; $0.contextID = "ctx-1"; $0.role = .assistant; $0.parentID = "m2"
                $0.content = "Here is why it jumps."; $0.displayContent = "Here is why it jumps." }
        }))
        fake.onStream("StreamsService/SubscribeStream", [Psmith_V1_SubscribeStreamResponse.with {
            $0.terminal = .with {
                $0.id = "run-9"; $0.conversationID = "c-1"; $0.contextID = "ctx-1"
                $0.status = .completed; $0.purpose = .assistantResponse; $0.resultMessageID = "m3"
            }
        }])
        app.streamHub.register(runID: "run-9", conversationID: "c-1", contextID: "ctx-1", purpose: .assistantResponse)
        await waitFor("the notifier never heard") { !notifier.calls.isEmpty }
        XCTAssertEqual(notifier.calls.first?.conversationID, "c-1")
        XCTAssertEqual(notifier.calls.first?.messageID, "m3")
        XCTAssertEqual(notifier.calls.first?.title, "Scroll review")
        XCTAssertEqual(notifier.calls.first?.preview, "Here is why it jumps.")
        XCTAssertEqual(vm.messages.last?.id, "m3")
    }
}

/// The app's foreground state, set by the test.
@Observable private final class Phase {
    var value: ScenePhase = .active
}

private struct PhaseHost<Content: View>: View {
    let phase: Phase
    @ViewBuilder let content: () -> Content
    var body: some View { content().environment(\.scenePhase, phase.value) }
}

/// Keeps every "reply finished" the screen passes on.
@MainActor
final class RecordingNotifier: Notifier, @unchecked Sendable {
    struct Call { let conversationID: String; let title: String?; let messageID: String; let preview: String }
    var calls: [Call] = []
    func generationCompleted(conversationID: String, conversationTitle: String?, messageID: String, preview: String) {
        calls.append(Call(conversationID: conversationID, title: conversationTitle, messageID: messageID, preview: preview))
    }
}
