import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The app's root, ChatsRoot, over a fake psmithd: what it asks the
/// server for, and how a notification tap finds its conversation.
@MainActor
final class ChatsFakeTests: FakeServerCase {
    private func conversation(_ id: String, _ title: String, archived: Bool = false) -> Psmith_V1_Conversation {
        .with {
            $0.id = id
            $0.profileID = "p-1"
            $0.title = title
            $0.activeContextID = "ctx-\(id)"
            if archived { $0.archivedAt = .at(Date()) }
        }
    }

    private final class Listing: @unchecked Sendable {
        private let lock = NSLock()
        private var _active: [Psmith_V1_Conversation]
        init(_ active: [Psmith_V1_Conversation]) { _active = active }
        var active: [Psmith_V1_Conversation] { lock.withLock { _active } }
        func add(_ c: Psmith_V1_Conversation) { lock.withLock { _active.append(c) } }
    }

    @discardableResult
    private func serveList(_ active: [Psmith_V1_Conversation], archived: [Psmith_V1_Conversation] = []) -> Listing {
        let listing = Listing(active)
        fake.on("ConversationsService/ListConversations") { body in
            let req = (try? Psmith_V1_ListConversationsRequest(serializedBytes: body)) ?? .init()
            var rows = req.archived ? archived : listing.active
            if req.hasTitleQuery, !req.titleQuery.isEmpty {
                rows = rows.filter { $0.title.localizedCaseInsensitiveContains(req.titleQuery) }
            }
            return .message(Psmith_V1_ListConversationsResponse.with { $0.conversations = rows })
        }
        fake.on("ConversationsService/GetConversation") { body in
            let id = (try? Psmith_V1_GetConversationRequest(serializedBytes: body).id) ?? ""
            guard let c = (listing.active + archived).first(where: { $0.id == id }) else { return .notFound() }
            return .message(Psmith_V1_GetConversationResponse.with {
                $0.conversation = c
                $0.activeContext = .with { $0.id = c.activeContextID; $0.conversationID = c.id }
            })
        }
        return listing
    }

    private func mountRoot(navigator: iOSNavigator? = nil) {
        mount(ChatsRoot(user: Board.user), app: app, convos: convos, navigator: navigator)
    }

    func testTheListShowsWhatTheServerHasAndSearchAsksTheServer() async throws {
        serveList([conversation("c-1", "Aardvark notes"), conversation("c-2", "Zebra plans")])
        await convos.refresh()
        mountRoot()
        await waitForText("aardvark notes")
        await waitForText("zebra plans")

        await type("zebra", into: try XCTUnwrap(field("Search"), "no search field"))
        await waitFor("the search never reached the model") { self.convos.listMode == .search && self.convos.conversations.map(\.id) == ["c-2"] }
        let asked = fake.calls("ConversationsService/ListConversations")
            .compactMap { try? Psmith_V1_ListConversationsRequest(serializedBytes: $0) }
        XCTAssertTrue(asked.contains { $0.titleQuery == "zebra" }, "the title filter must run on the server: \(asked.map(\.titleQuery))")

        await press("Clear search")
        await waitFor("clearing the search never brought the list back") {
            self.convos.listMode == .allChats && self.convos.conversations.count == 2
        }
    }

    /// A notification tap sets the pending id; the root pushes that
    /// conversation and clears the signal so it can't fire twice.
    func testANotificationTapOpensItsConversation() async throws {
        serveList([conversation("c-1", "Aardvark notes"), conversation("c-2", "Zebra plans")])
        await convos.refresh()
        let navigator = iOSNavigator()
        mountRoot(navigator: navigator)
        await waitForText("aardvark notes")
        navigator.pendingConversationSelection = "c-2"
        await waitFor("the signal was never consumed") { navigator.pendingConversationSelection == nil }
        await waitFor("the conversation never opened") { self.app.streamHub.viewingConversationIDs.contains("c-2") }
        await waitForCall("ConversationsService/GetConversation")
        let get: Psmith_V1_GetConversationRequest = try XCTUnwrap(fake.last("ConversationsService/GetConversation"))
        XCTAssertEqual(get.id, "c-2")
    }

    /// The tapped conversation was made on another device and isn't in the
    /// list yet: one refresh, then it opens.
    func testANotificationForAConversationNotListedYetRefreshesOnce() async throws {
        let listing = serveList([conversation("c-1", "Aardvark notes")])
        await convos.refresh()
        let navigator = iOSNavigator()
        mountRoot(navigator: navigator)
        await waitForText("aardvark notes")
        let before = fake.count("ConversationsService/ListConversations")
        listing.add(conversation("c-9", "Made elsewhere"))
        navigator.pendingConversationSelection = "c-9"
        await waitFor("the conversation never opened") { self.app.streamHub.viewingConversationIDs.contains("c-9") }
        XCTAssertGreaterThan(fake.count("ConversationsService/ListConversations"), before, "the stale list was never refreshed")
        XCTAssertNil(navigator.pendingConversationSelection)
    }

    func testANotificationForAConversationThatIsGoneOpensNothing() async throws {
        serveList([conversation("c-1", "Aardvark notes")])
        await convos.refresh()
        let navigator = iOSNavigator()
        navigator.pendingConversationSelection = "c-deleted"
        mountRoot(navigator: navigator)
        await waitFor("the signal was never consumed") { navigator.pendingConversationSelection == nil }
        await spin(0.6)
        XCTAssertTrue(app.streamHub.viewingConversationIDs.isEmpty)
        XCTAssertEqual(fake.count("ConversationsService/GetConversation"), 0)
        await waitForText("aardvark notes")
    }

    func testLaunchOfflineStandsInForTheListAndRetries() async throws {
        var retries = 0
        mount(ChatsRoot(user: Board.user, launchOffline: true, retry: { retries += 1 }), app: app, convos: convos)
        await waitForText("can't reach")
        XCTAssertNil(field("Search"), "the list drew under the offline state")
        await press("Retry")
        await waitFor("retry never ran") { retries == 1 }
    }

    // MARK: Row actions

    func testRowActionsFollowTheConversationsState() {
        let active = PsmithConversation(from: conversation("c-1", "A"))
        var pinnedProto = conversation("c-2", "B")
        pinnedProto.pinnedAt = .at(Date())
        let pinned = PsmithConversation(from: pinnedProto)
        let archived = PsmithConversation(from: conversation("c-3", "C", archived: true))

        XCTAssertEqual(ChatRowAction.swipeLeading(active), [.pin])
        XCTAssertEqual(ChatRowAction.swipeLeading(pinned), [.unpin])
        XCTAssertEqual(ChatRowAction.swipeLeading(archived), [], "an archived conversation can't be pinned")
        XCTAssertEqual(ChatRowAction.swipeTrailing(active), [.delete, .archive, .rename])
        XCTAssertEqual(ChatRowAction.swipeTrailing(archived), [.delete, .unarchive])
        XCTAssertEqual(ChatRowAction.menu(active), [.pin, .rename, .archive, .delete])
        XCTAssertEqual(ChatRowAction.menu(pinned), [.unpin, .rename, .archive, .delete])
        XCTAssertEqual(ChatRowAction.menu(archived), [.unarchive, .delete])

        let all: [ChatRowAction] = [.pin, .unpin, .rename, .archive, .unarchive, .delete]
        XCTAssertEqual(all.map(\.title), ["Pin", "Unpin", "Rename", "Archive", "Unarchive", "Delete"])
        XCTAssertEqual(all.map(\.systemImage), ["pin", "pin.slash", "pencil", "archivebox", "square.and.arrow.up", "trash"])
        XCTAssertEqual(ChatRowAction.pin.tint, ChatRowAction.unpin.tint)
        XCTAssertNotEqual(ChatRowAction.delete.tint, ChatRowAction.archive.tint)
    }
}
