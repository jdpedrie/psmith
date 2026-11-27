import Testing
import SwiftUI
import AppKit
@testable import PsmithMac
import PsmithKit
import PsmithUI
import SnapshotHarness

/// Text selection in the transcript, driven the way the user drives
/// it: real mouse and key events delivered to an offscreen window
/// hosting the conversation.
@MainActor
struct SelectionModeTests {
    private struct Hosted {
        let window: NSWindow
        let host: NSView
        let model: ConversationViewModel

        func settle(_ seconds: TimeInterval = 0.3) {
            RunLoop.current.run(until: Date().addingTimeInterval(seconds))
        }

        /// The selection text view: the transcript's only read-only one.
        var selectionView: NSTextView? {
            Self.find(in: host) { !$0.isEditable }
        }

        var composer: NSTextView? {
            Self.find(in: host) { $0.isEditable }
        }

        static func find(in view: NSView, where matches: (NSTextView) -> Bool) -> NSTextView? {
            if let text = view as? NSTextView, matches(text) { return text }
            for sub in view.subviews {
                if let match = find(in: sub, where: matches) { return match }
            }
            return nil
        }

        func mouse(_ type: NSEvent.EventType, at point: NSPoint) {
            let event = NSEvent.mouseEvent(
                with: type,
                location: point,
                modifierFlags: [],
                timestamp: ProcessInfo.processInfo.systemUptime,
                windowNumber: window.windowNumber,
                context: nil,
                eventNumber: 0,
                clickCount: 1,
                pressure: type == .leftMouseUp ? 0 : 1
            )!
            window.sendEvent(event)
        }

        /// A drag between two points given from the window's top-left.
        func drag(from start: CGPoint, to end: CGPoint) {
            let height = window.contentView!.bounds.height
            func flipped(_ p: CGPoint) -> NSPoint { NSPoint(x: p.x, y: height - p.y) }
            mouse(.leftMouseDown, at: flipped(start))
            settle(0.05)
            for step in 1...10 {
                let t = CGFloat(step) / 10
                let p = CGPoint(x: start.x + (end.x - start.x) * t, y: start.y + (end.y - start.y) * t)
                mouse(.leftMouseDragged, at: flipped(p))
                settle(0.05)
            }
            mouse(.leftMouseUp, at: flipped(end))
            settle()
        }
    }

    private func hostConversation() -> Hosted {
        let model = SnapshotStubs.makeConversationViewModel(
            messages: [
                SnapshotFixtures.userMessage(content: "render the plan"),
                SnapshotFixtures.assistantMessage(content: SelectableMessageTextSnapshots.sample),
            ]
        )
        let env = SnapshotEnvironment.standard(
            conversations: [model.conversation],
            selectedID: model.conversation.id
        )
        let root = PsmithMacEnvironment(
            app: env.app, convos: env.convos,
            navigator: env.navigator, windowState: env.windowState
        ) {
            NavigationStack {
                ConversationBody(model: model, liveConversation: model.conversation)
            }
        }
        let size = CGSize(width: 1100, height: 720)
        let host = NSHostingView(rootView: root)
        host.frame = NSRect(origin: .zero, size: size)
        let window = NSWindow(
            contentRect: host.frame,
            styleMask: [.borderless],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.contentView = host
        window.setFrameOrigin(NSPoint(x: -10_000, y: -10_000))
        window.orderFront(nil)
        host.layoutSubtreeIfNeeded()
        let hosted = Hosted(window: window, host: host, model: model)
        hosted.settle(0.4)
        return hosted
    }

    @Test
    func aDragAcrossParagraphsSelectsAcrossThem() throws {
        let hosted = hostConversation()
        defer { hosted.window.orderOut(nil) }
        #expect(hosted.model.selectingTextMessageID == nil)

        // From the opening paragraph down into the numbered list.
        hosted.drag(from: CGPoint(x: 200, y: 182), to: CGPoint(x: 420, y: 275))

        #expect(hosted.model.selectingTextMessageID == "msg-assistant-1")
        let view = try #require(hosted.selectionView)
        let range = view.selectedRange()
        let selected = (view.string as NSString).substring(with: range)
        #expect(range.length > 40)
        // More than one block: the selection crosses paragraph breaks.
        #expect(selected.split(separator: "\n").count >= 3)
        // Key focus, so ⌘C copies without another click.
        #expect(hosted.window.firstResponder === view)
    }

    @Test
    func escapeLeavesSelectionMode() throws {
        let hosted = hostConversation()
        defer { hosted.window.orderOut(nil) }
        hosted.model.selectingTextMessageID = "msg-assistant-1"
        hosted.settle()
        let view = try #require(hosted.selectionView)
        let escape = NSEvent.keyEvent(
            with: .keyDown,
            location: .zero,
            modifierFlags: [],
            timestamp: ProcessInfo.processInfo.systemUptime,
            windowNumber: hosted.window.windowNumber,
            context: nil,
            characters: "\u{1B}",
            charactersIgnoringModifiers: "\u{1B}",
            isARepeat: false,
            keyCode: 53
        )!
        view.keyDown(with: escape)
        hosted.settle()
        #expect(hosted.model.selectingTextMessageID == nil)
        #expect(hosted.selectionView == nil)
    }

    @Test
    func clickingIntoTheComposerLeavesSelectionMode() throws {
        let hosted = hostConversation()
        defer { hosted.window.orderOut(nil) }
        hosted.model.selectingTextMessageID = "msg-assistant-1"
        hosted.settle()
        let view = try #require(hosted.selectionView)
        #expect(hosted.window.firstResponder === view)
        let composer = try #require(hosted.composer)
        hosted.window.makeFirstResponder(composer)
        hosted.settle()
        #expect(hosted.model.selectingTextMessageID == nil)
    }

    @Test
    func typingInTheComposerDoesNotPullFocusOutOfASelection() throws {
        // The composer takes focus when asked, once. It must not take
        // it back whenever it updates, or selecting in a message would
        // end the moment anything in the pane changed.
        let hosted = hostConversation()
        defer { hosted.window.orderOut(nil) }
        hosted.model.selectingTextMessageID = "msg-assistant-1"
        hosted.settle()
        let view = try #require(hosted.selectionView)
        hosted.model.draft = "set from outside while selecting"
        hosted.settle()
        #expect(hosted.window.firstResponder === view)
        #expect(hosted.model.selectingTextMessageID == "msg-assistant-1")
    }

    /// Select Text from a message's menu, then the text view is the one
    /// that hears the mouse: nothing on the row sits over it or takes the
    /// press first. (On iOS a row gesture did, and selection never started.)
    ///
    /// Asked of the view tree, not played through the mouse: a text view
    /// tracks a press in its own loop, reading the rest of the gesture from
    /// the app's event queue, and events queued for it stop the test
    /// process's run loop some seconds later.
    @Test
    func afterSelectTextFromTheMenuTheTextViewTakesTheMouseAndCanSelectAndCopy() throws {
        let hosted = hostConversation()
        defer { hosted.window.orderOut(nil) }
        // What the menu's Select Text does.
        hosted.model.selectingTextMessageID = "msg-assistant-1"
        hosted.settle()
        let view = try #require(hosted.selectionView)
        let layout = try #require(view.layoutManager), container = try #require(view.textContainer)
        let text = view.string as NSString
        #expect(view.isSelectable)
        #expect(hosted.window.firstResponder === view, "⌘C and ⌘A go to the text view without a click")

        // A press anywhere on the text lands on the text view itself.
        let root = try #require(hosted.window.contentView)
        for index in [0, text.length / 2, text.length - 1] {
            let glyphs = layout.glyphRange(forCharacterRange: NSRange(location: index, length: 1), actualCharacterRange: nil)
            let r = layout.boundingRect(forGlyphRange: glyphs, in: container)
            let inWindow = view.convert(NSPoint(x: r.midX + view.textContainerOrigin.x, y: r.midY + view.textContainerOrigin.y), to: nil)
            let hit = root.hitTest(root.superview?.convert(inWindow, from: nil) ?? inWindow)
            #expect(hit === view, "character \(index) is covered by \(String(describing: hit.map { type(of: $0) }))")
        }

        // What a double-click selects there, and that it can be copied.
        let word = text.range(of: "plan")
        try #require(word.location != NSNotFound, "the sample has the word")
        let proposed = view.selectionRange(forProposedRange: NSRange(location: word.location + 1, length: 0), granularity: .selectByWord)
        #expect(text.substring(with: proposed) == "plan")
        view.setSelectedRange(proposed)
        let copy = NSMenuItem(title: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        #expect(view.validateMenuItem(copy), "Copy is on with a selection")
        view.setSelectedRange(NSRange(location: 0, length: 0))
        #expect(!view.validateMenuItem(copy), "and off without one")
        #expect(hosted.model.selectingTextMessageID == "msg-assistant-1", "still in selection mode")
    }
}
