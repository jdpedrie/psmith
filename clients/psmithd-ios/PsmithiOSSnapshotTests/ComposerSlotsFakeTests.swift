import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The cards that take the composer's place: a summary under review, an
/// archived conversation, and a tool asking for input. Each is pressed
/// through its buttons over a fake psmithd and the request read back.
@MainActor
final class ComposerSlotsFakeTests: FakeServerCase {
    private func model() -> ConversationViewModel {
        SnapshotStubs.makeConversationViewModel(conversation: PagesBoard.conversation, client: app.client,
                                                messages: [], contexts: PagesBoard.contexts,
                                                availableModels: PagesBoard.models, providerLabels: PagesBoard.labels,
                                                providerTypes: PagesBoard.types)
    }

    private func summary(finish: String? = nil, outputTokens: Int32? = nil) -> PsmithMessage {
        PsmithMessage(id: "sum-1", contextID: "ctx-c-scroll", parentID: "m4", role: .compressionSummary,
                      content: "The story so far.", usage: outputTokens.map { PsmithMessageUsage(outputTokens: $0) },
                      finishReason: finish)
    }

    private func slot<V: View>(_ v: V) {
        mount(VStack { Spacer(); v.padding(16) }, app: app, convos: convos)
    }

    // MARK: Review

    func testConfirmingASummaryPromotesItToANewContext() async throws {
        let vm = model(), ui = ConversationUIState()
        slot(ReviewCard(message: summary(), model: vm, ui: ui))
        await waitForLabel("Compression awaiting review")
        await waitForLabel("Confirm to continue in a fresh context")
        await press("Confirm")
        await waitForCall("ConversationsService/PromoteCompactionToNewContext")
        let req: Psmith_V1_PromoteCompactionToNewContextRequest =
            try XCTUnwrap(fake.last("ConversationsService/PromoteCompactionToNewContext"))
        XCTAssertEqual(req.messageID, "sum-1")
    }

    func testDeletingASummaryAsksFirstAndCancelKeepsIt() async throws {
        let vm = model(), ui = ConversationUIState()
        slot(ReviewCard(message: summary(), model: vm, ui: ui))
        await press("Delete")
        XCTAssertTrue(ui.confirmingSummaryDelete)
        await waitForLabel("Delete the summary?")
        await press("Cancel")
        XCTAssertFalse(ui.confirmingSummaryDelete)
        XCTAssertEqual(fake.count("ConversationsService/DeleteMessage"), 0)

        await press("Delete")
        await waitForLabel("The conversation carries on in this context as if it never compressed.")
        await press("Delete")
        XCTAssertFalse(ui.confirmingSummaryDelete)
        await waitForCall("ConversationsService/DeleteMessage")
        let req: Psmith_V1_DeleteMessageRequest = try XCTUnwrap(fake.last("ConversationsService/DeleteMessage"))
        XCTAssertEqual(req.id, "sum-1")
    }

    func testEditOpensTheSummaryInTheEditor() async throws {
        let vm = model(), ui = ConversationUIState()
        vm.selectingTextMessageID = "m2"
        slot(ReviewCard(message: summary(), model: vm, ui: ui))
        await press("Edit")
        XCTAssertEqual(vm.editingMessage?.id, "sum-1")
        XCTAssertNil(vm.selectingTextMessageID)
    }

    func testATruncatedSummarySaysWhereItStopped() async throws {
        let vm = model(), ui = ConversationUIState()
        slot(ReviewCard(message: summary(finish: "max_tokens", outputTokens: 8192), model: vm, ui: ui))
        await waitForLabel("Truncated summary awaiting review")
        await waitForLabel("It stopped at the 8,192 token output limit. Confirming keeps the cut text.")

        slot(ReviewCard(message: summary(finish: "length"), model: vm, ui: ui))
        await waitForLabel("It stopped at the model’s output limit. Confirming keeps the cut text.")

        slot(ReviewCard(message: summary(finish: "user_cancelled"), model: vm, ui: ui))
        await waitForLabel("Summary stopped")
        await waitForLabel("You stopped the summary before it finished.")
    }

    // MARK: Archived

    func testUnarchiveRestoresTheConversation() async throws {
        slot(ArchivedCard(conversationID: "c-arch", archivedAt: Date(timeIntervalSince1970: 1_770_000_000)))
        await waitForLabel("Unarchive to reply.")
        await press("Unarchive")
        await waitForCall("ConversationsService/UnarchiveConversation")
        let req: Psmith_V1_UnarchiveConversationRequest = try XCTUnwrap(fake.last("ConversationsService/UnarchiveConversation"))
        XCTAssertEqual(req.id, "c-arch")
    }

    // MARK: Tool input

    private let respondPath = "/conversations/c-1/elicitations/el-1/respond"

    private func request() -> ElicitRequest {
        let schema: [String: Any] = [
            "type": "object",
            "required": ["api_key"],
            "properties": [
                "api_key": ["type": "string", "format": "password", "description": "Your key"],
                "region": ["type": "string", "default": "us-east"],
                "max_results": ["type": "integer", "default": 5],
                "allow_writes": ["type": "boolean", "default": true],
            ],
        ]
        return ElicitRequest(id: "el-1", message: "GitHub wants a token.",
                             schemaJSON: try! JSONSerialization.data(withJSONObject: schema), title: "GitHub needs input")
    }

    private func respondBodies() -> [[String: Any]] {
        fake.calls(respondPath).compactMap { (try? JSONSerialization.jsonObject(with: $0)) as? [String: Any] }
    }

    func testSubmitWaitsForTheRequiredFieldThenSendsEveryValue() async throws {
        slot(ElicitCard(conversationID: "c-1", request: request()))
        await waitForLabel("GitHub needs input")
        await waitForLabel("GitHub wants a token.")
        await waitForLabel("The reply waits until you answer.")
        XCTAssertEqual(element("Submit")?.accessibilityTraits.contains(.notEnabled), true, "the key is required")
        await waitFor("a default never filled its field") { self.textFields().contains { $0.text == "us-east" } }
        XCTAssertTrue(textFields().contains { $0.text == "5" })
        let key = try XCTUnwrap(textFields().first { $0.placeholder == "Your key" })
        XCTAssertTrue(key.isSecureTextEntry, "a password field hides what's typed")
        await type("ghp-test-token", into: key)
        XCTAssertEqual(element("Submit")?.accessibilityTraits.contains(.notEnabled), false)
        await press("Submit")
        await waitForCall(respondPath)
        let body = try XCTUnwrap(respondBodies().last)
        XCTAssertEqual(body["action"] as? String, "accept")
        let content = try XCTUnwrap(body["content"] as? [String: Any])
        XCTAssertEqual(content["api_key"] as? String, "ghp-test-token")
        XCTAssertEqual(content["region"] as? String, "us-east")
        XCTAssertEqual(content["max_results"] as? Int, 5)
        XCTAssertEqual(content["allow_writes"] as? Bool, true)
    }

    func testDeclineAndCancelSendNoContent() async throws {
        slot(ElicitCard(conversationID: "c-1", request: request()))
        await press("Decline")
        await waitForCall(respondPath)
        XCTAssertEqual(respondBodies().last?["action"] as? String, "decline")
        XCTAssertNil(respondBodies().last?["content"])
        await press("Cancel")
        await waitForCall(respondPath, count: 2)
        XCTAssertEqual(respondBodies().last?["action"] as? String, "cancel")
    }

    func testAFailedAnswerSaysWhyAndATooLateOneIsDropped() async throws {
        fake.on(respondPath, .failure(code: "internal", message: "tool crashed"))
        slot(ElicitCard(conversationID: "c-1", request: request()))
        await press("Decline")
        // The hint gives way to the failure. What the failure says is
        // PsmithKit's to word; see the report on PsmithElicitationError.
        await waitFor("the failure never showed") { !self.hasText("The reply waits until you answer.") }

        fake.on(respondPath, .notFound())
        await press("Decline")
        await waitForLabel("The reply waits until you answer.")
    }

    func testTheSchemaOrdersFieldsAndLabelsThem() {
        let schema = ElicitSchema(request().schemaJSON)
        XCTAssertEqual(schema.fields.map(\.name), ["api_key", "max_results", "region", "allow_writes"],
                       "text fields first, alphabetical, then switches")
        XCTAssertEqual(schema.fields.map(\.label), ["Api Key", "Max Results", "Region", "Allow Writes"])
        XCTAssertEqual(schema.fields.first?.kind, .password)
        XCTAssertFalse(schema.requiredFilled(["api_key": "  "]))
        XCTAssertTrue(schema.requiredFilled(["api_key": "k"]))

        let payload = try! XCTUnwrap(schema.payload(fields: ["max_results": "x"], bools: [:]))
        let back = try! XCTUnwrap(JSONSerialization.jsonObject(with: payload) as? [String: Any])
        XCTAssertEqual(back["api_key"] as? String, "", "an unfilled text field sends empty")
        XCTAssertEqual(back["max_results"] as? Int, 0, "a non-number sends 0")
        XCTAssertEqual(back["allow_writes"] as? Bool, false)
        XCTAssertTrue(ElicitSchema(Data("nope".utf8)).fields.isEmpty)
    }
}
