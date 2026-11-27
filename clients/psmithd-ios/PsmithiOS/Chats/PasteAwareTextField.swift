import SwiftUI
import UIKit

/// SwiftUI text input backed by `UITextView` so we can intercept
/// the standard paste action and route image-pasteboard content
/// to an `onImagePaste` callback instead of letting iOS try to
/// stringify the image and stick the file URL in the text.
///
/// Sizes itself like the SwiftUI vertical TextField it replaces:
/// auto-grows from `minHeight` to `maxHeight`, then enables
/// scrolling. The measured height is reported via the
/// `measuredHeight` binding so the parent view's layout can
/// reserve the right slot in the composer.
///
/// Placeholder is owned by the parent (overlayed Text); kept out
/// of here so the wrapper stays focused on text + paste plumbing.
struct PasteAwareTextField: UIViewRepresentable {
    @Binding var text: String
    @Binding var measuredHeight: CGFloat
    @Binding var isFocused: Bool
    var minHeight: CGFloat
    var maxHeight: CGFloat
    var onImagePaste: (Data) -> Void
    var isEnabled = true

    static func attributes(font: UIFont) -> [NSAttributedString.Key: Any] {
        let para = NSMutableParagraphStyle()
        para.minimumLineHeight = 22
        para.maximumLineHeight = 22
        return [.font: font, .paragraphStyle: para, .foregroundColor: UIColor(IK.text)]
    }

    func makeUIView(context: Context) -> InternalTextView {
        let view = InternalTextView()
        view.delegate = context.coordinator
        view.coordinator = context.coordinator
        // 16pt on 22pt lines, the composer boards' type.
        view.font = UIFontMetrics(forTextStyle: .body).scaledFont(for: .systemFont(ofSize: 16))
        view.typingAttributes = Self.attributes(font: view.font!)
        view.textColor = UIColor(IK.text)
        view.isEditable = isEnabled
        view.backgroundColor = .clear
        view.textContainerInset = .zero
        view.textContainer.lineFragmentPadding = 0
        view.isScrollEnabled = false
        view.alwaysBounceVertical = false
        view.adjustsFontForContentSizeCategory = true
        view.setContentHuggingPriority(.defaultLow, for: .horizontal)
        view.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        return view
    }

    func updateUIView(_ uiView: InternalTextView, context: Context) {
        context.coordinator.parent = self
        uiView.isEditable = isEnabled
        if uiView.text != text {
            uiView.attributedText = NSAttributedString(string: text, attributes: Self.attributes(font: uiView.font ?? .systemFont(ofSize: 16)))
            recalculateHeight(view: uiView)
        }
        // Act on a change of the binding, never on a mismatch with UIKit.
        // A tap makes the view first responder a runloop turn before the
        // binding hears of it, and an unrelated update can land in that
        // gap. Read as a mismatch, it would dismiss the keyboard.
        let coordinator = context.coordinator
        if isFocused != coordinator.lastFocusBinding {
            coordinator.lastFocusBinding = isFocused
            if isFocused, !uiView.isFirstResponder {
                DispatchQueue.main.async { uiView.becomeFirstResponder() }
            } else if !isFocused, uiView.isFirstResponder {
                DispatchQueue.main.async { uiView.resignFirstResponder() }
            }
        }
    }

    /// Width is the composer's to give, never the text's: a UITextView
    /// reports its unwrapped text width as its natural size.
    /// Height follows the text at the width offered, so a narrower phone
    /// wraps instead of clipping; past `maxHeight` the view scrolls.
    func sizeThatFits(_ proposal: ProposedViewSize, uiView: InternalTextView, context: Context) -> CGSize? {
        guard let width = proposal.width, width > 0 else { return CGSize(width: proposal.width ?? 0, height: measuredHeight) }
        let fit = uiView.sizeThatFits(CGSize(width: width, height: .greatestFiniteMagnitude)).height
        let shouldScroll = fit > maxHeight
        if uiView.isScrollEnabled != shouldScroll { uiView.isScrollEnabled = shouldScroll }
        return CGSize(width: width, height: min(max(fit, minHeight), maxHeight))
    }

    func makeCoordinator() -> Coordinator {
        Coordinator(parent: self)
    }

    fileprivate func recalculateHeight(view: UITextView) {
        let width = view.bounds.width > 0 ? view.bounds.width : view.intrinsicContentSize.width
        let size = view.sizeThatFits(CGSize(width: width, height: .greatestFiniteMagnitude))
        let bounded = min(max(size.height, minHeight), maxHeight)
        // Flip scrolling on once we hit the cap, off below it —
        // matches the SwiftUI `.lineLimit(1...8)` behavior the
        // composer used previously (grow up to N lines, then
        // start scrolling internally).
        let shouldScroll = size.height > maxHeight
        if view.isScrollEnabled != shouldScroll {
            view.isScrollEnabled = shouldScroll
        }
        if abs(measuredHeight - bounded) > 0.5 {
            DispatchQueue.main.async { measuredHeight = bounded }
        }
    }

    final class Coordinator: NSObject, UITextViewDelegate {
        var parent: PasteAwareTextField
        /// The focus binding as `updateUIView` last saw it.
        var lastFocusBinding = false

        init(parent: PasteAwareTextField) {
            self.parent = parent
        }

        func textViewDidChange(_ textView: UITextView) {
            parent.text = textView.text
            parent.recalculateHeight(view: textView)
        }

        func textViewDidBeginEditing(_ textView: UITextView) {
            if !parent.isFocused {
                DispatchQueue.main.async { self.parent.isFocused = true }
            }
        }

        func textViewDidEndEditing(_ textView: UITextView) {
            if parent.isFocused {
                DispatchQueue.main.async { self.parent.isFocused = false }
            }
        }

        @MainActor
        fileprivate func handleImagePaste(_ data: Data) {
            parent.onImagePaste(data)
        }
    }

    /// UITextView subclass that overrides `paste(_:)` to peel
    /// off images from the system pasteboard. Text paste falls
    /// through to the default UIKit behavior.
    final class InternalTextView: UITextView {
        weak var coordinator: Coordinator?

        override func canPerformAction(_ action: Selector, withSender sender: Any?) -> Bool {
            // Surface "Paste" in the edit menu whenever there's
            // either text OR an image on the clipboard. UIKit's
            // default only enables it for matching mime types
            // (text-in-text-view) — without this override the
            // long-press Paste item is hidden when only an image
            // is on the board, leaving the user with no way to
            // invoke our paste handler.
            if action == #selector(UIResponderStandardEditActions.paste(_:)) {
                if UIPasteboard.general.hasImages || UIPasteboard.general.hasStrings {
                    return true
                }
            }
            return super.canPerformAction(action, withSender: sender)
        }

        override func paste(_ sender: Any?) {
            if let image = UIPasteboard.general.image,
               let data = image.jpegData(compressionQuality: 0.92) {
                Task { @MainActor in
                    self.coordinator?.handleImagePaste(data)
                }
                return
            }
            super.paste(sender)
        }
    }
}
