import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The chats list's header controls over a fake psmithd: searching the
/// archive, cancelling a search, and select mode's bulk pin.
@MainActor
final class ChatsRootFakeTests: FakeServerCase {
    private func conversation(_ id: String, _ title: String, archived: Bool = false) -> Psmith_V1_Conversation {
        .with {
            $0.id = id
            $0.profileID = "p-1"
            $0.title = title
            $0.activeContextID = "ctx-\(id)"
            if archived { $0.archivedAt = .at(Date()) }
        }
    }

    private func serveList(_ active: [Psmith_V1_Conversation], archived: [Psmith_V1_Conversation] = []) {
        fake.on("ConversationsService/ListConversations") { body in
            let req = (try? Psmith_V1_ListConversationsRequest(serializedBytes: body)) ?? .init()
            var rows = req.archived ? archived : active
            if req.hasTitleQuery, !req.titleQuery.isEmpty {
                rows = rows.filter { $0.title.localizedCaseInsensitiveContains(req.titleQuery) }
            }
            return .message(Psmith_V1_ListConversationsResponse.with { $0.conversations = rows })
        }
    }

    private func listRequests() -> [Psmith_V1_ListConversationsRequest] {
        fake.calls("ConversationsService/ListConversations").compactMap { try? Psmith_V1_ListConversationsRequest(serializedBytes: $0) }
    }

    private func mountRoot() async {
        await convos.refresh()
        mount(ChatsRoot(user: Board.user), app: app, convos: convos)
    }

    func testSearchCanLookInTheArchiveAndCancelEndsIt() async throws {
        serveList([conversation("c-1", "Tide tables"), conversation("c-2", "Garden plan")],
                  archived: [conversation("c-9", "Old tide notes", archived: true)])
        await mountRoot()
        await waitForText("garden plan")
        await type("tide", into: try XCTUnwrap(field("Search"), "no search field"))
        await waitForLabel("1 result")
        await waitForElement("Cancel search")

        await press("Archived")
        await waitFor("the archive was never asked for") { self.listRequests().contains { $0.archived } }
        await waitForText("old tide notes")

        await press("Active")
        await waitForText("tide tables")

        await press("Cancel search")
        await waitFor("cancel left the search up") { self.convos.listMode == .allChats }
        XCTAssertEqual(field("Search")?.text ?? "", "")
        await waitForLabel("Chats")
    }

    func testSelectModePinsEverySelectedConversation() async throws {
        serveList([conversation("c-1", "Tide tables"), conversation("c-2", "Garden plan")])
        await mountRoot()
        await waitForText("garden plan")
        await press("Select conversations")
        await waitForLabel("Select")
        await press("Select All")
        await waitForLabel("2 selected")

        await press("Pin")
        await waitForCall("ConversationsService/PinConversation", count: 2)
        let ids = fake.calls("ConversationsService/PinConversation")
            .compactMap { try? Psmith_V1_PinConversationRequest(serializedBytes: $0).id }
        XCTAssertEqual(Set(ids), ["c-1", "c-2"])

        await press("Done")
        await waitForElement("Select conversations")
        XCTAssertFalse(hasText("selected"))
    }

    // MARK: Price-change notes (ADR-0023)

    private func priceChange(_ id: String, _ name: String, input: (Double, Double)) -> Psmith_V1_ModelPriceChange {
        .with {
            $0.id = id
            $0.userModelProviderID = "prov-1"
            $0.modelID = id
            $0.displayName = name
            $0.oldPricing = .with { $0.inputPerMillionTokens = input.0; $0.outputPerMillionTokens = 75 }
            $0.newPricing = .with { $0.inputPerMillionTokens = input.1; $0.outputPerMillionTokens = 60 }
            $0.changedAt = .at(Date())
        }
    }

    /// The server's open notes, as a list the dismiss stub takes from.
    private final class Notes: @unchecked Sendable {
        private let lock = NSLock()
        private var rows: [Psmith_V1_ModelPriceChange]
        init(_ rows: [Psmith_V1_ModelPriceChange]) { self.rows = rows }
        var all: [Psmith_V1_ModelPriceChange] { lock.withLock { rows } }
        func remove(_ id: String) { lock.withLock { rows.removeAll { $0.id == id } } }
    }

    private func serveNotes(_ notes: Notes, dismissFails: Bool = false) {
        fake.on("ModelProvidersService/ListModelPriceChanges") { _ in
            .message(Psmith_V1_ListModelPriceChangesResponse.with { $0.changes = notes.all })
        }
        fake.on("ModelProvidersService/DismissModelPriceChange") { body in
            if dismissFails { return .unavailable() }
            let req = (try? Psmith_V1_DismissModelPriceChangeRequest(serializedBytes: body)) ?? .init()
            notes.remove(req.id)
            return .message(Psmith_V1_DismissModelPriceChangeResponse())
        }
    }

    func testAPriceChangeShowsAsANoteAboveTheConversations() async throws {
        serveList([conversation("c-1", "Tide tables")])
        serveNotes(Notes([priceChange("m-1", "Claude Opus", input: (15, 12))]))
        await mountRoot()
        await waitForText("tide tables")
        await waitForText("claude opus price changed")
        let text = screenText()
        XCTAssertTrue(text.contains("input $15") && text.contains("$12 per 1m tokens"), "the note doesn't say what moved: \(text)")
        XCTAssertTrue(text.contains("output $75") && text.contains("$60 per 1m tokens"), "the note doesn't say what moved: \(text)")
        XCTAssertNotNil(element("Dismiss price change for Claude Opus"), "the note has no dismiss control")
        // Above the list's rows.
        func top(_ part: String) -> CGFloat? {
            elements().last { $0.isAccessibilityElement && ($0.accessibilityLabel ?? "").contains(part) }?.accessibilityFrame.minY
        }
        let note = try XCTUnwrap(top("price changed"), "the note isn't in the accessibility tree")
        let row = try XCTUnwrap(top("Tide tables"), "the conversation row isn't in the accessibility tree")
        XCTAssertLessThan(note, row, "the note sits under the conversations")
    }

    func testDismissingANoteTakesItAwayAndTellsTheServer() async throws {
        serveList([conversation("c-1", "Tide tables")])
        let notes = Notes([priceChange("m-1", "Claude Opus", input: (15, 12)), priceChange("m-2", "Gemini Pro", input: (2, 3))])
        serveNotes(notes)
        await mountRoot()
        await waitForText("claude opus price changed")
        await waitForText("gemini pro price changed")

        await press("Dismiss price change for Claude Opus")
        await waitFor("the note stayed on screen") { !self.screenText().contains("claude opus price changed") }
        await waitFor("the server was never told") {
            self.fake.calls("ModelProvidersService/DismissModelPriceChange")
                .compactMap { try? Psmith_V1_DismissModelPriceChangeRequest(serializedBytes: $0) }.map(\.id) == ["m-1"]
        }
        XCTAssertTrue(screenText().contains("gemini pro price changed"), "the other note went with it")
        XCTAssertEqual(notes.all.map(\.id), ["m-2"])
    }

    func testADismissalTheServerRefusesPutsTheNoteBack() async throws {
        serveList([conversation("c-1", "Tide tables")])
        serveNotes(Notes([priceChange("m-1", "Claude Opus", input: (15, 12))]), dismissFails: true)
        await mountRoot()
        await waitForText("claude opus price changed")
        await press("Dismiss price change for Claude Opus")
        await waitFor("the dismissal never reached the server") {
            !self.fake.calls("ModelProvidersService/DismissModelPriceChange").isEmpty
        }
        await waitForText("claude opus price changed")
        XCTAssertNotNil(app.priceChanges.dismissError)
    }

    func testNoNotesLeavesTheListAsItWas() async throws {
        serveList([conversation("c-1", "Tide tables")])
        await mountRoot()
        await waitForText("tide tables")
        await spin(0.5)
        XCTAssertFalse(screenText().contains("price changed"))
        XCTAssertFalse(labels().contains { $0.hasPrefix("Dismiss price change") })
    }
}
