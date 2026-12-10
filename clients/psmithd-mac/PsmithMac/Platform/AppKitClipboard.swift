import AppKit
import PsmithKit

/// AppKit-backed `Clipboard`. Wraps `NSPasteboard.general` so the rest
/// of the app can stay AppKit-free. `clearContents()` precedes
/// `setString` to evict any previous types (rich text, URLs) that
/// might otherwise survive when the next paste resolves type
/// preference order.
struct AppKitClipboard: Clipboard {
    var pasteboardName: NSPasteboard.Name = .general

    func write(_ text: String) {
        let pb = NSPasteboard(name: pasteboardName)
        pb.clearContents()
        pb.setString(text, forType: .string)
    }

    func read() -> String? {
        NSPasteboard(name: pasteboardName).string(forType: .string)
    }
}
