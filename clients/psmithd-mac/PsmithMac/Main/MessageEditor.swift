import SwiftUI
import AppKit
import PsmithKit
import PsmithUI

/// A multi-line field that fills the frame it is given and scrolls past
/// it: the message editor's text and the Compress card's Instructions.
/// AppKit, so the keys are decided here and not by whichever SwiftUI
/// button claims them: Return is a new line, ⌘Return commits, Escape
/// cancels.
struct MKTextArea: View {
    @Binding var text: String
    let label: String
    /// Bumped by the owner each time the field should take the keyboard.
    var focusRequest = 0
    var onCommit: (() -> Void)?
    var onCancel: (() -> Void)?

    var body: some View {
        MKTextAreaView(text: $text, focusRequest: focusRequest, onCommit: onCommit, onCancel: onCancel)
            .padding(.horizontal, 9)
            .padding(.vertical, 7)
            .background(RoundedRectangle(cornerRadius: 6).fill(SK.fieldFill))
            .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(SK.fieldRing, lineWidth: 0.5))
            .accessibilityLabel(label)
    }
}

private struct MKTextAreaView: NSViewRepresentable {
    @Binding var text: String
    var focusRequest: Int
    var onCommit: (() -> Void)?
    var onCancel: (() -> Void)?
    @Environment(\.fontScale) private var fontScale

    final class Coordinator: NSObject, NSTextViewDelegate {
        var parent: MKTextAreaView
        var handledFocusRequest = 0
        init(parent: MKTextAreaView) { self.parent = parent }

        func textDidChange(_ notification: Notification) {
            guard let view = notification.object as? NSTextView else { return }
            if parent.text != view.string { parent.text = view.string }
        }
    }

    func makeCoordinator() -> Coordinator { Coordinator(parent: self) }

    private var font: NSFont { .systemFont(ofSize: 13 * fontScale) }

    private static let paragraph: NSParagraphStyle = {
        let p = NSMutableParagraphStyle()
        p.lineSpacing = 3
        return p
    }()

    func makeNSView(context: Context) -> NSScrollView {
        let scroll = NSScrollView()
        scroll.drawsBackground = false
        scroll.borderType = .noBorder
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = false
        scroll.autohidesScrollers = true
        scroll.scrollerStyle = .overlay

        let view = MKNSTextView(usingTextLayoutManager: false)
        view.isRichText = false
        view.allowsUndo = true
        view.drawsBackground = false
        view.textContainerInset = .zero
        view.textContainer?.lineFragmentPadding = 0
        view.textContainer?.widthTracksTextView = true
        view.isVerticallyResizable = true
        view.isHorizontallyResizable = false
        view.autoresizingMask = [.width]
        view.insertionPointColor = NSColor(SK.text)
        view.isAutomaticQuoteSubstitutionEnabled = false
        view.isAutomaticDashSubstitutionEnabled = false
        view.isAutomaticTextReplacementEnabled = false
        view.delegate = context.coordinator
        view.defaultParagraphStyle = Self.paragraph
        view.font = font
        view.textColor = NSColor(SK.text)
        view.string = text
        scroll.documentView = view
        apply(to: view, coordinator: context.coordinator)
        return scroll
    }

    func updateNSView(_ scroll: NSScrollView, context: Context) {
        guard let view = scroll.documentView as? MKNSTextView else { return }
        context.coordinator.parent = self
        apply(to: view, coordinator: context.coordinator)
    }

    /// The frame it is given, whatever the text: the owner sets the height.
    func sizeThatFits(_ proposal: ProposedViewSize, nsView: NSScrollView, context: Context) -> CGSize? {
        CGSize(width: proposal.width.flatMap { $0.isFinite ? $0 : nil } ?? 400,
               height: proposal.height.flatMap { $0.isFinite ? $0 : nil } ?? 109)
    }

    private func apply(to view: MKNSTextView, coordinator: Coordinator) {
        if view.string != text { view.string = text }
        if view.font != font { view.font = font }
        view.onCommit = onCommit
        view.onCancel = onCancel
        if focusRequest != coordinator.handledFocusRequest {
            coordinator.handledFocusRequest = focusRequest
            view.takeFocus()
        }
    }
}

final class MKNSTextView: NSTextView {
    var onCommit: (() -> Void)?
    var onCancel: (() -> Void)?
    private var wantsFocusWhenInWindow = false

    func takeFocus() {
        if let window {
            window.makeFirstResponder(self)
        } else {
            wantsFocusWhenInWindow = true
        }
    }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        if wantsFocusWhenInWindow, let window {
            wantsFocusWhenInWindow = false
            window.makeFirstResponder(self)
        }
    }

    private func isCommandReturn(_ event: NSEvent) -> Bool {
        (event.keyCode == 36 || event.keyCode == 76)
            && event.modifierFlags.intersection(.deviceIndependentFlagsMask).subtracting([.numericPad, .function]) == .command
    }

    override func keyDown(with event: NSEvent) {
        if event.keyCode == 53, let onCancel {
            onCancel()
        } else if isCommandReturn(event), let onCommit {
            onCommit()
        } else {
            super.keyDown(with: event)
        }
    }

    /// ⌘Return reaches a window as a key equivalent before any key-down.
    /// With the keyboard in this field, it commits this field.
    override func performKeyEquivalent(with event: NSEvent) -> Bool {
        if window?.firstResponder === self, isCommandReturn(event), let onCommit {
            onCommit()
            return true
        }
        return super.performKeyEquivalent(with: event)
    }

    // A real "\n" for every kind of Return, not AppKit's U+2028 line
    // separator, which would travel to the model inside the text.
    override func insertLineBreak(_ sender: Any?) {
        insertText("\n", replacementRange: selectedRange())
    }

    override func insertNewlineIgnoringFieldEditor(_ sender: Any?) {
        insertText("\n", replacementRange: selectedRange())
    }
}

/// Editing a message, in the reading column in place of the transcript
/// and the composer (board ParityEdit). A summary runs for pages and a
/// prompt for paragraphs, so the text gets the column's whole height. The
/// transcript stays mounted under this view; leaving returns to it where
/// it was.
struct MessageEditorPage: View {
    let message: PsmithMessage
    let model: ConversationViewModel
    @Environment(\.theme) private var theme
    @State private var text: String
    /// Only user and assistant can flip, and the choice rides into the
    /// fork at "Save and Resend".
    @State private var role: PsmithMessageRole
    @State private var focusRequest = 1

    init(message: PsmithMessage, model: ConversationViewModel) {
        self.message = message
        self.model = model
        _text = State(initialValue: message.content)
        _role = State(initialValue: message.role == .assistant ? .assistant : .user)
    }

    private var showsRolePicker: Bool { message.role == .user || message.role == .assistant }

    private var isEmpty: Bool { text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }

    private var canResend: Bool { showsRolePicker && !isEmpty && !model.isStreaming }

    private var kind: String {
        switch message.role {
        case .system: "System message"
        case .context: "Context message"
        case .compressionSummary: "Compression summary"
        default: "Message"
        }
    }

    private var hint: String {
        showsRolePicker
            ? "Return for a new line · ⌘Return to save and resend · Escape to cancel"
            : "Return for a new line · ⌘Return to save · Escape to cancel"
    }

    var body: some View {
        MKColumn {
            VStack(alignment: .leading, spacing: 10) {
                HStack(spacing: 8) {
                    if showsRolePicker {
                        SKSegmented(options: [(PsmithMessageRole.user, "User"), (.assistant, "Assistant")], selection: $role)
                    } else {
                        Text(kind).sk(12.5, weight: .semibold)
                    }
                    Spacer(minLength: 0)
                    Text("Editing · \(text.count.formatted()) character\(text.count == 1 ? "" : "s")")
                        .sk(11, SK.tertiary)
                        .monospacedDigit()
                }
                MKTextArea(text: $text, label: "Message text", focusRequest: focusRequest,
                           onCommit: commit, onCancel: cancel)
                    .frame(maxHeight: .infinity)
                HStack(spacing: 8) {
                    Text(hint).sk(11.5, SK.tertiary).lineLimit(1)
                    Spacer(minLength: 0)
                    Button("Cancel", action: cancel)
                        .skButton()
                        .keyboardShortcut(.cancelAction)
                    if showsRolePicker {
                        Button("Save") { save(thenResend: false) }
                            .skButton()
                            .disabled(isEmpty)
                        // Resend forks a new turn, which means nothing for
                        // framing rows and summaries; those save content only.
                        Button("Save and Resend") { save(thenResend: true) }
                            .skButton(.primary)
                            .keyboardShortcut(.return, modifiers: .command)
                            .disabled(!canResend)
                            .help("Save the edit and send it again as a new branch beside the original.")
                    } else {
                        Button("Save") { save(thenResend: false) }
                            .skButton(.primary)
                            .keyboardShortcut(.return, modifiers: .command)
                            .disabled(isEmpty)
                    }
                }
            }
            .padding(12)
            .background(RoundedRectangle(cornerRadius: 12).fill(theme.accent.opacity(0.08)))
            .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(theme.accent.opacity(0.45), lineWidth: 1.5))
        }
        .padding(.top, 20)
        .padding(.bottom, 16)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(theme.chrome)
    }

    private func cancel() { model.editingMessage = nil }

    /// ⌘Return: the default action, which is resend where there is one.
    private func commit() {
        if showsRolePicker {
            if canResend { save(thenResend: true) }
        } else {
            save(thenResend: false)
        }
    }

    /// Save, or save and resend. Resending a user turn forks at the user
    /// level (a sibling under the original's parent). Resending an
    /// assistant turn keeps the edit in place and chains a new reply
    /// after it, so two assistant turns in a row is intended.
    private func save(thenResend: Bool) {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        // The server refuses role writes on framing rows even when
        // unchanged, so those send content only.
        let newRole: PsmithMessageRole? = showsRolePicker ? role : nil
        let id = message.id
        let original = message
        model.editingMessage = nil
        if thenResend, newRole == .assistant {
            Task {
                await model.editMessage(id: id, content: trimmed, role: .assistant)
                await model.regenerateAssistant(parentMessageID: id)
            }
        } else if thenResend, newRole == .user {
            Task { await model.resendBeside(original, content: trimmed) }
        } else {
            Task { await model.editMessage(id: id, content: trimmed, role: newRole) }
        }
    }
}
