import Foundation
import AppKit
import Testing
@testable import PsmithMac

extension Bench {
    /// Clicks a control a few points above its middle. The Add button of
    /// an empty list field ignores a click at its exact vertical centre in
    /// this rig, and takes one anywhere else on it.
    @discardableResult
    func profilesClickAboveCentre(_ label: String, index: Int = 0, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        let end = Date().addingTimeInterval(5)
        while control(label, index: index) == nil && Date() < end { await pump(0.1) }
        guard let e = control(label, index: index), let f = frame(e) else {
            Issue.record("No control “\(label)” [\(index)]. On screen: \(labels())", sourceLocation: sourceLocation)
            return false
        }
        await click(at: CGPoint(x: f.midX, y: f.minY + f.height * 0.3))
        return true
    }

    /// Puts JSON into a multiline editor as a paste does: verbatim. Typed
    /// through the input system, a quote can come out curly when the Mac's
    /// smart quotes are on, and what parses then depends on that setting.
    func profilesTypeVerbatim(_ text: String, into view: NSTextView) async {
        view.isAutomaticQuoteSubstitutionEnabled = false
        view.isAutomaticDashSubstitutionEnabled = false
        view.isAutomaticTextReplacementEnabled = false
        await type(text, into: view)
    }

    // AppKit sliders, steppers and segmented pickers inside the shared
    // forms. A mouse press on one is tracked in a nested event loop a test
    // can't feed. An accessibility increment or press on one works, but
    // some seconds later the test process's main run loop has stopped and
    // the run ended with no result, about every other run. So a test sets
    // the control's value and sends its action, which is where a click
    // ends up.

    /// The window's controls of one class, top to bottom then left to right.
    func profilesControls<T: NSControl>(_ type: T.Type) -> [T] {
        views(type).sorted {
            let a = $0.convert($0.bounds, to: nil), b = $1.convert($1.bounds, to: nil)
            return abs(a.maxY - b.maxY) < 2 ? a.minX < b.minX : a.maxY > b.maxY
        }
    }

    func profilesSend(_ control: NSControl) async {
        _ = control.sendAction(control.action, to: control.target)
        await pump(0.3)
    }

    /// Selects the segment titled `title` in the `index`th segmented control.
    @discardableResult
    func profilesSelect(segment title: String, in index: Int, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        let all = profilesControls(NSSegmentedControl.self)
        guard all.indices.contains(index),
              let segment = (0..<all[index].segmentCount).first(where: { all[index].label(forSegment: $0) == title }) else {
            let have = all.map { c in (0..<c.segmentCount).map { c.label(forSegment: $0) ?? "" } }
            Issue.record("No segment “\(title)” in segmented control \(index). Have: \(have)", sourceLocation: sourceLocation)
            return false
        }
        all[index].selectedSegment = segment
        await profilesSend(all[index])
        return true
    }

    func profilesSegments(_ index: Int) -> [String] {
        let all = profilesControls(NSSegmentedControl.self)
        guard all.indices.contains(index) else { return [] }
        return (0..<all[index].segmentCount).map { all[index].label(forSegment: $0) ?? "" }
    }
}
