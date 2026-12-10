import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The conversation list on a fake server: search, the filter chips, the
/// archive, and a row's rename, pin, archive and delete, each read back
/// from what the server was sent and what the list then shows.
@Suite(.serialized)
@MainActor
struct ConversationListTests {
    /// The conversations a fake server holds, active and archived.
    final class Shelf: @unchecked Sendable {
        struct State {
            var active: [Psmith_V1_Conversation]
            var archived: [Psmith_V1_Conversation] = []
            /// Rows per page; nil serves everything at once.
            var page: Int?
        }

        let backend: FakeBackend
        let state: Locked<State>

        init(active: [Psmith_V1_Conversation], archived: [Psmith_V1_Conversation] = [], page: Int? = nil) throws {
            backend = try FakeBackend()
            state = Locked(State(active: active, archived: archived, page: page))
            let state = self.state
            backend.on("ConversationsService/ListConversations") { (req: Psmith_V1_ListConversationsRequest) in
                let s = state.value
                var rows = req.archived ? s.archived : s.active
                if req.hasTitleQuery { rows = rows.filter { $0.title.localizedCaseInsensitiveContains(req.titleQuery) } }
                var out = Psmith_V1_ListConversationsResponse()
                guard let page = s.page else {
                    out.conversations = rows
                    return out
                }
                let start = Int(req.pageToken) ?? 0
                out.conversations = Array(rows.dropFirst(start).prefix(page))
                if start + page < rows.count { out.nextPageToken = "\(start + page)" }
                return out
            }
            var profiles = Psmith_V1_ListProfilesResponse()
            profiles.profiles = [("p-demo", "Demo Assistant"), ("p-pirate", "Pirate Tutor")].map { id, name in
                var p = Psmith_V1_Profile()
                p.id = id
                p.name = name
                return p
            }
            backend.stub("ProfilesService/ListProfiles", profiles)
            backend.on("ConversationsService/UpdateConversation") { (req: Psmith_V1_UpdateConversationRequest) in
                var s = state.value
                var out = Psmith_V1_UpdateConversationResponse()
                if let i = s.active.firstIndex(where: { $0.id == req.id }) {
                    if req.hasTitle { s.active[i].title = req.title }
                    out.conversation = s.active[i]
                }
                state.value = s
                return out
            }
            backend.on("ConversationsService/PinConversation") { (req: Psmith_V1_PinConversationRequest) in
                var s = state.value
                if let i = s.active.firstIndex(where: { $0.id == req.id }) { s.active[i].pinnedAt = Google_Protobuf_Timestamp(date: Date()) }
                state.value = s
                return Psmith_V1_PinConversationResponse()
            }
            backend.on("ConversationsService/UnpinConversation") { (req: Psmith_V1_UnpinConversationRequest) in
                var s = state.value
                if let i = s.active.firstIndex(where: { $0.id == req.id }) { s.active[i].clearPinnedAt() }
                state.value = s
                return Psmith_V1_UnpinConversationResponse()
            }
        }
    }

    nonisolated static func conversation(_ id: String, _ title: String, profile: String = "p-demo", minutesAgo: Double = 15, pinned: Bool = false, at: Date? = nil) -> Psmith_V1_Conversation {
        var c = Psmith_V1_Conversation()
        c.id = id
        c.profileID = profile
        c.title = title
        c.activeContextID = "ctx-\(id)"
        c.ownerUserID = "user-fixed-1"
        // A fixed minute of today, so every row groups under Today and its
        // stamp reads the same whenever the suite runs.
        let at = at ?? Calendar.current.startOfDay(for: Date()).addingTimeInterval((20 - minutesAgo) * 60)
        c.createdAt = Google_Protobuf_Timestamp(date: at)
        c.updatedAt = c.createdAt
        c.lastActivityAt = c.createdAt
        if pinned { c.pinnedAt = c.createdAt }
        return c
    }

    /// Midday UTC on a fixed day: the same date in any time zone.
    nonisolated static let longAgo = SnapshotFixtures.referenceDate.addingTimeInterval(12 * 3600)

    nonisolated static func three() -> [Psmith_V1_Conversation] {
        [conversation("c-weekly", "Weekly planning", minutesAgo: 1, pinned: true),
         conversation("c-scroll", "Scroll architecture review", minutesAgo: 2),
         conversation("c-pirate", "Pirate tutor: fractions", profile: "p-pirate", minutesAgo: 3)]
    }

    private struct Host: View {
        @Bindable var box: SharedRowViewTests.Box
        var body: some View {
            ConversationListView(showingArchived: $box.on)
                .frame(width: MK.listWidth)
                .background(MKWell())
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
    }

    @MainActor
    struct Scene {
        let shelf: Shelf
        let world: BenchWorld
        let bench: Bench
        let box: SharedRowViewTests.Box
        var backend: FakeBackend { shelf.backend }
        func close() {
            // A field left holding the keyboard in a closed window still
            // answers for it: a later window's Escape never reaches its own field.
            bench.window.makeFirstResponder(nil)
            bench.close()
            bench.window.contentView = nil
            bench.window.close()
            shelf.backend.stop()
        }

        func lists() -> [Psmith_V1_ListConversationsRequest] {
            shelf.backend.requests("ConversationsService/ListConversations", as: Psmith_V1_ListConversationsRequest.self)
        }

        func row(_ title: String) -> NSObject? { bench.control(containing: title) }

        /// The field a row turns into while renaming: the one under the search field.
        var renameField: NSTextField? {
            let fields = bench.fields()
            return fields.count == 2 ? fields.last : nil
        }

        /// Return in the rename field, as `onSubmit` hears it.
        func submitRename() async {
            guard let field = renameField else { return }
            bench.window.makeFirstResponder(field)
            await bench.pump(0.1)
            (field.currentEditor() as? NSTextView)?.doCommand(by: #selector(NSResponder.insertNewline(_:)))
            await bench.pump(0.35)
        }
    }

    private func mount(active: [Psmith_V1_Conversation] = ConversationListTests.three(), archived: [Psmith_V1_Conversation] = [],
                       page: Int? = nil, connectivity: ConnectivityMonitor.State = .online, height: CGFloat = 640,
                       showingArchived: Bool = false, load: Bool = true, titled: Bool = false,
                       prepare: (Shelf, BenchWorld) -> Void = { _, _ in }) async throws -> Scene {
        let shelf = try Shelf(active: active, archived: archived, page: page)
        let world = BenchWorld(backend: shelf.backend, connectivity: connectivity)
        if let page { world.convos.pageSize = Int32(page) }
        prepare(shelf, world)
        if load { await world.convos.refresh() }
        let box = SharedRowViewTests.Box()
        box.on = showingArchived
        let bench = await world.mount(Host(box: box), size: CGSize(width: MK.listWidth, height: height), titled: titled, settle: 0.8)
        return Scene(shelf: shelf, world: world, bench: bench, box: box)
    }

    // MARK: Rows

    @Test
    func theListGroupsWhatTheServerHoldsAndAClickSelectsARow() async throws {
        let s = try await mount()
        defer { s.close() }
        let labels = s.bench.labels()
        #expect(labels.contains("Pinned") && labels.contains("Today"))
        let weekly = try #require(s.row("Weekly planning"))
        #expect(MacE2E.name(weekly).hasSuffix("Demo Assistant"), "the profile is the row's second line")
        #expect(MacE2E.name(try #require(s.row("Pirate tutor: fractions"))).hasSuffix("Pirate Tutor"))
        #expect(s.world.convos.selectedID == nil)

        let scroll = try #require(s.row("Scroll architecture review"))
        await s.bench.click(scroll)
        #expect(s.world.convos.selectedID == "c-scroll")
        await s.bench.waitFor("the row never read as selected") { Bench.isSelected(s.row("Scroll architecture review")) }
        #expect(!Bench.isSelected(s.row("Weekly planning")))
        s.bench.snapshot("selected")
    }

    @Test
    func pinAndUnpinGoToTheServerAndTheMenuWordingFollows() async throws {
        let s = try await mount()
        defer { s.close() }
        let scroll = try #require(s.row("Scroll architecture review"))
        #expect(Set(s.bench.actions(scroll).map(\.name)) == ["Pin", "Rename", "Archive", "Delete…"])
        await s.bench.runAction("Pin", on: scroll)
        await s.bench.waitFor("the pin never reached the server") { s.backend.count("ConversationsService/PinConversation") == 1 }
        #expect(s.backend.requests("ConversationsService/PinConversation", as: Psmith_V1_PinConversationRequest.self).first?.id == "c-scroll")
        // Pinned rows sit above the Today label.
        await s.bench.waitFor("the row never moved under Pinned") {
            let labels = s.bench.labels()
            guard let row = labels.firstIndex(where: { $0.hasPrefix("Scroll architecture review") }), let today = labels.firstIndex(of: "Today") else { return false }
            return row < today
        }

        await s.bench.runAction("Unpin", on: try #require(s.row("Weekly planning")))
        await s.bench.waitFor("the unpin never reached the server") { s.backend.count("ConversationsService/UnpinConversation") == 1 }
        #expect(s.backend.requests("ConversationsService/UnpinConversation", as: Psmith_V1_UnpinConversationRequest.self).first?.id == "c-weekly")
    }

    @Test
    func archiveSendsAndTheRowLeavesTheList() async throws {
        let s = try await mount()
        defer { s.close() }
        await s.bench.runAction("Archive", on: try #require(s.row("Pirate tutor: fractions")))
        await s.bench.waitFor("the archive never reached the server") { s.backend.count("ConversationsService/ArchiveConversation") == 1 }
        #expect(s.backend.requests("ConversationsService/ArchiveConversation", as: Psmith_V1_ArchiveConversationRequest.self).first?.id == "c-pirate")
        await s.bench.waitFor("the archived row stayed") { s.row("Pirate tutor: fractions") == nil }
        #expect(s.world.convos.conversations.map(\.id) == ["c-weekly", "c-scroll"])
    }

    @Test
    func deleteAsksInTheRowAndOnlyDeleteSends() async throws {
        let s = try await mount()
        defer { s.close() }
        await s.bench.runAction("Delete…", on: try #require(s.row("Scroll architecture review")))
        await s.bench.waitForLabel("Delete “Scroll architecture review”?")
        #expect(s.bench.has("Every message goes. This can’t be undone."))
        s.bench.snapshot("delete-confirm")
        await s.bench.click("Cancel")
        await s.bench.waitFor("the row never came back") { s.row("Scroll architecture review") != nil }
        #expect(s.backend.count("ConversationsService/DeleteConversation") == 0)

        // Rename on a row that is asking to delete takes the delete away.
        await s.bench.runAction("Delete…", on: try #require(s.row("Weekly planning")))
        await s.bench.waitForLabel("Delete “Weekly planning”?")
        await s.bench.runAction("Delete…", on: try #require(s.row("Scroll architecture review")))
        await s.bench.waitForLabel("Delete “Scroll architecture review”?")
        #expect(!s.bench.has("Delete “Weekly planning”?"), "one question at a time")
        await s.bench.click("Delete")
        await s.bench.waitFor("the delete never reached the server") { s.backend.count("ConversationsService/DeleteConversation") == 1 }
        #expect(s.backend.requests("ConversationsService/DeleteConversation", as: Psmith_V1_DeleteConversationRequest.self).first?.id == "c-scroll")
        await s.bench.waitFor("the deleted row stayed") { !s.bench.has(containing: "Scroll architecture review") }
    }

    @Test
    func anUntitledConversationIsCalledUntitledInItsRowAndItsQuestion() async throws {
        let s = try await mount(active: [Self.conversation("c-blank", "")])
        defer { s.close() }
        let row = try #require(s.row("Untitled"))
        await s.bench.runAction("Delete…", on: row)
        await s.bench.waitForLabel("Delete “Untitled”?")
    }

    // MARK: Keyboard

    @Test
    func afterAClickTheArrowKeysMoveTheSelectionAndStopAtTheEnds() async throws {
        let s = try await mount()
        defer { s.close() }
        await s.bench.click(try #require(s.row("Weekly planning")))
        #expect(s.world.convos.selectedID == "c-weekly")
        await s.bench.key(125, "\u{F701}")
        #expect(s.world.convos.selectedID == "c-scroll", "down goes to the next row in display order")
        await s.bench.key(125, "\u{F701}")
        await s.bench.key(125, "\u{F701}")
        #expect(s.world.convos.selectedID == "c-pirate", "and stops on the last")
        await s.bench.key(126, "\u{F700}")
        #expect(s.world.convos.selectedID == "c-scroll")
        await s.bench.waitFor("the arrow's row never read as selected") { Bench.isSelected(s.row("Scroll architecture review")) }
    }

    @Test
    func escapeInTheSearchFieldClearsIt() async throws {
        let s = try await mount()
        defer { s.close() }
        let field = try #require(s.bench.fields().first)
        await s.bench.type("pirate", into: field)
        await s.bench.waitForLabel("Titles matching “pirate”")
        await s.bench.escape()
        await s.bench.waitFor("Escape did not clear the search") { field.stringValue.isEmpty && s.row("Weekly planning") != nil }
        #expect(s.world.convos.listMode == .allChats)
    }

    // MARK: Filters

    @Test
    func thePinnedChipNarrowsTheListAndSaysSoWhenNothingFits() async throws {
        let s = try await mount()
        defer { s.close() }
        // "Pinned" names the chip and the section label; the chip is the control.
        await s.bench.click("Pinned")
        await s.bench.waitFor("unpinned rows stayed") { s.row("Scroll architecture review") == nil }
        #expect(s.row("Weekly planning") != nil)
        #expect(s.lists().count == 1, "a filter narrows what is loaded; it asks for nothing")
        s.bench.snapshot("pinned-filter")
        await s.bench.click("All")
        await s.bench.waitFor("the list never widened") { s.row("Scroll architecture review") != nil }

        await s.bench.runAction("Unpin", on: try #require(s.row("Weekly planning")))
        await s.bench.waitFor("the unpin never landed") { s.world.convos.conversations.allSatisfy { $0.pinnedAt == nil } }
        await s.bench.click("Pinned")
        await s.bench.waitForLabel("No matches")
        #expect(s.bench.has("No conversations fit this filter."))
    }

    // MARK: Search

    private func help(_ s: Scene, _ text: String) -> NSObject? {
        s.bench.elements().first { MacE2E.role($0) == "AXButton" && (MacE2E.ax($0, "accessibilityHelp") as? String) == text }
    }

    @Test
    func typingSearchesTitlesOnTheServerAndClearingGoesBackToEverything() async throws {
        let s = try await mount()
        defer { s.close() }
        let field = try #require(s.bench.fields().first)
        await s.bench.type("pirate", into: field)
        await s.bench.waitFor("the search never reached the server") { s.lists().contains { $0.titleQuery == "pirate" } }
        await s.bench.waitForLabel("Titles matching “pirate”")
        await s.bench.waitFor("the list never narrowed") { s.row("Pirate tutor: fractions") != nil && s.row("Weekly planning") == nil }
        #expect(s.bench.control("All") == nil, "the chips step aside for results")
        #expect(s.world.convos.listMode == .search)
        s.bench.snapshot("search-results")

        await s.bench.type("zzz", into: field)
        await s.bench.waitForLabel("No titles match “zzz”")
        #expect(s.bench.has("Search looks at titles only."))
        s.bench.snapshot("search-empty")

        await s.bench.click(try #require(help(s, "Clear search")))
        await s.bench.waitFor("clearing did not bring the list back") { s.row("Weekly planning") != nil && s.row("Scroll architecture review") != nil }
        #expect(field.stringValue.isEmpty)
        #expect(s.world.convos.listMode == .allChats)
        #expect(s.lists().last?.hasTitleQuery == false)
        #expect(s.bench.control("All") != nil)
    }

    @Test
    func aQuickSecondKeystrokeSearchesOnceForWhatWasTypedLast() async throws {
        let s = try await mount()
        defer { s.close() }
        let field = try #require(s.bench.fields().first)
        s.bench.window.makeFirstResponder(field)
        await s.bench.pump(0.1)
        let editor = try #require(field.currentEditor() as? NSTextView)
        editor.insertText("pi", replacementRange: editor.selectedRange())
        await s.bench.pump(0.05)
        editor.insertText("rate", replacementRange: editor.selectedRange())
        await s.bench.waitFor("the search never reached the server") { s.lists().contains { $0.titleQuery == "pirate" } }
        #expect(!s.lists().contains { $0.titleQuery == "pi" }, "the first keystroke's search was dropped before it was sent")
    }

    // MARK: Archive

    @Test
    func theArchiveListsWhatIsArchivedAndUnarchivePutsARowBack() async throws {
        let archived = [Self.conversation("c-old", "Sourdough timing", at: Self.longAgo), Self.conversation("c-older", "Trip to Lisbon", at: Self.longAgo.addingTimeInterval(-86_400 * 3))]
        let s = try await mount(archived: archived)
        defer { s.close() }
        // The way in is the row under the list.
        await s.bench.click(try #require(s.bench.all("Archived").last))
        #expect(s.box.on)
        await s.bench.waitFor("the archive was never asked for") { s.lists().contains { $0.archived } }
        await s.bench.waitFor("the archived rows never showed") { s.row("Sourdough timing") != nil }
        #expect(s.row("Weekly planning") == nil)
        #expect(s.bench.fields().isEmpty, "no search in the archive")
        let row = try #require(s.row("Sourdough timing"))
        #expect(Set(s.bench.actions(row).map(\.name)) == ["Unarchive", "Delete…"])
        s.bench.snapshot("archive")

        // A second click on an archived row does not rename it.
        let frame = try #require(s.bench.frame(row))
        await s.bench.click(at: CGPoint(x: frame.midX, y: frame.midY), count: 2)
        #expect(s.renameField == nil)
        #expect(s.world.convos.selectedID == "c-old")

        await s.bench.runAction("Unarchive", on: try #require(s.row("Sourdough timing")))
        await s.bench.waitFor("the unarchive never reached the server") { s.backend.count("ConversationsService/UnarchiveConversation") == 1 }
        #expect(s.backend.requests("ConversationsService/UnarchiveConversation", as: Psmith_V1_UnarchiveConversationRequest.self).first?.id == "c-old")
        await s.bench.waitFor("the unarchived row stayed in the archive") { s.row("Sourdough timing") == nil }

        await s.bench.runAction("Delete…", on: try #require(s.row("Trip to Lisbon")))
        await s.bench.waitForLabel("Delete “Trip to Lisbon”?")
        await s.bench.click("Delete")
        await s.bench.waitFor("the delete never reached the server") { s.backend.count("ConversationsService/DeleteConversation") == 1 }
        #expect(s.backend.requests("ConversationsService/DeleteConversation", as: Psmith_V1_DeleteConversationRequest.self).first?.id == "c-older")
        await s.bench.waitForLabel("Nothing archived")
        #expect(s.bench.has("Archived conversations show here."))

        await s.bench.click("Conversations")
        #expect(!s.box.on)
        await s.bench.waitFor("the list never came back") { s.row("Weekly planning") != nil }
    }

    @Test
    func withOnlyArchivedConversationsTheEmptyListOffersTheArchive() async throws {
        let s = try await mount(active: [], archived: [Self.conversation("c-old", "Sourdough timing"), Self.conversation("c-older", "Trip to Lisbon")])
        defer { s.close() }
        // The count needs the archive, which the empty list asks for.
        await s.bench.waitForLabel("No active conversations")
        #expect(s.bench.has("Start one with ⌘N."))
        s.bench.snapshot("only-archived")
        await s.bench.click("Archived, 2")
        #expect(s.box.on)
        await s.bench.waitFor("the archived rows never showed") { s.row("Sourdough timing") != nil }
    }

    @Test
    func anEmptyServerSaysThereAreNoConversationsYet() async throws {
        let s = try await mount(active: [])
        defer { s.close() }
        await s.bench.waitForLabel("No conversations yet")
        await s.bench.waitFor("the archive was never checked") { s.lists().contains { $0.archived } }
        #expect(s.bench.all("Archived").isEmpty, "the Archived row only draws with rows above it")
    }

    // MARK: Paging, failure, offline

    @Test
    func theNextPageLoadsWhenTheListReachesItsEnd() async throws {
        let many = (1...7).map { Self.conversation("c-\($0)", "Conversation number \($0)", minutesAgo: Double($0)) }
        let s = try await mount(active: many, page: 4)
        defer { s.close() }
        await s.bench.waitFor("the second page was never asked for") { s.lists().contains { $0.pageToken == "4" } }
        await s.bench.waitFor("the second page's rows never showed") { s.row("Conversation number 7") != nil }
        #expect(s.world.convos.conversations.count == 7)
        #expect(s.lists().allSatisfy { $0.pageSize == 4 })
        await s.bench.waitForNoLabel("Loading more")
    }

    @Test
    func aFailedLoadOffersTryAgainWhichLoads() async throws {
        let s = try await mount(load: false) { shelf, _ in
            shelf.backend.fail("ConversationsService/ListConversations", code: "unavailable", "the server is restarting")
        }
        defer { s.close() }
        await s.world.convos.refresh()
        await s.bench.waitForLabel("Couldn’t load")
        #expect(s.bench.has(containing: "the server is restarting"))
        s.bench.snapshot("load-failed")
        var held = Psmith_V1_ListConversationsResponse()
        held.conversations = Self.three()
        s.backend.stub("ConversationsService/ListConversations", held)
        await s.bench.click("Try Again")
        await s.bench.waitFor("Try Again did not load the list") { s.row("Weekly planning") != nil }
        #expect(!s.bench.has("Couldn’t load"))
    }

    @Test
    func offlineTheListSaysSoOverWhatItHasOrInPlaceOfNothing() async throws {
        var s = try await mount(connectivity: .offline)
        #expect(s.bench.has("Offline. Showing saved conversations."))
        #expect(s.row("Weekly planning") != nil)
        s.close()

        s = try await mount(active: [], connectivity: .offline, load: false)
        #expect(s.bench.has("Offline."))
        #expect(s.bench.has("Can’t reach the server"))
        #expect(s.bench.has("No saved conversations to show."))
        s.bench.snapshot("offline-empty")
        s.close()
    }

    @Test
    func aConversationWithALiveRunSaysReplying() async throws {
        let s = try await mount { _, world in
            world.app.streamHub.seedForPreview(StreamHub.ActiveStream(runID: "run-1", conversationID: "c-scroll", contextID: "ctx", purpose: .assistantResponse))
        }
        defer { s.close() }
        let row = try #require(s.row("Scroll architecture review"))
        #expect(MacE2E.name(row).contains("Replying"))
        #expect(!MacE2E.name(try #require(s.row("Weekly planning"))).contains("Replying"))
    }

    // MARK: The row on its own

    @Test
    func aRowStampsTodayWithATimeThisWeekWithADayAndOlderWithADate() async throws {
        let cal = Calendar.current
        let now = Date()
        let noon = cal.date(bySettingHour: 12, minute: 0, second: 0, of: now)!
        func conv(_ id: String, _ at: Date) -> PsmithConversation {
            PsmithConversation(id: id, profileID: "p", title: id, activeContextID: "c", ownerUserID: "u", createdAt: at, updatedAt: at, lastActivityAt: at)
        }
        let today = cal.startOfDay(for: now).addingTimeInterval(60)
        let threeDays = cal.date(byAdding: .day, value: -3, to: noon)!
        let old = cal.date(byAdding: .day, value: -40, to: noon)!
        let rows = VStack(spacing: 0) {
            SidebarRow(conversation: conv("today", today), profile: nil, isGenerating: false, isUnseen: true, order: .recentlyUsed)
            SidebarRow(conversation: conv("this week", threeDays), profile: SnapshotFixtures.profile(), isGenerating: false, isUnseen: false, order: .recentlyUsed, selected: true)
            SidebarRow(conversation: conv("older", old), profile: nil, isGenerating: false, isUnseen: false, order: .recentlyCreated, muted: true)
        }
        let bench = await BenchWorld().mount(rows.frame(width: MK.listWidth).frame(maxHeight: .infinity, alignment: .top), size: CGSize(width: MK.listWidth, height: 200))
        defer { bench.close() }
        let names = bench.elements().map(MacE2E.name)
        #expect(names.contains { $0.contains("Unread reply") && $0.contains("today") && $0.contains(today.formatted(date: .omitted, time: .shortened)) })
        #expect(names.contains { $0.contains("this week") && $0.contains(threeDays.formatted(.dateTime.weekday(.abbreviated))) && $0.contains("Default") })
        #expect(names.contains { $0.contains("older") && $0.contains(old.formatted(.dateTime.month(.abbreviated).day())) })
        #expect(Bench.isSelected(bench.elements().first { MacE2E.name($0).contains("this week") }))
    }

    // MARK: Price-change notes (ADR-0023)

    nonisolated static func priceChange(_ id: String, _ name: String) -> Psmith_V1_ModelPriceChange {
        var c = Psmith_V1_ModelPriceChange()
        c.id = id
        c.userModelProviderID = "prov-1"
        c.modelID = id
        c.displayName = name
        c.oldPricing.inputPerMillionTokens = 15
        c.oldPricing.outputPerMillionTokens = 75
        c.newPricing.inputPerMillionTokens = 12
        c.newPricing.outputPerMillionTokens = 60
        c.changedAt = Google_Protobuf_Timestamp(date: ConversationListTests.longAgo)
        return c
    }

    /// Serves `notes` and takes a dismissed one off the list, or refuses.
    private func serveNotes(_ shelf: Shelf, _ notes: [Psmith_V1_ModelPriceChange], refuse: Bool = false) {
        let open = Locked(notes)
        shelf.backend.on("ModelProvidersService/ListModelPriceChanges") { (_: Psmith_V1_ListModelPriceChangesRequest) in
            var out = Psmith_V1_ListModelPriceChangesResponse()
            out.changes = open.value
            return out
        }
        if refuse {
            shelf.backend.fail("ModelProvidersService/DismissModelPriceChange", code: "unavailable", "the server is down")
        } else {
            shelf.backend.on("ModelProvidersService/DismissModelPriceChange") { (req: Psmith_V1_DismissModelPriceChangeRequest) in
                open.value = open.value.filter { $0.id != req.id }
                return Psmith_V1_DismissModelPriceChangeResponse()
            }
        }
    }

    @Test
    func aPriceChangeShowsAsANoteAboveTheSearchField() async throws {
        let s = try await mount(prepare: { shelf, _ in
            self.serveNotes(shelf, [ConversationListTests.priceChange("m-1", "Claude Opus")])
        })
        defer { s.close() }
        await s.bench.waitFor("the note never showed") { s.bench.labels().contains { $0.contains("Claude Opus price changed") } }
        let labels = s.bench.labels().joined(separator: "\n")
        #expect(labels.contains("Input $15 → $12 per 1M tokens"))
        #expect(labels.contains("Output $75 → $60 per 1M tokens"))
        #expect(s.bench.control(containing: "Dismiss price change for Claude Opus") != nil)
        #expect(s.row("Weekly planning") != nil, "the note replaced the list")
        s.bench.snapshot("price-note")
    }

    @Test
    func dismissingANoteTakesItAwayAndTellsTheServer() async throws {
        let s = try await mount(prepare: { shelf, _ in
            self.serveNotes(shelf, [ConversationListTests.priceChange("m-1", "Claude Opus"), ConversationListTests.priceChange("m-2", "Gemini Pro")])
        })
        defer { s.close() }
        await s.bench.waitFor("the notes never showed") { s.bench.labels().contains { $0.contains("Gemini Pro price changed") } }
        await s.bench.click(try #require(s.bench.control(containing: "Dismiss price change for Claude Opus")))
        await s.bench.waitFor("the note stayed up") { !s.bench.labels().contains { $0.contains("Claude Opus price changed") } }
        await s.bench.waitFor("the server was never told") {
            s.shelf.backend.requests("ModelProvidersService/DismissModelPriceChange", as: Psmith_V1_DismissModelPriceChangeRequest.self).map(\.id) == ["m-1"]
        }
        #expect(s.bench.labels().contains { $0.contains("Gemini Pro price changed") }, "the other note went with it")
    }

    @Test
    func aDismissalTheServerRefusesPutsTheNoteBack() async throws {
        let s = try await mount(prepare: { shelf, _ in
            self.serveNotes(shelf, [ConversationListTests.priceChange("m-1", "Claude Opus")], refuse: true)
        })
        defer { s.close() }
        await s.bench.waitFor("the note never showed") { s.bench.labels().contains { $0.contains("Claude Opus price changed") } }
        await s.bench.click(try #require(s.bench.control(containing: "Dismiss price change for Claude Opus")))
        await s.bench.waitFor("the dismissal never reached the server") {
            !s.shelf.backend.requests("ModelProvidersService/DismissModelPriceChange", as: Psmith_V1_DismissModelPriceChangeRequest.self).isEmpty
        }
        await s.bench.waitFor("the note didn't come back") { s.bench.labels().contains { $0.contains("Claude Opus price changed") } }
        #expect(s.world.app.priceChanges.dismissError != nil)
    }

    @Test
    func withNoPriceChangesTheHeaderIsAsItWas() async throws {
        let s = try await mount()
        defer { s.close() }
        await s.bench.pump(0.4)
        #expect(!s.bench.labels().contains { $0.contains("price changed") })
    }
}
