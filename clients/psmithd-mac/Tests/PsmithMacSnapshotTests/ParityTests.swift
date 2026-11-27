import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI
import SnapshotHarness

/// The behaviours on the "Proposed 25 Nov: parity with iOS" boards, driven
/// with real mouse and key events in an offscreen window. Controls are
/// found through the accessibility tree and then clicked where they are,
/// so a test doesn't carry a layout's arithmetic.
@Suite(.serialized)
@MainActor
struct ParityTests {
    // MARK: Rig

    private func mount(setup: (inout BoardProbe.Scene) -> Void = { _ in }) async -> BoardProbe.Scene {
        MacE2E.enableAccessibility()
        var s = BoardProbe.scene(size: CGSize(width: 1280, height: 800))
        setup(&s)
        s.rig.mount(BoardProbe.Window(convos: s.convos, model: s.model)
            .environment(\.thinkingClock, Self.thinkingStart.addingTimeInterval(3.2)))
        await pump(0.3)
        AppDelegate.configure(s.rig.window)
        await pump(1)
        return s
    }

    /// A view on its own in an offscreen window, with the app's environment.
    private func host<V: View>(_ view: V, size: CGSize, keyed: Bool = true) async -> NSWindow {
        MacE2E.enableAccessibility()
        let env = SnapshotEnvironment.standard()
        let root = PsmithMacEnvironment(app: env.app, convos: env.convos, navigator: env.navigator, windowState: env.windowState) {
            view.frame(width: size.width, height: size.height, alignment: .top).background(SK.window)
        }
        let window = (keyed ? KeyedWindow.self : NSWindow.self).init(contentRect: NSRect(origin: .zero, size: size), styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: .darkAqua)
        window.contentView = NSHostingView(rootView: root)
        window.setFrameOrigin(NSPoint(x: -10_000, y: -10_000))
        window.orderFront(nil)
        await pump(0.6)
        return window
    }

    private func pump(_ seconds: Double) async {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end {
            Self.spin()
            await Task.yield()
        }
    }

    nonisolated private static func spin() {
        RunLoop.main.run(until: Date().addingTimeInterval(0.02))
    }

    private func mouse(_ window: NSWindow, _ type: NSEvent.EventType, _ p: CGPoint, count: Int = 1) {
        window.sendEvent(NSEvent.mouseEvent(
            with: type, location: NSPoint(x: p.x, y: window.contentView!.bounds.height - p.y), modifierFlags: [],
            timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber, context: nil,
            eventNumber: 0, clickCount: count, pressure: type == .leftMouseUp ? 0 : 1)!)
    }

    /// A click at a point given from the window's top-left.
    private func click(_ window: NSWindow, _ p: CGPoint, count: Int = 1) async {
        for n in 1...count {
            mouse(window, .leftMouseDown, p, count: n)
            await pump(0.03)
            mouse(window, .leftMouseUp, p, count: n)
            await pump(0.03)
        }
        await pump(0.4)
    }

    private func drag(_ window: NSWindow, from a: CGPoint, to b: CGPoint) async {
        mouse(window, .leftMouseDown, a)
        await pump(0.05)
        for step in 1...10 {
            let t = CGFloat(step) / 10
            mouse(window, .leftMouseDragged, CGPoint(x: a.x + (b.x - a.x) * t, y: a.y + (b.y - a.y) * t))
            await pump(0.04)
        }
        mouse(window, .leftMouseUp, b)
        await pump(0.5)
    }

    private func key(_ window: NSWindow, _ code: UInt16, _ chars: String, modifiers: NSEvent.ModifierFlags = []) async {
        let e = NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: modifiers,
                                 timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                                 context: nil, characters: chars, charactersIgnoringModifiers: chars, isARepeat: false, keyCode: code)!
        // A shortcut goes through the window's key equivalents, as NSApp
        // sends it to its key window, which in a test is another window.
        if modifiers.contains(.command) {
            _ = window.performKeyEquivalent(with: e)
        } else {
            window.sendEvent(e)
        }
        await pump(0.4)
    }

    // MARK: Accessibility

    private func elements(_ window: NSWindow) -> [NSObject] {
        guard let root = window.contentView else { return [] }
        var out: [NSObject] = []
        var seen = Set<ObjectIdentifier>()
        func walk(_ node: NSObject, _ depth: Int) {
            guard depth < 90, seen.insert(ObjectIdentifier(node)).inserted else { return }
            if let v = node as? NSView, v.isHiddenOrHasHiddenAncestor { return }
            out.append(node)
            MacE2E.children(node).forEach { walk($0, depth + 1) }
        }
        walk(root, 0)
        return out
    }

    private func labels(_ window: NSWindow) -> [String] {
        elements(window).map(MacE2E.name).filter { !$0.isEmpty }
    }

    private func element(_ window: NSWindow, where matches: (String) -> Bool) -> NSObject? {
        elements(window).last { matches(MacE2E.name($0)) }
    }

    /// The element's frame from the window's top-left.
    private func frame(_ e: NSObject, in window: NSWindow) -> CGRect? {
        guard e.responds(to: NSSelectorFromString("accessibilityFrame")),
              let screen = (e.value(forKey: "accessibilityFrame") as? NSValue)?.rectValue else { return nil }
        let r = window.convertFromScreen(screen)
        return CGRect(x: r.minX, y: window.contentView!.bounds.height - r.maxY, width: r.width, height: r.height)
    }

    /// Clicks the control a person would read as `label`, where it is.
    @discardableResult
    private func click(_ window: NSWindow, labeled label: String, prefix: Bool = false,
                       sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        guard let e = element(window, where: { prefix ? $0.hasPrefix(label) : $0 == label }), let f = frame(e, in: window) else {
            Issue.record("No control “\(label)”. Have: \(labels(window))", sourceLocation: sourceLocation)
            return false
        }
        await click(window, CGPoint(x: f.midX, y: f.midY))
        return true
    }

    private func find<T: NSView>(_ type: T.Type, in window: NSWindow, where matches: (T) -> Bool = { _ in true }) -> [T] {
        LiveProbe.Rig.find(window.contentView!) { ($0 as? T).map { !$0.isHiddenOrHasHiddenAncestor && matches($0) } ?? false } as! [T]
    }

    // MARK: Compress card

    /// The Instructions box: its scroll view's frame from the window's top-left.
    private func instructionsFrame(_ window: NSWindow) -> CGRect? {
        guard let scroll = find(MKNSTextView.self, in: window).first?.enclosingScrollView else { return nil }
        let r = scroll.convert(scroll.bounds, to: nil)
        return CGRect(x: r.minX, y: window.contentView!.bounds.height - r.maxY, width: r.width, height: r.height)
    }

    private func handleFrame(_ window: NSWindow) -> CGRect? {
        element(window, where: { $0 == "Resize the compress card" }).flatMap { frame($0, in: window) }
    }

    @Test
    func draggingTheCompressCardsTopEdgeGrowsItsInstructionsAndADoubleClickFillsTheColumn() async throws {
        // The reading pane alone, in a plain window: SwiftUI's drag and
        // tap gestures don't hear synthetic events in the titled rig.
        let model = SnapshotStubs.makeConversationViewModel(
            conversation: BoardProbe.conversations[1], messages: BoardProbe.thread, tokenCount: 82_140,
            showingCompactView: true, compactPromptDraft: "Keep decisions, names and numbers.")
        let w = await host(ConversationBody(model: model, liveConversation: model.conversation).environment(\.theme, .slate),
                           size: CGSize(width: 1000, height: 800), keyed: false)
        defer { w.orderOut(nil) }
        // Five lines of 19, inside the box's 7pt of padding top and bottom.
        let rest = try #require(instructionsFrame(w)).height
        #expect(abs(rest - 95) < 1.5, "the box rests at five lines, got \(rest)")

        var handle = try #require(handleFrame(w), "no resize handle on the card")
        await drag(w, from: CGPoint(x: handle.midX, y: handle.midY), to: CGPoint(x: handle.midX, y: handle.midY - 150))
        let dragged = try #require(instructionsFrame(w)).height
        #expect(abs(dragged - (rest + 150)) < 4, "150 points of drag is 150 points of box, got \(dragged - rest)")

        handle = try #require(handleFrame(w))
        await click(w, CGPoint(x: handle.midX, y: handle.midY), count: 2)
        handle = try #require(handleFrame(w))
        // The band starts 4 above the card's edge; the card stops 12 under
        // the 52pt header.
        #expect(abs((handle.minY + 4) - (52 + 12)) < 3, "the card fills the column, top at \(handle.minY + 4)")
        let full = try #require(instructionsFrame(w)).height
        #expect(full > dragged + 100)

        await click(w, CGPoint(x: handle.midX, y: handle.midY), count: 2)
        #expect(abs(try #require(instructionsFrame(w)).height - rest) < 1.5, "a second double-click comes back to five lines")
    }

    @Test
    func theCornerButtonFillsTheColumnAndComesBack() async throws {
        let s = await mount { $0.model.showingCompactView = true }
        defer { s.rig.window.orderOut(nil) }
        let w = s.rig.window
        let rest = try #require(instructionsFrame(w)).height
        await click(w, labeled: "Fill the window")
        #expect(try #require(instructionsFrame(w)).height > rest + 300)
        await click(w, labeled: "Back to five lines")
        #expect(abs(try #require(instructionsFrame(w)).height - rest) < 1.5)
    }

    @Test
    func compressChosenWithAPageOpenClosesThePageSoTheCardShows() async throws {
        let s = await mount {
            $0.rig.navigator.inspectorShown = true
            $0.rig.navigator.inspectorTab = .context
            $0.rig.navigator.page = .models
        }
        defer { s.rig.window.orderOut(nil) }
        await click(s.rig.window, labeled: "Compress into a New Context…")
        #expect(s.model.showingCompactView)
        #expect(s.rig.navigator.page == nil, "the page would hide the card")
        #expect(handleFrame(s.rig.window) != nil, "the card is on screen")
    }

    // MARK: Message editor

    private func editor(_ window: NSWindow) -> MKNSTextView? {
        find(MKNSTextView.self, in: window).first
    }

    private func transcriptScroll(_ window: NSWindow) -> NSScrollView? {
        find(NSScrollView.self, in: window) { $0.frame.width > 600 }
            .max { ($0.documentView?.frame.height ?? 0) < ($1.documentView?.frame.height ?? 0) }
    }

    @Test
    func editTakesTheColumnWithTheKeyboardAndReturnIsANewLine() async throws {
        let s = await mount()
        defer { s.rig.window.orderOut(nil) }
        let w = s.rig.window
        let transcript = try #require(transcriptScroll(w))
        let origin = transcript.contentView.bounds.origin

        s.model.editingMessage = BoardProbe.thread[2]
        await pump(0.5)
        let view = try #require(editor(w), "no editor on screen")
        #expect(view.string == BoardProbe.thread[2].content)
        #expect(w.firstResponder === view, "the editor has the keyboard")
        // It has the column: most of the 748 points under the header.
        let height = try #require(view.enclosingScrollView).frame.height
        #expect(height > 550, "the editor takes the column's height, got \(height)")

        view.setSelectedRange(NSRange(location: (view.string as NSString).length, length: 0))
        await key(w, 36, "\r")
        #expect(view.string == BoardProbe.thread[2].content + "\n", "Return inserts a new line")
        #expect(s.model.editingMessage != nil, "Return does not run the default action")

        await key(w, 53, "\u{1b}")
        #expect(s.model.editingMessage == nil, "Escape cancels")
        #expect(editor(w) == nil)
        let after = try #require(transcriptScroll(w))
        #expect(after === transcript, "the transcript stayed mounted under the editor")
        #expect(after.contentView.bounds.origin == origin, "and where it was")
        #expect(w.firstResponder is ComposerNSTextView, "the keyboard goes back to the composer")
    }

    @Test
    func commandReturnRunsTheEditorsDefaultAction() async throws {
        let s = await mount()
        defer { s.rig.window.orderOut(nil) }
        s.model.editingMessage = BoardProbe.thread[2]
        await pump(0.5)
        let view = try #require(editor(s.rig.window))
        view.selectAll(nil)
        view.insertText("And the summary card?", replacementRange: view.selectedRange())
        await key(s.rig.window, 36, "\r", modifiers: [.command])
        #expect(s.model.editingMessage == nil, "⌘Return saves and closes")
    }

    @Test
    func commandReturnDoesNothingWhileTheEditIsEmpty() async throws {
        let s = await mount()
        defer { s.rig.window.orderOut(nil) }
        s.model.editingMessage = BoardProbe.thread[2]
        await pump(0.5)
        let view = try #require(editor(s.rig.window))
        view.selectAll(nil)
        view.insertText("  ", replacementRange: view.selectedRange())
        await key(s.rig.window, 36, "\r", modifiers: [.command])
        #expect(s.model.editingMessage != nil, "an empty message cannot be saved")
    }

    // MARK: Inspector

    @Test
    func theWarningLineOpensSettingsOnGeneral() async throws {
        var opened = 0
        let s = await mount {
            $0.rig.navigator.inspectorShown = true
            $0.rig.navigator.inspectorTab = .context
            $0.rig.navigator.settingsCategory = .models
        }
        defer { s.rig.window.orderOut(nil) }
        s.rig.navigator.openSettingsWindow = { opened += 1 }
        await click(s.rig.window, labeled: "No warning set", prefix: true)
        #expect(opened == 1, "the link opens the Settings window")
        #expect(s.rig.navigator.settingsCategory == .general)
    }

    // MARK: Thinking

    private static let thinkingStart = Date(timeIntervalSince1970: 1_780_000_000)
    private static let thought = "The transcript is an eager stack, so the bottom anchor is exact on the first frame."

    private func thinkingScene(finished: Bool, text: String = "") -> (inout BoardProbe.Scene) -> Void {
        { s in
            s.model = SnapshotStubs.makeConversationViewModel(
                conversation: BoardProbe.conversations[1], client: s.rig.app.client,
                messages: [BoardProbe.thread[0]], tokenCount: 82_140, streamRunID: "r",
                streamingText: text, streamingThinking: Self.thought,
                streamingThinkingStartedAt: Self.thinkingStart,
                streamingThinkingFinishedAt: finished ? Self.thinkingStart.addingTimeInterval(3.2) : nil)
        }
    }

    private func showsThought(_ window: NSWindow) -> Bool {
        labels(window).contains { $0.contains("eager stack") }
    }

    @Test
    func thinkingShowsWithoutAClickAndAClickOnThePillFoldsItForTheReply() async throws {
        let s = await mount(setup: thinkingScene(finished: false))
        defer { s.rig.window.orderOut(nil) }
        let w = s.rig.window
        #expect(showsThought(w), "live thinking shows without a click")
        #expect(!s.model.streamingThinkingExpanded)

        await click(w, labeled: "Thinking…", prefix: true)
        #expect(s.model.liveThinkingFolded, "a click on the live pill folds it")
        #expect(!showsThought(w))
        #expect(!s.model.streamingThinkingExpanded, "folding the live pill is not opening the settled one")

        await click(w, labeled: "Thinking…", prefix: true)
        #expect(!s.model.liveThinkingFolded)
        #expect(showsThought(w))
    }

    @Test
    func thinkingClosesOnceTheAnswerStartsAndOpensOnAClick() async throws {
        let s = await mount(setup: thinkingScene(finished: true, text: "Entry anchors at the newest message."))
        defer { s.rig.window.orderOut(nil) }
        let w = s.rig.window
        #expect(!showsThought(w), "the answer has started: thinking is closed unless opened")
        await click(w, labeled: "Thought for", prefix: true)
        #expect(s.model.streamingThinkingExpanded)
        #expect(!s.model.liveThinkingFolded)
        #expect(showsThought(w))
    }

    // MARK: Model page

    @Test
    func theCurrentModelStaysOnTheModelPageThroughAFilterThatExcludesIt() async throws {
        let s = await mount {
            $0.model.availableModels = [SnapshotFixtures.userModel(),
                                        SnapshotFixtures.userModel(providerID: "provider-google", modelID: "gemini-2.5-pro", displayName: "Gemini 2.5 Pro", favorite: false)]
            $0.model.providerLabels = ["provider-anthropic": "Anthropic", "provider-google": "Google AI"]
            $0.model.providerTypes = ["provider-anthropic": "anthropic", "provider-google": "google"]
            $0.rig.navigator.page = .models
        }
        defer { s.rig.window.orderOut(nil) }
        let w = s.rig.window
        #expect(labels(w).contains("Current model: Claude Opus 4.7"))
        // The page's filter: the editable field right of the 290pt list.
        let field = try #require(find(NSTextField.self, in: w) { $0.isEditable && $0.convert($0.bounds, to: nil).minX > 300 }.first)
        w.makeFirstResponder(field)
        await pump(0.1)
        let fieldEditor = try #require(field.currentEditor() as? NSTextView)
        fieldEditor.insertText("gem", replacementRange: fieldEditor.selectedRange())
        await pump(0.5)
        let after = labels(w)
        #expect(after.contains { $0.contains("Gemini 2.5 Pro") }, "the filter kept its match")
        #expect(!after.contains("Anthropic"), "and dropped the group that doesn't match")
        #expect(after.contains("Current model: Claude Opus 4.7"), "the current model is still named")
    }

    // MARK: Embedder

    private func embedder(stored: Int32 = 18_406, enabled: Bool = true) -> EmbedderViewModel {
        let m = EmbedderViewModel(client: SnapshotStubs.makeClient())
        m.seedForPreview(
            saved: PsmithEmbedderConfig(type: "openai", baseURL: "http://localhost:11434/v1", model: "nomic-embed-text",
                                        dimensions: 768, apiKeySet: false, enabled: enabled),
            stats: PsmithEmbedderStats(unembeddedCount: 5_212, workerActive: true, embeddedCount: stored))
        return m
    }

    @Test
    func deleteStoredEmbeddingsAsksInItsRowAndCancelPutsTheRowBack() async throws {
        let model = embedder()
        let w = await host(EmbedderDetail(model: model).padding(24), size: CGSize(width: 780, height: 900))
        defer { w.orderOut(nil) }
        #expect(labels(w).contains("18,406 messages"), "Status shows the stored count")
        // Two rows carry "Delete…"; stored embeddings is the first.
        let buttons = elements(w).filter { MacE2E.name($0) == "Delete…" }
        let first = try #require(buttons.compactMap { frame($0, in: w) }.min { $0.minY < $1.minY })
        await click(w, CGPoint(x: first.midX, y: first.midY))
        #expect(labels(w).contains("Delete 18,406 stored embeddings?"))
        #expect(labels(w).contains { $0.contains("The messages themselves are untouched.") })
        await click(w, labeled: "Cancel")
        #expect(!labels(w).contains("Delete 18,406 stored embeddings?"))
        #expect(labels(w).contains("Delete stored embeddings"))
    }

    @Test
    func afterTheDeleteTurnEmbeddingOffSwitchesTheEmbedderOffAndReEmbedLeavesItOn() async throws {
        let off = embedder(stored: 0)
        var w = await host(EmbedderDetail(model: off, storedStep: .next).padding(24), size: CGSize(width: 780, height: 900))
        #expect(labels(w).contains("Embeddings deleted. What next?"))
        await click(w, labeled: "Turn Embedding Off")
        #expect(!off.enabledDraft, "Turn Embedding Off switches Use this embedder off")
        #expect(!labels(w).contains("Embeddings deleted. What next?"), "and the row comes back")
        w.orderOut(nil)

        let on = embedder(stored: 0)
        w = await host(EmbedderDetail(model: on, storedStep: .next).padding(24), size: CGSize(width: 780, height: 900))
        defer { w.orderOut(nil) }
        await click(w, labeled: "Re-embed")
        #expect(on.enabledDraft, "Re-embed leaves the embedder on")
        #expect(!on.isDirty)
        #expect(!labels(w).contains("Embeddings deleted. What next?"))
    }

    @Test
    func aDimensionOutsideTheRangeIsRefusedInItsRowAndAChangeSaysWhatItCosts() async throws {
        let model = embedder()
        let w = await host(EmbedderDetail(model: model).padding(24), size: CGSize(width: 780, height: 900))
        defer { w.orderOut(nil) }
        #expect(!labels(w).contains { $0.contains("Saving deletes") })
        // Typed into the field as the keyboard does it.
        let field = try #require(find(NSTextField.self, in: w) { $0.isEditable && $0.stringValue == "768" }.first)
        func type(_ text: String) async throws {
            w.makeFirstResponder(field)
            await pump(0.1)
            let fieldEditor = try #require(field.currentEditor() as? NSTextView)
            fieldEditor.selectAll(nil)
            fieldEditor.insertText(text, replacementRange: fieldEditor.selectedRange())
            w.makeFirstResponder(nil)
            await pump(0.4)
        }
        try await type("1536")
        #expect(model.dimensionsDraft == 1536)
        #expect(labels(w).contains { $0.hasPrefix("Saving deletes the 18,406 stored embeddings") })
        #expect(labels(w).contains("Save or discard your changes first."), "the delete waits for the edit")

        try await type("9000")
        #expect(model.dimensionsDraft == 9000)
        #expect(labels(w).contains("Dimensions run from 1 to 8,192."))
        #expect(!labels(w).contains { $0.hasPrefix("Saving deletes") }, "nothing to warn about: it cannot be saved")
        #expect(!EmbedderDetail.dimensionRange.contains(model.dimensionsDraft))
    }
}

// MARK: - Plugin fields

extension ParityTests {
    private struct ListFields: View {
        @State var values: [String: Any] = ["personas": [["name": "Skeptic"]]]
        var body: some View {
            SKPluginFields(
                fields: [PsmithConfigField(name: "personas", display: "Personas", description: "", type: .list, defaultJSON: "", options: [],
                                           itemFields: [
                                               PsmithConfigField(name: "name", display: "Name", description: "", type: .text, defaultJSON: "", options: []),
                                               PsmithConfigField(name: "model", display: "Model", description: "", type: .modelPicker, defaultJSON: "", options: []),
                                           ])],
                values: $values,
                models: [SnapshotFixtures.userModel()],
                providerLabels: ["provider-anthropic": "Anthropic"],
                providerLogos: ["provider-anthropic": "anthropic"])
        }
    }

    /// A model field inside a list item chooses from the same models as
    /// one at the top level.
    @Test
    func aModelFieldInsideAListItemListsTheModels() async throws {
        let w = await host(ListFields().padding(24), size: CGSize(width: 780, height: 700))
        defer { w.orderOut(nil) }
        await click(w, labeled: "Skeptic")
        await click(w, labeled: "Model: Choose")
        let shown = labels(w)
        #expect(shown.contains { $0.contains("Claude Opus 4.7") }, "the item's model list is empty: \(shown)")
        #expect(!shown.contains { $0.hasPrefix("No models are on yet") })
    }
}

// MARK: - Menus

extension ParityTests {
    /// The header menu's items, read from the NSMenu SwiftUI builds for
    /// them, without opening a menu.
    @Test
    func theHeaderMenuNamesTheCurrentModelAndEveryModelItemCarriesItsProvidersMark() async throws {
        let model = SnapshotStubs.makeConversationViewModel(
            availableModels: [SnapshotFixtures.userModel(),
                              SnapshotFixtures.userModel(providerID: "provider-google", modelID: "gemini-2.5-pro", displayName: "Gemini 2.5 Pro", favorite: false),
                              SnapshotFixtures.userModel(providerID: "provider-local", modelID: "llama", displayName: "Llama", favorite: false)],
            providerLabels: ["provider-anthropic": "Anthropic", "provider-google": "Google AI", "provider-local": "Local"],
            providerTypes: ["provider-anthropic": "anthropic", "provider-google": "google", "provider-local": "openai-compatible"])
        let menu = NSHostingMenu(rootView: ModelMenuItems(model: model) {})
        menu.update()
        await pump(0.3)
        let items = menu.items
        let first = try #require(items.first)
        #expect(first.title == "Current: Claude Opus 4.7")
        #expect(!first.isEnabled, "the current model's item is a label")
        #expect(first.image?.isTemplate == true, "a template mark, so the menu tints it with its text")
        #expect(first.image?.size == NSSize(width: 16, height: 16))
        #expect(items.dropFirst().first?.isSeparatorItem == true && items.dropFirst(2).first?.isSeparatorItem == false,
                "one rule under it, not two")

        let opus = try #require(items.first { $0.title == "Claude Opus 4.7" })
        #expect(opus.state == .on, "the model in use carries the menu's own check")
        #expect(opus.image != nil)
        let gemini = try #require(items.first { $0.title == "Gemini 2.5 Pro" })
        #expect(gemini.state == .off)
        #expect(gemini.image?.size == NSSize(width: 16, height: 16))
        // A provider with no bundled mark: the item is its name alone.
        let llama = try #require(items.first { $0.title == "Llama" })
        #expect(llama.image == nil)
        let all = try #require(items.last)
        #expect(all.title == "All Models…" && all.isEnabled && all.image == nil)
    }
}
