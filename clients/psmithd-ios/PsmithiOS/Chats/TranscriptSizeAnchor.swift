import SwiftUI
import UIKit

/// Keeps the transcript where it is when its content changes height.
///
/// The transcript is inverted: content grows at offset 0, the newest
/// edge. A scroll view left alone keeps its offset through a size
/// change, which at the newest edge is the follow (new text pushes the
/// transcript up) and anywhere else drags whatever the user is reading
/// along with every streamed line. While `hold` is true this moves the
/// offset by exactly the height change, inside the scroll view's own
/// content-size update, so what's on screen doesn't move and the growth
/// lands below the fold. No scroll command, no held `ScrollPosition`,
/// no frame in between.
///
/// It sits in the scroll content's background so it can find the
/// enclosing `UIScrollView`. SwiftUI's own
/// `defaultScrollAnchor(_:for: .sizeChanges)` was measured to do nothing
/// on this scroll view (per-frame probe, 2026-12-10).
struct TranscriptSizeAnchor: UIViewRepresentable {
    var hold: Bool

    func makeCoordinator() -> Coordinator { Coordinator() }

    func makeUIView(context: Context) -> Probe {
        let v = Probe()
        v.coordinator = context.coordinator
        v.isUserInteractionEnabled = false
        return v
    }

    func updateUIView(_ view: Probe, context: Context) {
        context.coordinator.hold = hold
    }

    final class Probe: UIView {
        weak var coordinator: Coordinator?
        override func didMoveToWindow() {
            super.didMoveToWindow()
            coordinator?.attach(from: self)
        }
    }

    @MainActor
    final class Coordinator: NSObject {
        var hold = false
        private weak var scroll: UIScrollView?
        private var observation: NSKeyValueObservation?
        private var lastHeight: CGFloat = 0

        func attach(from view: UIView) {
            var v = view.superview
            while let s = v, !(s is UIScrollView) { v = s.superview }
            guard let s = v as? UIScrollView, s !== scroll else { return }
            scroll = s
            lastHeight = s.contentSize.height
            observation = s.observe(\.contentSize, options: [.new]) { [weak self] s, _ in
                MainActor.assumeIsolated { self?.sizeChanged(s) }
            }
        }

        private func sizeChanged(_ s: UIScrollView) {
            let height = s.contentSize.height
            let delta = height - lastHeight
            lastHeight = height
            guard hold, delta != 0 else { return }
            // Never past the newest edge: content that shrinks under a
            // viewport near it comes to rest there.
            let y = max(-s.adjustedContentInset.top, s.contentOffset.y + delta)
            if y != s.contentOffset.y { s.contentOffset.y = y }
        }
    }
}
