import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS

/// More ways to drive a mounted view through what UIKit and the
/// accessibility tree expose: sliders, switches, typed text, and controls
/// found by part of their label.
@MainActor
extension IKEventHost {
    /// Every visible view and accessibility element in the window.
    func axElements() -> [NSObject] {
        var out: [NSObject] = []
        var queue: [NSObject] = [window]
        var seen = Set<ObjectIdentifier>()
        while let node = queue.popLast() {
            guard seen.insert(ObjectIdentifier(node)).inserted else { continue }
            if let view = node as? UIView, view.isHidden || view.alpha == 0 { continue }
            out.append(node)
            if let view = node as? UIView { queue.append(contentsOf: view.subviews) }
            if let els = node.accessibilityElements as? [NSObject] { queue.append(contentsOf: els) }
            let n = node.accessibilityElementCount()
            if n != NSNotFound, n > 0 {
                for i in 0..<n { if let e = node.accessibilityElement(at: i) as? NSObject { queue.append(e) } }
            }
        }
        return out
    }

    func element(_ label: String) -> NSObject? {
        axElements().first { $0.isAccessibilityElement && $0.accessibilityLabel == label }
    }

    func element(containing part: String) -> NSObject? {
        axElements().first { $0.isAccessibilityElement && ($0.accessibilityLabel ?? "").contains(part) }
    }

    func hasText(_ part: String) -> Bool { labels().contains { $0.contains(part) } }

    /// The accessibility value of the element with this label.
    func value(of label: String) -> String? { element(label)?.accessibilityValue }

    /// Accessibility values of every element with this label. A menu
    /// carries its title as the label and what it shows as the value.
    func values(of label: String) -> [String] {
        axElements().filter { $0.isAccessibilityElement && $0.accessibilityLabel == label }.compactMap(\.accessibilityValue)
    }

    /// Text views top to bottom, as the page lays them out.
    func textViewsInOrder() -> [UITextView] {
        textViews().sorted { $0.convert($0.bounds, to: window).minY < $1.convert($1.bounds, to: window).minY }
    }

    @discardableResult
    func press(containing part: String, file: StaticString = #filePath, line: UInt = #line) -> Bool {
        guard let match = element(containing: part) else {
            XCTFail("No control containing “\(part)”. Have: \(labels())", file: file, line: line)
            return false
        }
        let ok = match.accessibilityActivate()
        settle()
        return ok
    }

    /// Steps an adjustable control (a slider) up or down, as a VoiceOver
    /// swipe does.
    func adjust(_ label: String, up: Bool, times: Int = 1, file: StaticString = #filePath, line: UInt = #line) {
        for _ in 0..<times {
            guard let match = element(label) else {
                XCTFail("No adjustable control labelled “\(label)”. Have: \(labels())", file: file, line: line)
                return
            }
            if up { match.accessibilityIncrement() } else { match.accessibilityDecrement() }
            settle()
        }
    }

    func textFields() -> [UITextField] { axElements().compactMap { $0 as? UITextField } }
    func textViews() -> [UITextView] { axElements().compactMap { $0 as? UITextView } }

    func field(placeholder: String) -> UITextField? { textFields().first { $0.placeholder == placeholder } }
    func field(holding text: String) -> UITextField? { textFields().first { $0.text == text } }

    /// Replaces a field's text the way typing does, so SwiftUI's binding
    /// sees the edit.
    func type(_ text: String, into field: UITextField) {
        field.becomeFirstResponder()
        field.selectAll(nil)
        field.text = ""
        field.sendActions(for: .editingChanged)
        field.insertText(text)
        settle()
    }

    func type(_ text: String, into view: UITextView) {
        view.becomeFirstResponder()
        view.text = ""
        view.insertText(text)
        view.delegate?.textViewDidChange?(view)
        settle()
    }

    /// Submits a field as the keyboard's return key does.
    func submit(_ field: UITextField) {
        _ = field.delegate?.textFieldShouldReturn?(field)
        field.sendActions(for: .editingDidEndOnExit)
        settle()
    }
}

/// Polls until `done` holds, suspending between looks so main-actor work
/// the view started (its `.task`, a button's `Task`) can run.
@MainActor
@discardableResult
func waitUntil(_ what: String = "", timeout: TimeInterval = 4, file: StaticString = #filePath, line: UInt = #line,
                _ done: () -> Bool) async -> Bool {
    let end = Date().addingTimeInterval(timeout)
    while !done() && Date() < end { try? await Task.sleep(for: .milliseconds(20)) }
    let ok = done()
    if !what.isEmpty { XCTAssertTrue(ok, what, file: file, line: line) }
    return ok
}
