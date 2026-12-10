import Testing
import AppKit
import SwiftUI
import SnapshotTesting
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// One view mounted in an offscreen window, driven the way a person
/// drives it: controls are found through the accessibility tree and
/// clicked where they are with real mouse events, text goes in through
/// the field editor, keys through the window. Nothing here shows a window
/// on screen or moves the pointer.
///
/// Menus are the exception: a click on a `Menu` or `Picker` button opens
/// a real pop-up and blocks in its tracking loop. Never click one.
@MainActor
final class Bench {
    let window: NSWindow

    /// `titled` for views that read window chrome; SwiftUI tap and drag
    /// gestures (not Buttons) only hear synthetic events in a borderless
    /// window. `keyed: false` for scroll-wheel tests.
    init<V: View>(_ view: V, size: CGSize, titled: Bool = false, keyed: Bool = true, dark: Bool = true) {
        MacE2E.enableAccessibility()
        let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        window = (keyed ? KeyedWindow.self : NSWindow.self).init(
            contentRect: NSRect(origin: .zero, size: size),
            styleMask: titled ? [.titled, .closable, .resizable, .fullSizeContentView] : [.borderless],
            backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.appearance = appearance
        let host = NSHostingView(rootView: view
            .frame(width: size.width, height: size.height, alignment: .top)
            .preferredColorScheme(dark ? .dark : .light))
        host.appearance = appearance
        window.contentView = host
        window.setFrameOrigin(NSPoint(x: -10_000, y: -10_000))
        window.orderFront(nil)
    }

    /// Mounts and lets the first layout and `.task` loads run.
    static func mount<V: View>(_ view: V, size: CGSize, titled: Bool = false, keyed: Bool = true,
                               dark: Bool = true, settle: Double = 0.6) async -> Bench {
        let b = Bench(view, size: size, titled: titled, keyed: keyed, dark: dark)
        await b.pump(settle)
        return b
    }

    func close() { window.orderOut(nil) }

    // MARK: Time

    func pump(_ seconds: Double) async {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end {
            Self.spin()
            await Task.yield()
        }
    }

    nonisolated private static func spin() {
        RunLoop.main.run(until: Date().addingTimeInterval(0.02))
    }

    /// Pumps until `cond` holds. Records an issue with what is on screen
    /// when it never does.
    @discardableResult
    func waitFor(_ what: String, timeout: TimeInterval = 6, sourceLocation: SourceLocation = #_sourceLocation,
                 _ cond: () -> Bool) async -> Bool {
        let end = Date().addingTimeInterval(timeout)
        while !cond() && Date() < end { await pump(0.05) }
        let ok = cond()
        if !ok { Issue.record("\(what). On screen: \(labels())", sourceLocation: sourceLocation) }
        return ok
    }

    /// Pumps until an element named `label` exists.
    @discardableResult
    func waitForLabel(_ label: String, timeout: TimeInterval = 6, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        await waitFor("“\(label)” never showed", timeout: timeout, sourceLocation: sourceLocation) { self.has(label) }
    }

    @discardableResult
    func waitForLabel(containing text: String, timeout: TimeInterval = 6, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        await waitFor("nothing containing “\(text)” showed", timeout: timeout, sourceLocation: sourceLocation) { self.has(containing: text) }
    }

    @discardableResult
    func waitForNoLabel(_ label: String, timeout: TimeInterval = 6, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        await waitFor("“\(label)” never went away", timeout: timeout, sourceLocation: sourceLocation) { !self.has(label) }
    }

    // MARK: Accessibility

    /// Every accessibility element in the window, depth first.
    func elements() -> [NSObject] {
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

    /// What a person reads on screen, in order: every element's label,
    /// title or value.
    func labels() -> [String] { elements().map(MacE2E.name).filter { !$0.isEmpty } }

    func has(_ label: String) -> Bool { labels().contains(label) }
    func has(containing text: String) -> Bool { labels().contains { $0.contains(text) } }

    /// The elements named `label`, in tree order. Static text is skipped
    /// unless `text` is set: a row's title often repeats its control's name.
    func all(_ label: String, text: Bool = false) -> [NSObject] {
        elements().filter { MacE2E.name($0) == label && (text || MacE2E.role($0) != "AXStaticText") }
    }

    /// The control named `label`; the `index`th when several share it.
    func control(_ label: String, index: Int = 0) -> NSObject? {
        let found = all(label)
        return found.indices.contains(index) ? found[index] : nil
    }

    func control(containing text: String) -> NSObject? {
        elements().first { MacE2E.name($0).contains(text) && MacE2E.role($0) != "AXStaticText" }
    }

    /// The first control named `label` after the element whose name
    /// starts with `anchor`: one row's button among several rows'.
    func control(_ label: String, after anchor: String) -> NSObject? {
        let every = elements()
        guard let i = every.firstIndex(where: { MacE2E.name($0).hasPrefix(anchor) }) else { return nil }
        return every[(i + 1)...].first { MacE2E.name($0) == label && MacE2E.role($0) != "AXStaticText" }
    }

    static func isEnabled(_ e: NSObject?) -> Bool {
        guard let e, e.responds(to: NSSelectorFromString("isAccessibilityEnabled")) else { return false }
        return (e.value(forKey: "accessibilityEnabled") as? NSNumber)?.boolValue == true
    }

    func isEnabled(_ label: String, index: Int = 0) -> Bool { Self.isEnabled(control(label, index: index)) }

    static func isSelected(_ e: NSObject?) -> Bool {
        guard let e, e.responds(to: NSSelectorFromString("isAccessibilitySelected")) else { return false }
        return (e.value(forKey: "accessibilitySelected") as? NSNumber)?.boolValue == true
    }

    /// A control's value: "1"/"0" for a switch, a field's text.
    func value(_ label: String, index: Int = 0) -> String? { control(label, index: index).flatMap(MacE2E.value) }

    /// The element's frame from the window's top-left.
    func frame(_ e: NSObject) -> CGRect? {
        guard e.responds(to: NSSelectorFromString("accessibilityFrame")),
              let screen = (e.value(forKey: "accessibilityFrame") as? NSValue)?.rectValue else { return nil }
        let r = window.convertFromScreen(screen)
        return CGRect(x: r.minX, y: window.contentView!.bounds.height - r.maxY, width: r.width, height: r.height)
    }

    // MARK: Mouse

    func mouse(_ type: NSEvent.EventType, _ p: CGPoint, count: Int = 1, modifiers: NSEvent.ModifierFlags = []) {
        window.sendEvent(NSEvent.mouseEvent(
            with: type, location: NSPoint(x: p.x, y: window.contentView!.bounds.height - p.y), modifierFlags: modifiers,
            timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber, context: nil,
            eventNumber: 0, clickCount: count, pressure: type == .leftMouseUp ? 0 : 1)!)
    }

    /// A click at a point given from the window's top-left.
    func click(at p: CGPoint, count: Int = 1, modifiers: NSEvent.ModifierFlags = []) async {
        for n in 1...count {
            mouse(.leftMouseDown, p, count: n, modifiers: modifiers)
            await pump(0.03)
            mouse(.leftMouseUp, p, count: n, modifiers: modifiers)
            await pump(0.03)
        }
        await pump(0.35)
    }

    /// Clicks an element in its middle. False (with an issue) when it has
    /// no frame inside the window: scrolled away, or not laid out.
    @discardableResult
    func click(_ e: NSObject, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        guard let f = frame(e), window.contentView!.bounds.contains(CGPoint(x: f.midX, y: f.midY)) else {
            Issue.record("“\(MacE2E.name(e))” is not inside the window: \(String(describing: frame(e)))", sourceLocation: sourceLocation)
            return false
        }
        await click(at: CGPoint(x: f.midX, y: f.midY))
        return true
    }

    /// Waits for the control named `label` and clicks it where it is.
    @discardableResult
    func click(_ label: String, index: Int = 0, timeout: TimeInterval = 5,
               sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        let end = Date().addingTimeInterval(timeout)
        while control(label, index: index) == nil && Date() < end { await pump(0.1) }
        guard let e = control(label, index: index) else {
            Issue.record("No control “\(label)” [\(index)]. On screen: \(labels())", sourceLocation: sourceLocation)
            return false
        }
        return await click(e, sourceLocation: sourceLocation)
    }

    /// Clicks the first `label` after the element starting with `anchor`.
    @discardableResult
    func click(_ label: String, after anchor: String, timeout: TimeInterval = 5,
               sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        let end = Date().addingTimeInterval(timeout)
        while control(label, after: anchor) == nil && Date() < end { await pump(0.1) }
        guard let e = control(label, after: anchor) else {
            Issue.record("No “\(label)” after “\(anchor)”. On screen: \(labels())", sourceLocation: sourceLocation)
            return false
        }
        return await click(e, sourceLocation: sourceLocation)
    }

    /// Presses a control through accessibility, as VoiceOver does: the
    /// real Button's action runs. For a control scrolled out of the
    /// window, where a click can't land. Not for menus.
    @discardableResult
    func press(_ label: String, index: Int = 0, timeout: TimeInterval = 5,
               sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        let end = Date().addingTimeInterval(timeout)
        while control(label, index: index) == nil && Date() < end { await pump(0.1) }
        guard let e = control(label, index: index) else {
            Issue.record("No control “\(label)” [\(index)]. On screen: \(labels())", sourceLocation: sourceLocation)
            return false
        }
        await press(e)
        return true
    }

    func press(_ e: NSObject) async {
        _ = e.perform(NSSelectorFromString("accessibilityPerformPress"))
        await pump(0.35)
    }

    func drag(from a: CGPoint, to b: CGPoint) async {
        mouse(.leftMouseDown, a)
        await pump(0.05)
        for step in 1...10 {
            let t = CGFloat(step) / 10
            mouse(.leftMouseDragged, CGPoint(x: a.x + (b.x - a.x) * t, y: a.y + (b.y - a.y) * t))
            await pump(0.04)
        }
        mouse(.leftMouseUp, b)
        await pump(0.4)
    }

    /// The custom actions an element offers (a row's context-menu items,
    /// mirrored for accessibility), by name.
    func actions(_ e: NSObject) -> [NSAccessibilityCustomAction] {
        (MacE2E.ax(e, "accessibilityCustomActions") as? [NSAccessibilityCustomAction]) ?? []
    }

    @discardableResult
    func runAction(_ name: String, on e: NSObject, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        guard let action = actions(e).first(where: { $0.name == name }) else {
            Issue.record("No “\(name)” action. Offered: \(actions(e).map(\.name))", sourceLocation: sourceLocation)
            return false
        }
        if let handler = action.handler { _ = handler() } else if let target = action.target as? NSObject, let sel = action.selector {
            _ = target.perform(sel, with: action)
        }
        await pump(0.35)
        return true
    }

    // MARK: Keys and text

    /// A key press to the window. A ⌘ shortcut goes through the window's
    /// key equivalents, as NSApp sends it to its key window.
    func key(_ code: UInt16, _ chars: String, modifiers: NSEvent.ModifierFlags = []) async {
        let e = NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: modifiers,
                                 timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                                 context: nil, characters: chars, charactersIgnoringModifiers: chars, isARepeat: false, keyCode: code)!
        if modifiers.contains(.command) {
            _ = window.performKeyEquivalent(with: e)
        } else {
            window.sendEvent(e)
        }
        await pump(0.35)
    }

    func escape() async { await key(53, "\u{1B}") }
    func returnKey() async { await key(36, "\r") }

    func views<T: NSView>(_ type: T.Type, where matches: (T) -> Bool = { _ in true }) -> [T] {
        LiveProbe.Rig.find(window.contentView!) { ($0 as? T).map { !$0.isHiddenOrHasHiddenAncestor && matches($0) } ?? false } as! [T]
    }

    /// Editable text fields, top to bottom then left to right.
    func fields() -> [NSTextField] {
        views(NSTextField.self) { $0.isEditable }.sorted {
            let a = $0.convert($0.bounds, to: nil), b = $1.convert($1.bounds, to: nil)
            return a.maxY == b.maxY ? a.minX < b.minX : a.maxY > b.maxY
        }
    }

    /// The field whose accessibility label or placeholder is `name`.
    func field(_ name: String, index: Int = 0) -> NSTextField? {
        // SwiftUI labels a field only once something has walked the tree.
        _ = elements()
        let found = fields().filter { $0.accessibilityLabel() == name || $0.placeholderString == name }
        return found.indices.contains(index) ? found[index] : nil
    }

    /// Replaces a field's text the way typing does: through its field
    /// editor, so the SwiftUI binding updates.
    func type(_ text: String, into field: NSTextField) async {
        window.makeFirstResponder(field)
        await pump(0.1)
        if let editor = field.currentEditor() as? NSTextView {
            editor.selectAll(nil)
            editor.insertText(text, replacementRange: editor.selectedRange())
        } else {
            field.stringValue = text
            NotificationCenter.default.post(name: NSControl.textDidChangeNotification, object: field)
        }
        await pump(0.25)
    }

    /// Types into the field named `label`, waiting for it to appear.
    @discardableResult
    func fill(_ label: String, _ text: String, index: Int = 0, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        let end = Date().addingTimeInterval(5)
        while field(label, index: index) == nil && Date() < end { await pump(0.1) }
        guard let f = field(label, index: index) else {
            Issue.record("No field “\(label)”. Have: \(fields().map { $0.accessibilityLabel() ?? $0.placeholderString ?? "?" })", sourceLocation: sourceLocation)
            return false
        }
        await type(text, into: f)
        return true
    }

    /// Return in the field named `label`, as `onSubmit` hears it.
    func submit(_ label: String, index: Int = 0) async {
        guard let f = field(label, index: index) else { return }
        window.makeFirstResponder(f)
        await pump(0.1)
        (f.currentEditor() as? NSTextView)?.doCommand(by: #selector(NSResponder.insertNewline(_:)))
        await pump(0.35)
    }

    /// Ends editing, as Tab or a click elsewhere does.
    func commit() async {
        window.makeFirstResponder(nil)
        await pump(0.25)
    }

    /// Multiline editors, top to bottom. The composer is not one of them.
    func editors() -> [NSTextView] {
        views(NSTextView.self) { $0.isEditable && !$0.isFieldEditor && !($0 is ComposerNSTextView) }
            .sorted { $0.convert($0.bounds, to: nil).maxY > $1.convert($1.bounds, to: nil).maxY }
    }

    func type(_ text: String, into view: NSTextView) async {
        window.makeFirstResponder(view)
        await pump(0.1)
        view.selectAll(nil)
        view.insertText(text, replacementRange: view.selectedRange())
        await pump(0.25)
    }

    // MARK: Scrolling

    /// A trackpad scroll over `view`. Negative `dy` moves toward the end.
    /// Needs a bench mounted with `keyed: false`.
    func scroll(_ view: NSScrollView, dy: Int32) async {
        for (phase, delta) in [(CGScrollPhase.began, dy / 4), (.changed, dy / 4), (.changed, dy / 4), (.changed, dy / 4), (.ended, 0)] {
            let cg = CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 1, wheel1: delta, wheel2: 0, wheel3: 0)!
            cg.setIntegerValueField(.scrollWheelEventScrollPhase, value: Int64(phase.rawValue))
            view.scrollWheel(with: NSEvent(cgEvent: cg)!)
            await pump(0.05)
        }
        await pump(0.3)
    }

    // MARK: Snapshot

    /// The mounted window's content as a reference image, for a state
    /// reached by loading or by acting. Compares against the committed
    /// PNG; writes it under `RECORD_SNAPSHOTS=1` or when there is none.
    func snapshot(_ name: String, file: StaticString = #filePath, testName: String = #function, line: UInt = #line) {
        let env = ProcessInfo.processInfo.environment["RECORD_SNAPSHOTS"] ?? ""
        let record: SnapshotTestingConfiguration.Record = !env.isEmpty && env != "0" && env.lowercased() != "false" ? .all : .missing
        let host = window.contentView!
        window.makeFirstResponder(nil)
        host.layoutSubtreeIfNeeded()
        RunLoop.current.run(until: Date().addingTimeInterval(0.15))
        withSnapshotTesting(record: record) {
            assertSnapshot(of: host, as: .image(precision: defaultPrecision, perceptualPrecision: defaultPerceptualPrecision),
                           named: name, file: file, testName: testName, line: line)
        }
    }
}

/// The app's environment around a view under test, on models a test
/// prepared: stubs for a still image, or an `AppModel` on a `FakeBackend`.
@MainActor
struct BenchWorld {
    let app: AppModel
    let convos: ConversationsModel
    let navigator = Navigator()
    let windowState = WindowState()
    let accounts: AccountManager
    let preferences = AppPreferences()
    let themes = ThemeStore()

    /// On stub models that never reach a server.
    init() {
        let env = SnapshotEnvironment.standard()
        app = env.app
        convos = env.convos
        accounts = AccountManager()
    }

    /// On a fake server: every load and save is a real request to it.
    init(backend: FakeBackend, accounts: AccountManager = AccountManager()) {
        app = AppModel(host: backend.url, tokenStore: InMemoryTokenStore(), authState: AuthState())
        convos = ConversationsModel(client: app.client)
        self.accounts = accounts
    }

    func wrap<V: View>(_ view: V) -> some View {
        view
            .environment(app)
            .environment(convos)
            .environment(navigator)
            .environment(windowState)
            .environment(accounts)
            .environment(preferences)
            .environment(themes)
            .environment(\.theme, themes.current)
            .background(SK.window)
    }

    func mount<V: View>(_ view: V, size: CGSize, titled: Bool = false, keyed: Bool = true,
                        dark: Bool = true, settle: Double = 0.6) async -> Bench {
        await Bench.mount(wrap(view), size: size, titled: titled, keyed: keyed, dark: dark, settle: settle)
    }
}
