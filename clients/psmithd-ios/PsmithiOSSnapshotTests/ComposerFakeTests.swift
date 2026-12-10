import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The composer's buttons, chip, tray and attachment strip, pressed through
/// the accessibility tree over a fake psmithd, with the request each one
/// sends read back.
@MainActor
final class ComposerFakeTests: FakeServerCase {
    private var opened: [ConversationPage] = []

    private var question: PsmithMessage {
        PsmithMessage(id: "m1", contextID: "ctx-c-scroll", role: .user, content: "Why does the transcript jump?")
    }

    private func reply(persona: String? = nil) -> PsmithMessage {
        PsmithMessage(id: "m2", contextID: "ctx-c-scroll", parentID: "m1", role: .assistant,
                      content: "A row above the fold changed height.", providerID: PagesBoard.anthropic,
                      modelID: "claude-opus-4-7", persona: persona)
    }

    private func model(_ messages: [PsmithMessage], streamRunID: String? = nil, isCompacting: Bool = false) -> ConversationViewModel {
        SnapshotStubs.makeConversationViewModel(conversation: PagesBoard.conversation, client: app.client,
                                                messages: messages, contexts: PagesBoard.contexts,
                                                availableModels: PagesBoard.models, providerLabels: PagesBoard.labels,
                                                providerTypes: PagesBoard.types, streamRunID: streamRunID,
                                                isCompacting: isCompacting)
    }

    /// Pushed in a NavigationStack, as the conversation screen is: a
    /// plugin panel opens as a navigation destination.
    private func composer(_ vm: ConversationViewModel, _ ui: ConversationUIState = ConversationUIState()) {
        page {
            VStack { Spacer(); Composer(model: vm, ui: ui) }
                .environment(\.openConversationPage, OpenConversationPage { [weak self] in self?.opened.append($0) })
        }
    }

    /// The tray's Model tile and the composer's model chip share a label;
    /// the chip is the one that reads out the model.
    private func modelElements() -> (tile: NSObject?, chip: NSObject?) {
        let all = elements().filter { $0.isAccessibilityElement && $0.accessibilityLabel == "Model" }
        return (all.first { $0.accessibilityValue == nil }, all.first { $0.accessibilityValue != nil })
    }

    private func sendRequests() -> [Psmith_V1_SendMessageRequest] {
        fake.calls("ConversationsService/SendMessage").compactMap { try? Psmith_V1_SendMessageRequest(serializedBytes: $0) }
    }

    // MARK: Trailing button

    func testResendAsksForAReplyToTheLastUnansweredMessage() async throws {
        let vm = model([question])
        composer(vm)
        await waitForElement("Resend your last message")
        XCTAssertFalse(has("Send"), "with nothing typed and no reply, the button resends rather than sends")
        await press("Resend your last message")
        await waitForCall("ConversationsService/SendMessage")
        let req = try XCTUnwrap(sendRequests().last)
        XCTAssertTrue(req.regenerate)
        XCTAssertEqual(req.parentMessageID, "m1")
        XCTAssertTrue(req.content.isEmpty, "a resend sends no new text")
    }

    func testAnAnsweredConversationOffersSendNotResend() async throws {
        composer(model([question, reply()]))
        await waitForElement("Send")
        XCTAssertFalse(has("Resend your last message"))
    }

    func testStopCancelsTheRunningReply() async throws {
        let vm = model([question], streamRunID: "run-1")
        app.streamHub.register(runID: "run-1", conversationID: vm.conversation.id, contextID: "ctx-c-scroll",
                               purpose: .assistantResponse)
        composer(vm)
        await press("Stop the reply")
        await waitForCall("StreamsService/CancelStream")
        let req: Psmith_V1_CancelStreamRequest = try XCTUnwrap(fake.last("StreamsService/CancelStream"))
        XCTAssertEqual(req.streamRunID, "run-1")
    }

    func testACompactionIsStoppedFromTheSameButton() async throws {
        composer(model([question, reply()], isCompacting: true))
        await waitForElement("Stop the compaction")
        XCTAssertFalse(has("Send"))
    }

    // MARK: Council

    func testContinueTheDiscussionAsksTheNextVoiceFromTheLastReply() async throws {
        let vm = model([question, reply(persona: "Skeptic")])
        composer(vm)
        await press(containing: "Continue the discussion")
        await waitForCall("ConversationsService/SendMessage")
        let req = try XCTUnwrap(sendRequests().last)
        XCTAssertTrue(req.continueDiscussion)
        XCTAssertEqual(req.parentMessageID, "m2")
    }

    func testANamelessReplyHasNoContinueChip() async throws {
        composer(model([question, reply()]))
        await waitForElement("Send")
        XCTAssertFalse(hasText("Continue the discussion"))
    }

    // MARK: Pages

    func testCallSettingsOpensItsPageAndClosesTheTray() async throws {
        let ui = ConversationUIState()
        ui.trayOpen = true
        composer(model([question, reply()]), ui)
        await press("Call settings")
        XCTAssertEqual(opened, [.callSettings])
        XCTAssertFalse(ui.trayOpen)
    }

    func testTheModelChipsActionOpensThePicker() async throws {
        let ui = ConversationUIState()
        ui.trayOpen = true
        composer(model([question, reply()]), ui)
        await waitForElement("Model")
        let chip = try XCTUnwrap(modelElements().chip)
        XCTAssertEqual(chip.accessibilityValue, "Claude Opus 4.7")
        let action = try XCTUnwrap(chip.accessibilityCustomActions?.first { $0.name == "Choose model" })
        _ = action.actionHandler?(action)
        await spin(0.2)
        XCTAssertEqual(opened, [.models])
        XCTAssertFalse(ui.trayOpen)
    }

    func testTheTraysTilesOpenTheirPages() async throws {
        let ui = ConversationUIState()
        composer(model([question, reply()]), ui)
        await press("Add photos, files and actions")
        XCTAssertTrue(ui.trayOpen)
        await waitForElement("Close the tray")
        let tile = try XCTUnwrap(modelElements().tile)
        tile.accessibilityActivate()
        await spin(0.3)
        XCTAssertEqual(opened.last, .models)
        XCTAssertFalse(ui.trayOpen)

        await press("Add photos, files and actions")
        await press("Plugins")
        XCTAssertEqual(opened.last, .info)
        await press("Add photos, files and actions")
        await press("Settings")
        XCTAssertEqual(opened, [.models, .info, .info])
    }

    func testAPluginPanelTileOpensThePanel() async throws {
        fake.on("ProfilesService/ListPluginTypes", .message(Psmith_V1_ListPluginTypesResponse.with {
            $0.pluginTypes = [
                .with { $0.name = "notes"; $0.displayName = "Notes"; $0.panel = .with { $0.title = "Scratchpad" } },
                .with { $0.name = "dice"; $0.displayName = "Dice" },
            ]
        }))
        let vm = model([question, reply()])
        await vm.loadPanels()
        XCTAssertEqual(vm.panelPlugins.map(\.name), ["notes"], "only a plugin with a panel gets a tile")
        let ui = ConversationUIState()
        composer(vm, ui)
        await press("Add photos, files and actions")
        await press("Scratchpad")
        XCTAssertFalse(ui.trayOpen)
        await waitForCall("ConversationsService/GetPluginPanel")
        let req: Psmith_V1_GetPluginPanelRequest = try XCTUnwrap(fake.last("ConversationsService/GetPluginPanel"))
        XCTAssertEqual(req.pluginName, "notes")
        XCTAssertEqual(req.conversationID, vm.conversation.id)
    }

    // MARK: Attachments

    func testPendingFilesShowTheirNameAndSizeAndCanBeRemoved() async throws {
        let vm = model([question, reply()])
        vm.pendingAttachments = [
            PendingAttachment(fileID: "f-pdf", mimeType: "application/pdf", originalFilename: "invoice.pdf",
                              previewData: Data(repeating: 1, count: 2048), width: 0, height: 0),
            PendingAttachment(fileID: "f-audio", mimeType: "audio/m4a", originalFilename: "memo.m4a",
                              previewData: Data(), width: 0, height: 0),
            PendingAttachment(fileID: "f-video", mimeType: "video/mp4", originalFilename: nil,
                              previewData: Data(), width: 0, height: 0),
            PendingAttachment(fileID: "f-img", mimeType: "image/png", originalFilename: "broken.png",
                              previewData: Data("not a png".utf8), width: 0, height: 0),
        ]
        vm.attachmentUploadCount = 1
        composer(vm)
        await waitForLabel("invoice.pdf")
        await waitForLabel("memo.m4a")
        XCTAssertTrue(hasText("File"), "an unnamed file is called File")
        XCTAssertTrue(hasText("2 KB"), "\(labels())")
        await waitForElement("Uploading attachment")
        XCTAssertEqual(elements().filter { $0.isAccessibilityElement && $0.accessibilityLabel == "Remove attachment" }.count, 4)
        XCTAssertEqual(element("Send after the upload finishes")?.accessibilityTraits.contains(.notEnabled), true)

        await press("Remove attachment")
        XCTAssertEqual(vm.pendingAttachments.count, 3, "one press removes one attachment")
    }
}
