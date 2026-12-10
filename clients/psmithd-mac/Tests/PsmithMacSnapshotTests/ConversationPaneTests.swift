import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

extension BenchWorld {
    /// On a fake server, with the server's reachability already decided.
    init(backend: FakeBackend, connectivity: ConnectivityMonitor.State) {
        let app = AppModel(host: backend.url, tokenStore: InMemoryTokenStore(), authState: AuthState(), connectivityState: connectivity)
        self.app = app
        // The list reads through a client with no on-disk cache: a failed
        // load must not be answered from what an earlier test left there.
        self.convos = ConversationsModel(client: PsmithClient(host: backend.url, tokenStore: InMemoryTokenStore(), authState: AuthState()))
        self.accounts = AccountManager()
        // The preference is read from this process's defaults at init, and
        // another test may be holding it on at that moment.
        if preferences.showTurnDetails { preferences.showTurnDetails = false }
    }
}

extension Bench {
    /// The reading pane's composer.
    func composer() -> ComposerNSTextView? { views(ComposerNSTextView.self).first }

    /// Types into the composer through its own text input, as keys do.
    func typeInComposer(_ text: String, sourceLocation: SourceLocation = #_sourceLocation) async {
        guard let view = composer() else {
            Issue.record("no composer on screen: \(labels())", sourceLocation: sourceLocation)
            return
        }
        window.makeFirstResponder(view)
        await pump(0.1)
        view.insertText(text, replacementRange: view.selectedRange())
        await pump(0.25)
    }
}

/// The reading pane (`ConversationBody`) on a fake server: the composer's
/// buttons, the banners and cards that take its place, the header, and the
/// flags a view model raises to open a page or the inspector.
@Suite(.serialized)
@MainActor
struct ConversationPaneTests {
    static let size = CGSize(width: 900, height: 700)

    @MainActor
    struct Pane {
        let fake: ConversationFake
        let model: ConversationViewModel
        let world: BenchWorld
        let bench: Bench
        func close() {
            bench.close()
            fake.stop()
            DraftStore.clear(conversationID: ConversationFake.conversationID)
        }

        var sends: [Psmith_V1_SendMessageRequest] {
            fake.backend.requests("ConversationsService/SendMessage", as: Psmith_V1_SendMessageRequest.self)
        }
    }

    /// A send gathers device facts; with the location fact on, that asks
    /// the system for permission. It is off unless someone turned it on.
    private func sendingIsQuiet() throws {
        try #require(!LocationFactPreference.enabled, "the location fact is on in this process's defaults; a send would ask for location")
    }

    private func mount(_ messages: [PsmithMessage] = ConversationFake.twoTurns(), tree: [PsmithMessage]? = nil,
                       connectivity: ConnectivityMonitor.State = .online, archived: Bool = false, size: CGSize = ConversationPaneTests.size,
                       titled: Bool = false, keyed: Bool = true,
                       prepare: (ConversationFake, ConversationViewModel, BenchWorld) -> Void = { _, _, _ in }) async throws -> Pane {
        let fake = try ConversationFake(messages: messages, tree: tree, archived: archived)
        let model = fake.model(messages: messages, tree: tree)
        let world = BenchWorld(backend: fake.backend, connectivity: connectivity)
        world.convos.profiles = [SnapshotFixtures.profile()]
        world.convos.conversations = [fake.conversation]
        prepare(fake, model, world)
        let bench = await world.mount(ConversationBody(model: model, liveConversation: fake.conversation), size: size, titled: titled, keyed: keyed, settle: 0.9)
        return Pane(fake: fake, model: model, world: world, bench: bench)
    }

    // MARK: Sending

    @Test
    func theSendButtonSendsWhatWasTypedAndStopCancelsTheRun() async throws {
        try sendingIsQuiet()
        let p = try await mount()
        defer { p.close() }
        #expect(!p.bench.isEnabled("Send"), "nothing typed, nothing to send")
        await p.bench.typeInComposer("echo amber")
        #expect(p.model.draft == "echo amber")
        #expect(DraftStore.load(conversationID: ConversationFake.conversationID) == "echo amber", "unsent text outlives the screen")
        #expect(p.bench.isEnabled("Send"))
        await p.bench.click("Send")
        await p.bench.waitFor("the send never reached the server") { p.sends.count == 1 }
        let sent = try #require(p.sends.first)
        #expect(sent.content == "echo amber")
        #expect(sent.conversationID == ConversationFake.conversationID)
        #expect(sent.providerID == ConversationFake.providerID)
        #expect(sent.modelID == ConversationFake.modelID)
        #expect(!sent.regenerate && !sent.hasParentMessageID)
        await p.bench.waitFor("the draft was not cleared") { p.model.draft.isEmpty && p.bench.composer()?.string == "" }
        #expect(DraftStore.load(conversationID: ConversationFake.conversationID) == nil)
        await p.bench.waitForLabel("echo amber")

        // The run is live: Stop takes Send's place.
        await p.bench.waitFor("Stop never showed") { p.bench.control("Stop") != nil }
        #expect(p.bench.control("Send") == nil)
        await p.bench.click("Stop")
        await p.bench.waitFor("the cancel never reached the server") { p.fake.backend.count("StreamsService/CancelStream") == 1 }
    }

    @Test
    func returnSendsAndASecondReturnDuringTheRunDoesNot() async throws {
        try sendingIsQuiet()
        let p = try await mount()
        defer { p.close() }
        await p.bench.typeInComposer("echo cobalt")
        await p.bench.returnKey()
        await p.bench.waitFor("Return did not send") { p.sends.count == 1 }
        #expect(p.sends.first?.content == "echo cobalt")
        await p.bench.waitFor("the stream never registered") { p.model.isStreaming }
        await p.bench.typeInComposer("typed while it streams")
        await p.bench.returnKey()
        await p.bench.pump(0.4)
        #expect(p.sends.count == 1, "one run at a time")
        #expect(p.model.draft == "typed while it streams", "what was typed stays in the composer")
    }

    @Test
    func withAQuestionLeftUnansweredTheButtonSendsItAgain() async throws {
        let messages = ConversationFake.twoTurns() + [ConversationFake.user("m5", parent: "m4", "And for the welcome reveal?")]
        let p = try await mount(messages)
        defer { p.close() }
        #expect(p.bench.control("Send") == nil)
        p.bench.snapshot("send-again")
        await p.bench.click("Send again")
        await p.bench.waitFor("nothing was sent") { p.sends.count == 1 }
        #expect(p.sends.first?.regenerate == true)
        #expect(p.sends.first?.parentMessageID == "m5")
        #expect(p.sends.first?.content.isEmpty == true)
    }

    @Test
    func typingBringsBackSendOverSendAgain() async throws {
        let messages = ConversationFake.twoTurns() + [ConversationFake.user("m5", parent: "m4", "And for the welcome reveal?")]
        let p = try await mount(messages)
        defer { p.close() }
        await p.bench.typeInComposer("a different question")
        await p.bench.waitFor("Send never came back") { p.bench.control("Send") != nil }
        #expect(p.bench.control("Send again") == nil)
    }

    @Test
    func aNamedSpeakersTurnOffersToContinueTheDiscussion() async throws {
        let council = SnapshotFixtures.councilMessages(contextID: ConversationFake.contextID)
        let p = try await mount(council)
        defer { p.close() }
        await p.bench.click("Continue the discussion")
        await p.bench.waitFor("nothing was sent") { p.sends.count == 1 }
        let sent = try #require(p.sends.first)
        #expect(sent.continueDiscussion)
        #expect(sent.parentMessageID == "msg-council-4", "from the last speaker's turn")
        #expect(!sent.hasModelID, "who speaks next is the server's choice, not the header's model")
    }

    @Test
    func offlineTheContinueChipIsOffAndTheBannerSaysMessagesWait() async throws {
        let council = SnapshotFixtures.councilMessages(contextID: ConversationFake.contextID)
        let p = try await mount(council, connectivity: .offline)
        defer { p.close() }
        #expect(p.bench.has("Server unreachable. Messages wait here and send when it’s back."))
        #expect(!p.bench.isEnabled("Continue the discussion"))
        p.bench.snapshot("offline")
    }

    @Test
    func aSendWhileOfflineIsQueuedAndShownNotSent() async throws {
        try sendingIsQuiet()
        let suite = "psmith-pane-tests-queue"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defaults.removePersistentDomain(forName: suite)
        defer { defaults.removePersistentDomain(forName: suite) }
        let fake = try ConversationFake(messages: ConversationFake.twoTurns())
        defer { fake.stop() }
        let world = BenchWorld(backend: fake.backend, connectivity: .offline)
        world.convos.profiles = [SnapshotFixtures.profile()]
        let queue = OutboundQueue(userDefaults: defaults, storageKey: "queue")
        let client = fake.client()
        let model = ConversationViewModel(conversation: fake.conversation, client: client, hub: StreamHub(subscriber: client.streams),
                                          outboundQueue: queue, connectivity: world.app.connectivity, onTerminal: {})
        model.messages = ConversationFake.twoTurns()
        model.selectedProviderID = ConversationFake.providerID
        model.selectedModelID = ConversationFake.modelID
        let bench = await world.mount(ConversationBody(model: model, liveConversation: fake.conversation), size: Self.size, settle: 0.9)
        defer {
            bench.close()
            DraftStore.clear(conversationID: ConversationFake.conversationID)
        }
        await bench.typeInComposer("send this when you can")
        await bench.click("Send")
        await bench.waitForLabel("Queued")
        #expect(bench.has("send this when you can"), "the queued message is drawn as the bubble it will become")
        #expect(queue.entries(forConversation: ConversationFake.conversationID).map(\.content) == ["send this when you can"])
        #expect(fake.backend.count("ConversationsService/SendMessage") == 0)
        #expect(model.draft.isEmpty)
        bench.snapshot("queued")
    }

    // MARK: Attachments waiting to go

    private static func png() -> Data {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 8, pixelsHigh: 8, bitsPerSample: 8, samplesPerPixel: 4,
                                   hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        NSColor(deviceRed: 0.85, green: 0.45, blue: 0.2, alpha: 1).setFill()
        NSRect(x: 0, y: 0, width: 8, height: 8).fill()
        NSGraphicsContext.restoreGraphicsState()
        return rep.representation(using: .png, properties: [:])!
    }

    @Test
    func waitingAttachmentsShowAboveTheComposerAndGoWithTheSend() async throws {
        try sendingIsQuiet()
        let p = try await mount { _, model, _ in
            model.pendingAttachments = [
                PendingAttachment(fileID: "f-img", mimeType: "image/png", originalFilename: "chart.png", previewData: Self.png(), width: 8, height: 8),
                PendingAttachment(fileID: "f-pdf", mimeType: "application/pdf", originalFilename: "report.pdf", previewData: Data(), width: 0, height: 0),
                PendingAttachment(fileID: "f-txt", mimeType: "text/plain", originalFilename: nil, previewData: Data(), width: 0, height: 0),
            ]
            model.attachmentUploadCount = 1
        }
        defer { p.close() }
        #expect(p.bench.has(containing: "report.pdf"))
        #expect(p.bench.has(containing: "PDF"))
        #expect(p.bench.has(containing: "PLAIN"), "an unnamed file is called File, by its subtype")
        #expect(p.bench.has("Uploading…"))
        #expect(!p.bench.isEnabled("Send"), "a message can't race its own upload")
        p.bench.snapshot("pending-attachments")

        p.model.attachmentUploadCount = 0
        await p.bench.waitFor("Send stayed off after the upload") { p.bench.isEnabled("Send") }
        #expect(!p.bench.has("Uploading…"))

        // Each chip's ✕ drops that file.
        let removes = p.bench.elements().filter { MacE2E.role($0) == "AXButton" && (MacE2E.ax($0, "accessibilityHelp") as? String) == "Remove attachment" }
        #expect(removes.count == 3)
        await p.bench.click(try #require(removes.last))
        #expect(p.model.pendingAttachments.map(\.fileID) == ["f-img", "f-pdf"])

        // An attachment-only message is a message.
        await p.bench.click("Send")
        await p.bench.waitFor("nothing was sent") { p.sends.count == 1 }
        #expect(p.sends.first?.attachmentFileIds == ["f-img", "f-pdf"])
        #expect(p.sends.first?.content.isEmpty == true)
        await p.bench.waitFor("the strip stayed after the send") { p.model.pendingAttachments.isEmpty && !p.bench.has(containing: "report.pdf") }
    }

    @Test
    func thePaperclipIsOffForAModelThatTakesNoFiles() async throws {
        var p = try await mount()
        #expect(p.bench.isEnabled("Attach files"), "Anthropic takes images and PDFs")
        #expect((p.bench.control("Attach files").flatMap { MacE2E.ax($0, "accessibilityHelp") } as? String) == "Attach files, or drop them on the conversation")
        p.close()

        // A provider type the table doesn't know takes nothing.
        p = try await mount { fake, _, _ in
            var providers = Psmith_V1_ListUserModelProvidersResponse()
            var local = Psmith_V1_UserModelProvider()
            local.id = ConversationFake.providerID
            local.label = "Local"
            local.type = "ollama"
            providers.providers = [local]
            fake.backend.stub("ModelProvidersService/ListUserModelProviders", providers)
        }
        await p.bench.waitFor("the paperclip stayed on") { !p.bench.isEnabled("Attach files") }
        #expect((p.bench.control("Attach files").flatMap { MacE2E.ax($0, "accessibilityHelp") } as? String) == "Attachments not supported by this model")
        p.close()
    }

    // MARK: Banners and cards

    @Test
    func aLoadErrorOverATranscriptIsABannerThatDismisses() async throws {
        let p = try await mount { _, model, _ in
            model.loadError = "Couldn’t load newer messages: the request timed out."
            model.compactError = "Claude Haiku 4.5 can’t fit 82,140 tokens."
        }
        defer { p.close() }
        #expect(p.bench.has("Couldn’t load newer messages: the request timed out."))
        #expect(p.bench.has("Compression failed: Claude Haiku 4.5 can’t fit 82,140 tokens."))
        #expect(p.bench.has(containing: "Because the settled message"), "the transcript stays under the banners")
        let dismiss = p.bench.elements().filter { MacE2E.role($0) == "AXButton" && (MacE2E.ax($0, "accessibilityHelp") as? String) == "Dismiss" }
        #expect(dismiss.count == 2)
        // Compression's banner is first.
        await p.bench.click(try #require(dismiss.first))
        #expect(p.model.compactError == nil)
        #expect(p.model.loadError != nil)
        await p.bench.waitFor("the banner stayed") { !p.bench.has(containing: "Compression failed") }
        let left = p.bench.elements().filter { MacE2E.role($0) == "AXButton" && (MacE2E.ax($0, "accessibilityHelp") as? String) == "Dismiss" }
        await p.bench.click(try #require(left.first))
        #expect(p.model.loadError == nil)
    }

    @Test
    func aConversationThatNeverLoadedShowsTheErrorInPlaceOfTheTranscript() async throws {
        let p = try await mount([]) { _, model, _ in model.loadError = "The server refused the connection." }
        defer { p.close() }
        #expect(p.bench.has("Couldn’t load this conversation"))
        #expect(p.bench.has("The server refused the connection."))
        #expect(p.bench.elements().filter { (MacE2E.ax($0, "accessibilityHelp") as? String) == "Dismiss" }.isEmpty,
                "nothing to go back to, so no banner to dismiss")
        p.bench.snapshot("load-failed")
    }

    @Test
    func anArchivedConversationTradesTheComposerForUnarchive() async throws {
        let p = try await mount(archived: true)
        defer { p.close() }
        #expect(p.bench.composer() == nil, "the server refuses writes, so there is nowhere to type")
        #expect(p.bench.has("Archived"))
        p.bench.snapshot("archived")
        await p.bench.click("Unarchive")
        await p.bench.waitFor("the unarchive never reached the server") { p.fake.backend.count("ConversationsService/UnarchiveConversation") == 1 }
        let sent = try #require(p.fake.backend.requests("ConversationsService/UnarchiveConversation", as: Psmith_V1_UnarchiveConversationRequest.self).first)
        #expect(sent.id == ConversationFake.conversationID)
    }

    @Test
    func aSummaryWithNoTextYetSaysItIsSummarizing() async throws {
        let fake = try ConversationFake(messages: ConversationFake.twoTurns())
        defer { fake.stop() }
        let world = BenchWorld(backend: fake.backend, connectivity: .online)
        world.convos.profiles = [SnapshotFixtures.profile()]
        let model = SnapshotStubs.makeConversationViewModel(conversation: fake.conversation, client: fake.client(),
                                                            messages: ConversationFake.twoTurns(), isCompacting: true)
        let bench = await world.mount(ConversationBody(model: model, liveConversation: fake.conversation), size: Self.size, settle: 0.9)
        defer { bench.close() }
        #expect(bench.has("COMPACTING"))
        #expect(bench.has("Summarizing the conversation…"))
        #expect(bench.composer()?.isEditable == false, "the composer waits for the summary")
        #expect(!bench.isEnabled("Send"))
    }

    @Test
    func aMessageInFlightIsDrawnAsItsBubble() async throws {
        let p = try await mount { _, model, _ in model.pendingUserText = "On its way to the server." }
        defer { p.close() }
        #expect(p.bench.has("On its way to the server."))
        #expect(!p.bench.has("Queued"))
    }

    // MARK: Header

    @Test
    func theHeaderOpensTheInspectorAndTheContextChipOpensItOnContext() async throws {
        let p = try await mount()
        defer { p.close() }
        #expect(p.bench.has("Scroll architecture review, Default"), "title, with the profile under it")
        #expect(p.bench.control("Plugins") == nil)
        await p.bench.click("Show the inspector (⌥⌘I)")
        #expect(p.world.navigator.inspectorShown)
        await p.bench.waitFor("the inspector never showed") { p.bench.control("Plugins") != nil }

        // ⌥⌘I is the same switch.
        await p.bench.key(34, "i", modifiers: [.command, .option])
        #expect(!p.world.navigator.inspectorShown)
        await p.bench.waitFor("the inspector stayed") { p.bench.control("Plugins") == nil }

        p.world.navigator.inspectorTab = .plugins
        await p.bench.click(try #require(p.bench.control(containing: "Context 82k")))
        #expect(p.world.navigator.inspectorShown)
        #expect(p.world.navigator.inspectorTab == .context)
        await p.bench.waitForLabel("Context size")
    }

    @Test
    func withTheListHiddenTheHeaderCarriesItsShowAndNewButtons() async throws {
        let p = try await mount { _, _, world in world.navigator.listShown = false }
        defer { p.close() }
        await p.bench.click("New conversation (⌘N)")
        #expect(p.world.navigator.draft != nil)
        #expect(p.world.navigator.mode == .chats)
        await p.bench.click("Show the conversation list (⌃⌘S)")
        #expect(p.world.navigator.listShown)
        await p.bench.waitFor("the header kept the list's buttons") { p.bench.control("New conversation (⌘N)") == nil }
    }

    @Test
    func theSubtitleNamesTheActiveContextOnceThereIsMoreThanOne() async throws {
        let p = try await mount { fake, model, _ in
            fake.state.value.contexts = [ConversationFake.context("pane-ctx-1", title: "Initial discussion"),
                                         ConversationFake.context(ConversationFake.contextID, title: "After first compaction")]
            model.activeContext = SnapshotFixtures.context(id: ConversationFake.contextID, conversationID: ConversationFake.conversationID,
                                                           title: "After first compaction")
        }
        defer { p.close() }
        await p.bench.waitForLabel("Scroll architecture review, Default · After first compaction")
    }

    // MARK: What a view model asks the pane to open

    @Test
    func theModelsFlagsOpenAPageOrTheInspectorAndReset() async throws {
        let p = try await mount()
        defer { p.close() }
        p.model.showingModelPicker = true
        await p.bench.waitFor("the model page never opened") { p.world.navigator.page == .models }
        #expect(!p.model.showingModelPicker, "the flag is a one-shot")
        await p.bench.waitForLabel("Model for this conversation")

        p.model.showingSettingsView = true
        await p.bench.waitFor("the inspector never opened on Settings") { p.world.navigator.inspectorShown && p.world.navigator.inspectorTab == .settings }
        #expect(!p.model.showingSettingsView)

        p.model.showingContextList = true
        await p.bench.waitFor("the inspector never moved to Context") { p.world.navigator.inspectorTab == .context }
        #expect(!p.model.showingContextList)

        // The Compress card takes the composer's place, which a page covers.
        p.model.showingCompactView = true
        await p.bench.waitFor("the page stayed over the card") { p.world.navigator.page == nil }
        #expect(p.bench.composer() == nil)
    }

    @Test
    func aGiantReplyOpensInFullAsAPage() async throws {
        let body = SnapshotFixtures.longMarkdown(sections: 60)
        #expect(body.count > MarkdownBudget.inlineLimit)
        let messages = [ConversationFake.user("m1", "Write it all up."), ConversationFake.reply("m2", parent: "m1", body)]
        let p = try await mount(messages, size: CGSize(width: 900, height: 900))
        defer { p.close() }
        let label = "Show full text (\(ByteCountFormatter.string(fromByteCount: Int64(body.utf8.count), countStyle: .file)))"
        await p.bench.press(label)
        #expect(p.world.navigator.page == .fullText(title: "Full text", markdown: body))
    }

    @Test
    func aChangedCostLevelAsksTheServerForTheForecastAgain() async throws {
        let p = try await mount()
        defer { p.close() }
        let before = p.fake.backend.count("ConversationsService/GetCostForecast")
        NotificationCenter.default.post(name: .costThresholdChanged, object: nil)
        await p.bench.waitFor("no new forecast was asked for") { p.fake.backend.count("ConversationsService/GetCostForecast") == before + 1 }
        let asked = try #require(p.fake.backend.requests("ConversationsService/GetCostForecast", as: Psmith_V1_GetCostForecastRequest.self).last)
        #expect(asked.conversationID == ConversationFake.conversationID)
    }

    /// The pane as HomeView hosts it: one view, whichever conversation is selected.
    private struct Switching: View {
        let model: ConversationViewModel
        @Bindable var box: SharedRowViewTests.Box
        let first: PsmithConversation
        let second: PsmithConversation
        var body: some View { ConversationBody(model: model, liveConversation: box.on ? second : first) }
    }

    @Test
    func movingToAnotherConversationClosesThePageAndEndsASelection() async throws {
        let fake = try ConversationFake(messages: ConversationFake.twoTurns())
        defer { fake.stop() }
        let world = BenchWorld(backend: fake.backend, connectivity: .online)
        let model = fake.model(messages: ConversationFake.twoTurns())
        let box = SharedRowViewTests.Box()
        let other = SnapshotFixtures.conversation(id: "pane-other", title: "Another conversation")
        let bench = await world.mount(Switching(model: model, box: box, first: fake.conversation, second: other), size: Self.size, settle: 0.9)
        defer { bench.close() }
        world.navigator.page = .callSettings
        await bench.pump(0.3)
        model.selectingTextMessageID = "m2"
        box.on = true
        await bench.waitFor("the page stayed open") { world.navigator.page == nil }
        #expect(model.selectingTextMessageID == nil)
        await bench.waitForLabel(containing: "Another conversation")
    }

    // MARK: Jump to latest

    @Test
    func scrolledFarUpAButtonJumpsBackToTheNewestMessage() async throws {
        var messages: [PsmithMessage] = []
        var parent: String?
        for i in 1...24 {
            let u = ConversationFake.user("u\(i)", parent: parent, "Question \(i)?")
            let a = ConversationFake.reply("a\(i)", parent: u.id, "Answer \(i). " + String(repeating: "The eager stack makes every offset exact. ", count: 6))
            messages += [u, a]
            parent = a.id
        }
        let p = try await mount(messages, titled: true, keyed: false)
        defer { p.close() }
        let scroll = try #require(p.bench.views(NSScrollView.self).max { ($0.documentView?.frame.height ?? 0) < ($1.documentView?.frame.height ?? 0) })
        func fromBottom() -> CGFloat {
            (scroll.documentView?.frame.height ?? 0) + scroll.contentInsets.bottom - scroll.contentView.bounds.height - scroll.contentView.bounds.origin.y
        }
        #expect(fromBottom() < 2, "entry is at the newest message")
        func jump() -> NSObject? {
            p.bench.elements().first { MacE2E.role($0) == "AXButton" && (MacE2E.ax($0, "accessibilityHelp") as? String) == "Jump to the latest message" }
        }
        #expect(jump() == nil)
        await p.bench.scroll(scroll, dy: 1_200)
        #expect(fromBottom() > 240)
        await p.bench.waitFor("no jump button after scrolling up") { jump() != nil }
        await p.bench.press(try #require(jump()))
        await p.bench.waitFor("the jump did not reach the bottom") { fromBottom() < 2 }
        await p.bench.waitFor("the button stayed at the bottom") { jump() == nil }
    }

    // MARK: The header's model menu

    private func menuItems(_ model: ConversationViewModel, showAll: @escaping () -> Void = {}) async -> [NSMenuItem] {
        let menu = NSHostingMenu(rootView: ModelMenuItems(model: model, showAllModels: showAll))
        menu.update()
        try? await Task.sleep(for: .milliseconds(300))
        return menu.items
    }

    private func run(_ item: NSMenuItem) {
        if let action = item.action { NSApp.sendAction(action, to: item.target, from: item) }
    }

    @Test
    func pickingAModelInTheMenuPinsItOnTheConversation() async throws {
        let fake = try ConversationFake(messages: ConversationFake.twoTurns())
        defer { fake.stop() }
        fake.backend.on("ConversationsService/UpdateConversation") { (req: Psmith_V1_UpdateConversationRequest) in
            var out = Psmith_V1_UpdateConversationResponse()
            out.conversation = fake.state.value.conversation
            out.conversation.settings = req.settings
            return out
        }
        let model = fake.model(messages: ConversationFake.twoTurns())
        model.availableModels = [SnapshotFixtures.userModel(),
                                 SnapshotFixtures.userModel(modelID: "claude-haiku-4-5", displayName: "Claude Haiku 4.5", favorite: false)]
        var showedAll = 0
        let items = await menuItems(model) { showedAll += 1 }
        #expect(items.contains { $0.title == "Favorites" || $0.title == "Claude Opus 4.7" })
        let haiku = try #require(items.first { $0.title == "Claude Haiku 4.5" })
        #expect(haiku.state == .off)
        run(haiku)
        let end = Date().addingTimeInterval(4)
        while fake.backend.count("ConversationsService/UpdateConversation") == 0 && Date() < end {
            try? await Task.sleep(for: .milliseconds(50))
        }
        let sent = try #require(fake.backend.requests("ConversationsService/UpdateConversation", as: Psmith_V1_UpdateConversationRequest.self).first)
        #expect(sent.id == ConversationFake.conversationID)
        #expect(sent.settings.defaultModelID == "claude-haiku-4-5")
        #expect(sent.settings.defaultProviderID == ConversationFake.providerID)
        #expect(model.selectedModelID == "claude-haiku-4-5")

        run(try #require(items.last))
        #expect(showedAll == 1, "All Models… leads to the page")
    }

    @Test
    func aHarnessConversationsMenuSaysWhyItsModelsAreNarrowed() async throws {
        let harness = PsmithHarnessBinding(providerID: "provider-codex", providerLabel: "Codex", driverType: "codex")
        let conv = PsmithConversation(id: "pane-harness", profileID: "profile-default", title: "Harness chat", activeContextID: "c",
                                      ownerUserID: "u", createdAt: SnapshotFixtures.referenceDate, updatedAt: SnapshotFixtures.referenceDate,
                                      harness: harness)
        let model = SnapshotStubs.makeConversationViewModel(conversation: conv)
        let notice = try #require(model.harnessNotice)
        let items = await menuItems(model)
        #expect(items.first?.title == notice)
        #expect(items.dropFirst().first?.title == "Current: Claude Opus 4.7")

        // And its paperclip says the provider can't take files.
        let world = BenchWorld()
        let bench = await world.mount(ConversationBody(model: model, liveConversation: conv), size: Self.size)
        defer { bench.close() }
        #expect(!bench.isEnabled("Attach files"))
        #expect((bench.control("Attach files").flatMap { MacE2E.ax($0, "accessibilityHelp") } as? String) == "Codex cannot receive attachments")
    }

    @Test
    func aModelNotInTheCatalogStillNamesItselfInTheMenu() async throws {
        let model = SnapshotStubs.makeConversationViewModel(selectedModelID: "retired-model")
        let items = await menuItems(model)
        #expect(items.first?.title == "Current: retired-model")
        let none = SnapshotStubs.makeConversationViewModel(selectedProviderID: nil, selectedModelID: nil)
        #expect(await menuItems(none).first?.title.hasPrefix("Current:") == false)
    }

    // MARK: Usage card

    @Test
    func theUsageCardSplitsModelTokensCacheAndCost() async throws {
        let usage = PsmithMessageUsage(inputTokens: 1_000, outputTokens: 462, cacheReadTokens: 9_000, cacheWriteTokens: 220, reasoningTokens: 64,
                                       inputCostUsd: 0.0192, outputCostUsd: 0.0347, cacheReadCostUsd: 0.0015, cacheWriteCostUsd: 0.0041,
                                       toolCostUsd: 0.002, totalCostUsd: 0.0615, explicitCacheAttached: true)
        let message = ConversationFake.reply("m2", parent: "m1", "A reply.", usage: usage)
        let model = SnapshotStubs.makeConversationViewModel(messages: [message])
        let world = BenchWorld()
        var bench = await world.mount(MessageUsageDetails(message: message, model: model).padding(16).frame(maxHeight: .infinity, alignment: .top), size: CGSize(width: 700, height: 200))
        for label in ["Model", "Tokens", "Cache", "Cost", "Anthropic", "Reasoning", "64", "Cache write", "220", "Tools", "Total"] {
            #expect(bench.has(label), "\(label)")
        }
        #expect(bench.has("90%"), "cached tokens reported apart from input: 9,000 of 10,000")
        #expect(bench.has("Explicit"))
        // 9,000 cached tokens at the fixture's input price, at Anthropic's 90% discount.
        let price = try #require(SnapshotFixtures.userModel().pricing?.inputPerMillion)
        let saved = (9_000.0 * price / 1_000_000 * 0.9).formatted(.currency(code: "USD").precision(.fractionLength(4)))
        #expect(bench.has("Saved"))
        #expect(bench.has(saved))
        bench.snapshot("usage-card")
        bench.close()

        // Explicit caching asked for and not attached; nothing read.
        let missed = ConversationFake.reply("m3", parent: "m1", "A reply.",
                                            usage: PsmithMessageUsage(inputTokens: 1_000, outputTokens: 10, explicitCacheAttached: false), modelID: "unlisted")
        bench = await world.mount(MessageUsageDetails(message: missed, model: model).padding(16), size: CGSize(width: 700, height: 200))
        #expect(bench.has("Not attached"))
        #expect(!bench.has("Hit"))
        #expect(!bench.has("Saved"))
        #expect(bench.has("unlisted"), "a model the catalog doesn't know shows its id")
        #expect(!bench.has("Cost"), "no prices reported, no cost column")
        bench.close()

        // A provider that caches on its own.
        let implicit = PsmithMessage(id: "m4", contextID: ConversationFake.contextID, role: .assistant, content: "x", modelID: "gpt",
                                     usage: PsmithMessageUsage(inputTokens: 10_000, cacheReadTokens: 5_000))
        bench = await world.mount(MessageUsageDetails(message: implicit, model: model).padding(16), size: CGSize(width: 700, height: 200))
        #expect(bench.has("Implicit"))
        #expect(bench.has("50%"))
        #expect(!bench.has("Saved"), "no price for this model, so no saving to state")
        bench.close()
    }

    @Test
    func theDropOverlaySaysWhatTheModelTakes() async {
        let bench = await BenchWorld().mount(DropOverlay(detail: "Images and PDFs, for Claude Opus 4.7"), size: CGSize(width: 520, height: 300))
        defer { bench.close() }
        #expect(bench.has("Drop to attach"))
        #expect(bench.has("Images and PDFs, for Claude Opus 4.7"))
        bench.snapshot("drop-overlay")
    }
}

/// The outer conversation screen (`ConversationView`): it builds its own
/// view model and loads it from the server.
@Suite(.serialized)
@MainActor
struct ConversationScreenTests {
    @MainActor
    final class Built {
        var models: [ConversationViewModel] = []
        var created: [PsmithConversation] = []
        var shown = true
    }

    private struct Host: View {
        let conversation: PsmithConversation?
        let built: Built
        @State private var tick = 0
        var body: some View {
            Group {
                if let conversation {
                    ConversationView(conversation: conversation)
                } else {
                    ConversationView(newConversation: UUID(uuidString: "00000000-0000-0000-0000-00000000D0D0")!) { built.created.append($0) }
                }
            }
            .environment(\.onConversationModel) { built.models.append($0) }
        }
    }

    @Observable
    @MainActor
    final class Gate { var open = true }

    private struct Gated: View {
        let gate: Gate
        let conversation: PsmithConversation
        var body: some View {
            if gate.open { ConversationView(conversation: conversation) } else { Text("Nothing selected") }
        }
    }

    @Test
    func openingAConversationLoadsItFromTheServerAndMarksItViewed() async throws {
        let fake = try ConversationFake(messages: ConversationFake.twoTurns(), title: "Screen load test")
        defer { fake.stop() }
        let world = BenchWorld(backend: fake.backend, connectivity: .online)
        world.convos.profiles = [SnapshotFixtures.profile()]
        let built = Built()
        let bench = await world.mount(Host(conversation: fake.conversation, built: built), size: ConversationPaneTests.size)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Because the settled message")
        let model = try #require(built.models.last)
        #expect(model.messages.map(\.id) == ["m1", "m2", "m3", "m4"])
        #expect(fake.backend.requests("ConversationsService/GetConversation", as: Psmith_V1_GetConversationRequest.self).first?.id == ConversationFake.conversationID)
        #expect(fake.backend.requests("ConversationsService/ListMessages", as: Psmith_V1_ListMessagesRequest.self).contains { $0.contextID == ConversationFake.contextID && !$0.fullTree })
        #expect(world.app.streamHub.viewingConversationIDs.contains(ConversationFake.conversationID), "on screen, so no unread dot for it")
        #expect(model.localTitleProfilesByID.keys.sorted() == ["profile-default"])
        await bench.waitFor("the token count never loaded") { bench.has(containing: "Context 82k") }
    }

    @Test
    func leavingAConversationStopsMarkingItViewed() async throws {
        let fake = try ConversationFake(messages: ConversationFake.twoTurns())
        defer { fake.stop() }
        let world = BenchWorld(backend: fake.backend, connectivity: .online)
        let gate = Gate()
        let bench = await world.mount(Gated(gate: gate, conversation: fake.conversation), size: ConversationPaneTests.size)
        defer { bench.close() }
        await bench.waitFor("never marked viewing") { world.app.streamHub.viewingConversationIDs.contains(ConversationFake.conversationID) }
        gate.open = false
        await bench.waitForLabel("Nothing selected")
        await bench.waitFor("still marked viewing after leaving") { !world.app.streamHub.viewingConversationIDs.contains(ConversationFake.conversationID) }
    }

    @Test
    func comingBackOnlineReloadsTheConversation() async throws {
        let fake = try ConversationFake(messages: ConversationFake.twoTurns())
        defer { fake.stop() }
        let world = BenchWorld(backend: fake.backend, connectivity: .offline)
        let built = Built()
        let bench = await world.mount(Host(conversation: fake.conversation, built: built), size: ConversationPaneTests.size)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Because the settled message")
        #expect(bench.has(containing: "Server unreachable"))
        // Another client moved the conversation on while this one was offline.
        var s = fake.state.value
        s.chain.append(ConversationFake.proto(ConversationFake.user("m5", parent: "m4", "Sent from the phone.")))
        s.tree = s.chain
        fake.state.value = s
        let loads = fake.backend.count("ConversationsService/GetConversation")
        // The monitor's own probe finds the fake server answering.
        world.app.connectivity.probeNow()
        await bench.waitFor("never came online") { world.app.connectivity.state == .online }
        await bench.waitFor("no reload after reconnecting") { fake.backend.count("ConversationsService/GetConversation") > loads }
        await bench.waitForLabel("Sent from the phone.")
        #expect(!bench.has(containing: "Server unreachable"))
    }

    // MARK: A new conversation

    nonisolated private static func profileProto(_ id: String, _ name: String, system: String = "You teach fractions, in character.") -> Psmith_V1_Profile {
        var p = Psmith_V1_Profile()
        p.id = id
        p.name = name
        p.systemMessage = system
        p.defaultSettings.defaultProviderID = ConversationFake.providerID
        p.defaultSettings.defaultModelID = ConversationFake.modelID
        return p
    }

    private func draftWorld(_ fake: ConversationFake, profiles: [PsmithProfile]) -> BenchWorld {
        fake.backend.on("ProfilesService/GetProfile") { (req: Psmith_V1_GetProfileRequest) in
            var out = Psmith_V1_GetProfileResponse()
            out.profile = Self.profileProto(req.id, req.id == "p-pirate" ? "Pirate Tutor" : "Demo Assistant")
            if req.resolve { out.resolved = out.profile }
            return out
        }
        fake.backend.on("ConversationsService/CreateConversation") { (req: Psmith_V1_CreateConversationRequest) in
            var out = Psmith_V1_CreateConversationResponse()
            var s = fake.state.value
            s.conversation.profileID = req.profileID
            fake.state.value = s
            out.conversation = s.conversation
            out.initialContext = s.contexts[0]
            return out
        }
        let world = BenchWorld(backend: fake.backend, connectivity: .online)
        world.convos.profiles = profiles
        return world
    }

    @Test
    func aNewConversationStartsOnTheDefaultProfileAndExistsOnlyAfterTheFirstSend() async throws {
        try #require(!LocationFactPreference.enabled)
        let fake = try ConversationFake(messages: [], pinsModel: false)
        defer {
            fake.stop()
            DraftStore.clear(conversationID: ConversationFake.conversationID)
        }
        let profiles = [SnapshotFixtures.profile(id: "p-demo", name: "Demo Assistant", description: "A general helper.", isDefault: true),
                        SnapshotFixtures.profile(id: "p-pirate", name: "Pirate Tutor", description: "", favorite: true),
                        SnapshotFixtures.profile(id: "p-plain", name: "Plain", description: "Nothing special.", favorite: false),
                        SnapshotFixtures.parentOnlyProfile()]
        let world = draftWorld(fake, profiles: profiles)
        let built = Built()
        let bench = await world.mount(Host(conversation: nil, built: built), size: ConversationPaneTests.size, settle: 1.0)
        defer { bench.close() }
        await bench.waitForLabel("Who are you talking to?")
        let model = try #require(built.models.last)
        await bench.waitFor("the default profile was not chosen") { model.draftProfile?.id == "p-demo" && model.selectedModelID == ConversationFake.modelID }
        #expect(fake.backend.requests("ProfilesService/GetProfile", as: Psmith_V1_GetProfileRequest.self).contains { $0.id == "p-demo" && $0.resolve })
        #expect(bench.has("New Conversation, Demo Assistant"))
        #expect(bench.control("Show the inspector (⌥⌘I)") == nil, "nothing to inspect before it exists")
        #expect(fake.backend.count("ConversationsService/CreateConversation") == 0, "nothing is written until a send")
        // The default leads, then the favourite, then the rest by name; a parent-only profile is not on offer.
        let cards = bench.elements().filter { MacE2E.role($0) == "AXButton" }.map(MacE2E.name).filter { $0.contains("Demo Assistant") || $0.contains("Pirate Tutor") || $0.contains("Plain") }
        #expect(cards.count == 3)
        #expect(cards.first?.contains("Demo Assistant") == true && cards.first?.contains("Default") == true)
        #expect(cards.dropFirst().first?.contains("Pirate Tutor") == true)
        #expect(cards.dropFirst().first?.contains("No description.") == true)
        bench.snapshot("draft-start")

        // Another profile's card switches to it.
        await bench.click(try #require(bench.control(containing: "Pirate Tutor")))
        await bench.waitFor("the pick did not take") { model.draftProfile?.id == "p-pirate" }
        await bench.waitFor("the header kept the old profile") { bench.has("New Conversation, Pirate Tutor") }
        #expect(fake.backend.requests("ProfilesService/GetProfile", as: Psmith_V1_GetProfileRequest.self).contains { $0.id == "p-pirate" })
        // Clicking the chosen card again asks for nothing.
        let asks = fake.backend.count("ProfilesService/GetProfile")
        await bench.click(try #require(bench.control(containing: "Pirate Tutor")))
        await bench.pump(0.3)
        #expect(fake.backend.count("ProfilesService/GetProfile") == asks)

        await bench.typeInComposer("Ahoy, what is a half?")
        await bench.click("Send")
        await bench.waitFor("the conversation was never created") { fake.backend.count("ConversationsService/CreateConversation") == 1 }
        let create = try #require(fake.backend.requests("ConversationsService/CreateConversation", as: Psmith_V1_CreateConversationRequest.self).first)
        #expect(create.profileID == "p-pirate")
        #expect(!create.hasSettings, "an inferred default model is not pinned on the conversation")
        await bench.waitFor("the first message was never sent") { fake.backend.count("ConversationsService/SendMessage") == 1 }
        let sent = try #require(fake.backend.requests("ConversationsService/SendMessage", as: Psmith_V1_SendMessageRequest.self).first)
        #expect(sent.conversationID == ConversationFake.conversationID)
        #expect(sent.content == "Ahoy, what is a half?")
        #expect(built.created.map(\.id) == [ConversationFake.conversationID], "the window is told, so the same screen carries on")
        #expect(world.convos.selectedID == ConversationFake.conversationID)
        #expect(world.convos.conversations.first?.id == ConversationFake.conversationID, "and the list gains its row")
        await bench.waitFor("never marked viewing") { world.app.streamHub.viewingConversationIDs.contains(ConversationFake.conversationID) }
        await bench.waitForLabel("Ahoy, what is a half?")
        #expect(!bench.has("Who are you talking to?"))
    }

    @Test
    func withNoDefaultProfileTheComposerWaitsForAChoiceAndNewProfileLeadsToSettings() async throws {
        let fake = try ConversationFake(messages: [], pinsModel: false)
        defer { fake.stop() }
        let world = draftWorld(fake, profiles: [SnapshotFixtures.profile(id: "p-pirate", name: "Pirate Tutor", favorite: false)])
        let built = Built()
        let bench = await world.mount(Host(conversation: nil, built: built), size: ConversationPaneTests.size, settle: 1.0)
        defer { bench.close() }
        await bench.waitForLabel("Who are you talking to?")
        let model = try #require(built.models.last)
        #expect(model.draftProfile == nil)
        #expect(bench.has("New Conversation"))
        #expect(bench.composer()?.isEditable == false)
        #expect(!bench.isEnabled("Send"))
        await bench.waitFor("the catalog was not loaded for the picker") { fake.backend.count("ModelProvidersService/ListUserModelProviders") >= 1 }

        world.navigator.settingsCategory = .general
        await bench.click(try #require(bench.control(containing: "New Profile")))
        #expect(world.navigator.settingsCategory == .profiles)

        await bench.click(try #require(bench.control(containing: "Pirate Tutor")))
        await bench.waitFor("the pick did not take") { model.draftProfile?.id == "p-pirate" }
        await bench.waitFor("the composer stayed off") { bench.composer()?.isEditable == true }
    }
}
