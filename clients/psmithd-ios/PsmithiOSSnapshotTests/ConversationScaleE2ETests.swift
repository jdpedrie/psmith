import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
import PsmithKit
import Darwin

/// The conversation screen at the size of a long-lived conversation:
/// `PSMITH_SCROLL_TURNS` turns of about 1,300 words each (200 turns is
/// 400 messages). Each phase a person would feel is timed by the gaps
/// between display frames: opening, flinging through history, typing,
/// and a streamed reply.
@MainActor
final class ConversationScaleE2ETests: E2ETestCase {
    /// Timed without an accessibility client. The shared end-to-end setup
    /// turns automation on so tests can find controls by label, and with
    /// it SwiftUI keeps an accessibility tree for every row: at 400
    /// messages that tree costs seconds per update once anything reads it
    /// (profiled 2026-12-10), which is VoiceOver's cost, not the screen's.
    /// Everything here is driven by synthesized touches and the view
    /// model, so nothing reads that tree.
    override class func setUp() {
        super.setUp()
        setAutomation(false)
    }

    override class func tearDown() {
        setAutomation(true)
        super.tearDown()
    }

    private static func setAutomation(_ on: Bool) {
        if let lib = dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW),
           let sym = dlsym(lib, "_AXSSetAutomationEnabled") {
            typealias SetEnabled = @convention(c) (Int32) -> Void
            unsafeBitCast(sym, to: SetEnabled.self)(on ? 1 : 0)
        }
    }

    private var turns: Int { Int(ProcessInfo.processInfo.environment["PSMITH_SCROLL_TURNS"] ?? "") ?? 3 }

    struct Phase {
        let name: String
        let seconds: TimeInterval
        let gaps: [Double]
        var worst: Double { gaps.max() ?? 0 }
        func over(_ ms: Double) -> Int { gaps.filter { $0 > ms }.count }
        var line: String {
            let s = gaps.sorted()
            func q(_ p: Double) -> Double { s.isEmpty ? 0 : s[min(s.count - 1, Int(Double(s.count) * p))] }
            return String(format: "%@: %.1fs frames=%d p50=%.0fms p90=%.0fms p99=%.0fms worst=%.0fms over34=%d over100=%d",
                          name, seconds, gaps.count, q(0.5), q(0.9), q(0.99), worst, over(34), over(100))
        }
    }

    /// Frame gaps, in milliseconds, between two points on the probe's
    /// clock.
    private func phase(_ name: String, _ probe: TranscriptFrameProbe, from: TimeInterval, to: TimeInterval) -> Phase {
        Phase(name: name, seconds: to - from, gaps: probe.frames.filter { $0.t > from && $0.t <= to }.map { $0.gap * 1000 })
    }

    private func transcriptScroll(_ w: UIWindow) -> UIScrollView? {
        var best: UIScrollView?
        func walk(_ v: UIView) {
            if let s = v as? UIScrollView, s.bounds.height > (best?.bounds.height ?? 100) { best = s }
            v.subviews.forEach(walk)
        }
        walk(w)
        return best
    }

    private func outDir() -> URL {
        let root = ProcessInfo.processInfo.environment["PSMITH_SNAP_OUT"] ?? NSTemporaryDirectory()
        let dir = URL(fileURLWithPath: root).appendingPathComponent("e2e").appendingPathComponent("scale-\(turns)")
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    /// The budgets, in one place. A frame is 16.7ms; one over 100ms is a
    /// stall a person sees.
    private var enforce: Bool { ProcessInfo.processInfo.environment["PSMITH_SCALE_MEASURE_ONLY"] == nil }

    func testALongConversationStaysResponsive() async throws {
        let (app, convos, seeded) = try await signedIn()
        let conv = try await makeConversation(app, seeded, title: "Scale")
        for i in 0..<turns {
            try await seedTurn(app, conv, "heavy filler \(i) " + String(repeating: "q", count: i % 7), timeout: 30)
        }
        await convos.refresh()
        let dir = outDir()
        try? "\(ProcessInfo.processInfo.processIdentifier)".write(to: dir.appendingPathComponent("pid"), atomically: true, encoding: .utf8)
        var report: [String] = ["turns=\(turns)"]
        func mark(_ s: String) {
            report.append(s)
            try? report.joined(separator: "\n").write(to: dir.appendingPathComponent("report.txt"), atomically: true, encoding: .utf8)
        }

        // Opening: from the push to a loaded, laid-out transcript.
        let t0 = CACurrentMediaTime()
        let w = mountStack(.conversation(conv), app: app, convos: convos)
        await waitFor("the conversation never loaded", timeout: 120) {
            built.last.map { !$0.0.loading && $0.0.hasLoadedFromServer && $0.0.messages.count >= turns * 2 } ?? false
        }
        var scroll = transcriptScroll(w)
        let end = Date().addingTimeInterval(60)
        while (scroll?.contentSize.height ?? 0) < 1000 && Date() < end {
            try? await Task.sleep(nanoseconds: 20_000_000)
            scroll = transcriptScroll(w)
        }
        let opened = CACurrentMediaTime() - t0
        mark(String(format: "open: %.2fs to a laid-out transcript (content %.0fpt)", opened, scroll?.contentSize.height ?? 0))
        guard let scroll else { return XCTFail("no transcript scroll view") }
        let (vm, ui) = built.last!
        let probe = TranscriptFrameProbe(scroll: scroll, model: vm)
        probe.begin()
        defer { probe.end() }
        await spin(3)
        let idle = phase("idle after open", probe, from: 0.5, to: probe.now)
        mark(idle.line)

        // Flinging back through history and coming back.
        guard let finger = TouchSynth(window: w) else { throw XCTSkip("no touch synthesis on this runtime") }
        var a = probe.now
        for _ in 0..<4 {
            await finger.drag(from: CGPoint(x: 195, y: 250), to: CGPoint(x: 195, y: 600), duration: 0.12, hold: 0)
            await spin(1.2)
        }
        let fling = phase("four flings up", probe, from: a, to: probe.now)
        mark(fling.line + String(format: " travelled=%.0fpt", scroll.contentOffset.y))
        a = probe.now
        await finger.drag(from: CGPoint(x: 195, y: 300), to: CGPoint(x: 195, y: 500), duration: 2, hold: 0.2)
        let drag = phase("slow drag", probe, from: a, to: probe.now)
        mark(drag.line)
        // Typing a message, a character at a time.
        a = probe.now
        var typed = ""
        for ch in "a question typed at an ordinary pace" {
            typed.append(ch)
            vm.draft = typed
            try? await Task.sleep(nanoseconds: 60_000_000)
        }
        let typing = phase("typing 36 characters", probe, from: a, to: probe.now)
        mark(typing.line)

        // A streamed reply.
        vm.draft = "count for the probe"
        a = probe.now
        Composer(model: vm, ui: ui).send()
        await waitFor("the reply never started", timeout: 30) { vm.isStreaming }
        let started = probe.now
        mark(String(format: "send to first streaming frame: %.2fs", started - a))
        await waitFor("the reply never finished", timeout: 120) { !vm.isStreaming }
        let streamed = phase("streaming", probe, from: started, to: probe.now)
        mark(streamed.line)
        a = probe.now
        await spin(3)
        let settle = phase("after the terminal", probe, from: a, to: probe.now)
        mark(settle.line)
        probe.end()
        try? probe.csv().write(to: dir.appendingPathComponent("frames.csv"), atomically: true, encoding: .utf8)
        print("SCALE-REPORT\n" + report.joined(separator: "\n"))

        guard enforce else { return }
        // Budgets with room for a busy simulator. What they have to catch:
        // before the fix a 400-message stream spent over half its time in
        // 170ms stalls (119 of them in 33s, 737 frames drawn of 2,000).
        XCTAssertLessThanOrEqual(fling.over(100), 1, "flinging stalled: \(fling.line)")
        XCTAssertEqual(drag.over(100), 0, "dragging stalled: \(drag.line)")
        XCTAssertEqual(typing.over(100), 0, "typing stalled: \(typing.line)")
        XCTAssertLessThanOrEqual(streamed.over(100), 10, "the stream stalled: \(streamed.line)")
        XCTAssertGreaterThan(Double(streamed.gaps.count), streamed.seconds * 60 * 0.6,
                             "the stream drew fewer than six frames in ten: \(streamed.line)")
    }
}
