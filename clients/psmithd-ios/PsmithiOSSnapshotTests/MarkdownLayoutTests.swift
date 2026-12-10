import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
import PsmithKit
import PsmithUI

/// How a reply's markdown is laid out on iOS, measured from the real row
/// body: the rhythm of a list and the width of a table.
@MainActor
final class MarkdownLayoutTests: XCTestCase {
    private let width: CGFloat = 370

    /// A reply body as the transcript sets it: 16pt type on 23pt lines.
    private func body(_ markdown: String) -> some View {
        ChunkedMarkdownText(markdown)
            .environment(\.fontScale, 16.0 / 17)
            .lineSpacing(16 * 1.4375 - 16 * 1.193)
            .environment(\.markdownTextSelectable, false)
            .foregroundStyle(Color.white)
            .frame(width: width, alignment: .leading)
    }

    private func host<V: View>(_ view: V) -> UIHostingController<V> {
        let h = UIHostingController(rootView: view)
        h.view.frame = CGRect(x: 0, y: 0, width: width, height: 2000)
        h.view.layoutIfNeeded()
        return h
    }

    private var windows: [UIWindow] = []

    override func tearDown() {
        windows.forEach { $0.isHidden = true }
        windows = []
        super.tearDown()
    }

    /// The table's horizontal scroller, from a body mounted in a window.
    private func tableScroll(_ markdown: String) async -> UIScrollView? {
        let h = host(body(markdown).frame(height: 1200, alignment: .topLeading))
        let w = UIWindow(frame: CGRect(x: 0, y: 0, width: width, height: 1200))
        w.rootViewController = h
        w.isHidden = false
        windows.append(w)
        try? await Task.sleep(nanoseconds: 150_000_000)
        w.layoutIfNeeded()
        var scroll: UIScrollView?
        func walk(_ v: UIView) {
            if let s = v as? UIScrollView, scroll == nil { scroll = s }
            v.subviews.forEach(walk)
        }
        walk(w)
        scroll?.layoutIfNeeded()
        return scroll
    }

    /// Mounted, and measured after a beat: the markdown view applies its
    /// block margins from a preference, a layout pass after the first.
    private func height(_ markdown: String) async -> CGFloat {
        let h = host(body(markdown))
        let w = UIWindow(frame: CGRect(x: 0, y: 0, width: width, height: 1200))
        w.rootViewController = h
        w.isHidden = false
        windows.append(w)
        try? await Task.sleep(nanoseconds: 150_000_000)
        w.layoutIfNeeded()
        return h.sizeThatFits(in: CGSize(width: width, height: .greatestFiniteMagnitude)).height
    }

    private func snapshot<V: View>(_ view: V, _ name: String, height: CGFloat) async {
        guard let out = ProcessInfo.processInfo.environment["PSMITH_SNAP_OUT"] else { return }
        let h = host(view.frame(width: width, height: height, alignment: .topLeading).background(Color.black).environment(\.colorScheme, .dark))
        h.view.frame = CGRect(x: 0, y: 0, width: width, height: height)
        let w = UIWindow(frame: h.view.frame)
        w.rootViewController = h
        w.isHidden = false
        try? await Task.sleep(nanoseconds: 300_000_000)
        w.layoutIfNeeded()
        let img = UIGraphicsImageRenderer(bounds: h.view.bounds).image { _ in h.view.drawHierarchy(in: h.view.bounds, afterScreenUpdates: true) }
        try? FileManager.default.createDirectory(atPath: out, withIntermediateDirectories: true)
        try? img.pngData()?.write(to: URL(fileURLWithPath: out).appendingPathComponent(name + ".png"))
        w.isHidden = true
    }

    /// Two lines are two lines: a bullet that wraps onto a second line is
    /// as tall as two one-line bullets. Before, wrapped lines sat on the
    /// row's 23pt rhythm and separate bullets on the font's 19pt one, so a
    /// list with both looked unevenly spaced.
    func testAWrappedBulletIsAsTallAsTwoShortOnes() async {
        let two = await height("- Possession without legitimacy.\n- The fear of being seen.")
        let wrapped = await height("- The gap between blunt reality and polite illusion and more.")
        let one = await height("- The fear of being seen.")
        XCTAssertGreaterThan(wrapped, one + 15, "the long bullet didn't wrap at this width; the test proves nothing")
        XCTAssertEqual(two, wrapped, accuracy: 1, "two one-line bullets are \(two)pt and one two-line bullet is \(wrapped)pt")
    }

    /// The same inside a nested list, which is where it was reported.
    func testNestedBulletsKeepTheSameRhythm() async {
        let two = await height("- Core themes:\n  - Kindness that leaves no room.\n  - Possession without legitimacy.")
        let wrapped = await height("- Core themes:\n  - Violence as both profession and the object of attraction.")
        XCTAssertEqual(two, wrapped, accuracy: 1, "nested: two one-line bullets are \(two)pt and one two-line bullet is \(wrapped)pt")
    }

    private let wideTable = """
    | Character | What they want | What stands in the way |
    |---|---|---|
    | Mara | To be left alone long enough to finish the work she was hired for without being thanked for it | Everyone's gratitude, which arrives as a new obligation every single morning |
    | Tobias | Short | A second cell with a long sentence that should wrap inside its column and not run off to the right forever |
    """

    /// A table's column is capped at a readable width and its text wraps
    /// inside it. The table may still be wider than the screen (it scrolls
    /// sideways), but no column is a single endless line.
    func testATablesColumnsWrapAtAReadableWidth() async throws {
        let found = await tableScroll(wideTable)
        let table = try XCTUnwrap(found, "the table isn't in a horizontal scroller")
        let content = table.contentSize
        // Three columns, each at most 260pt plus its padding.
        XCTAssertLessThan(content.width, 3 * 290, "the table is \(content.width)pt wide: its long cells aren't wrapping")
        XCTAssertGreaterThan(content.width, width, "this table should still be wider than the screen and scroll")
        XCTAssertGreaterThan(content.height, 150, "the table is \(content.height)pt tall: its long cells are on one line")
        XCTAssertEqual(table.frame.width, width, accuracy: 1, "the table's strip is wider than the message")
    }

    /// A small table stays its natural size.
    func testASmallTableIsNotStretched() async throws {
        let found = await tableScroll("| A | B |\n|---|---|\n| one | two |")
        let table = try XCTUnwrap(found)
        XCTAssertLessThan(table.contentSize.width, 200, "a two-word table is \(table.contentSize.width)pt wide")
    }

    func testRenderForTheEye() async {
        await snapshot(body("- **Core Themes:**\n  - The gap between blunt reality and polite illusion.\n  - Competence and the discomfort it provokes.\n  - Kindness that leaves no room.\n  - Faith and public image versus appetite.\n  - Violence as both profession and object of attraction.\n  - The fear of being seen.\n\n" + wideTable), "markdown-layout", height: 700)
    }
}
