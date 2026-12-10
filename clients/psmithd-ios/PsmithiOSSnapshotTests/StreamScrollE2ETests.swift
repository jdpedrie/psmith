import SwiftUI
import UIKit
import Vision
import XCTest
@testable import PsmithiOS
import PsmithKit

/// Samples the transcript once per display frame while a reply streams.
/// Scroll bugs live between frames, so the record is numbers per frame
/// (offset, content height, the gap since the last frame) and never a
/// picture taken afterwards.
@MainActor
final class TranscriptFrameProbe: NSObject {
    struct Frame {
        let t: TimeInterval
        let gap: TimeInterval
        let offset: CGFloat
        let content: CGFloat
        let viewport: CGFloat
        let live: Int
        let streaming: Bool
        let tracking: Bool
    }

    private(set) var frames: [Frame] = []
    private var link: CADisplayLink?
    private var last: CFTimeInterval = 0
    private var start: CFTimeInterval = 0
    private let scroll: UIScrollView
    private let model: ConversationViewModel

    init(scroll: UIScrollView, model: ConversationViewModel) {
        self.scroll = scroll
        self.model = model
    }

    func begin() {
        start = CACurrentMediaTime()
        last = start
        let l = CADisplayLink(target: self, selector: #selector(tick))
        l.add(to: .main, forMode: .common)
        link = l
    }

    func end() {
        link?.invalidate()
        link = nil
    }

    var now: TimeInterval { CACurrentMediaTime() - start }

    @objc private func tick() {
        let t = CACurrentMediaTime()
        frames.append(Frame(t: t - start, gap: t - last, offset: scroll.contentOffset.y,
                            content: scroll.contentSize.height, viewport: scroll.bounds.height,
                            live: model.streamingText.count, streaming: model.isStreaming,
                            tracking: scroll.isTracking || scroll.isDecelerating))
        last = t
    }

    func csv() -> String {
        (["t,gap_ms,offset,content,viewport,live,streaming,tracking"] + frames.map {
            String(format: "%.3f,%.1f,%.1f,%.1f,%.1f,%d,%d,%d", $0.t, $0.gap * 1000, $0.offset, $0.content,
                   $0.viewport, $0.live, $0.streaming ? 1 : 0, $0.tracking ? 1 : 0)
        }).joined(separator: "\n")
    }
}

/// How a streaming reply moves the transcript, measured frame by frame
/// against a real server and the fake model's "count" reply (numbered
/// words, one per chunk, so any sample says how far the screen has got).
@MainActor
final class StreamScrollE2ETests: E2ETestCase {
    /// Seeded history turns, from the environment so one test body covers
    /// a short conversation and a 400-message one.
    private var historyTurns: Int {
        Int(ProcessInfo.processInfo.environment["PSMITH_SCROLL_TURNS"] ?? "") ?? 3
    }

    private func outDir(_ name: String) -> URL {
        let root = ProcessInfo.processInfo.environment["PSMITH_SNAP_OUT"] ?? NSTemporaryDirectory()
        let dir = URL(fileURLWithPath: root).appendingPathComponent("e2e").appendingPathComponent(name)
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    /// The transcript's scroll view: the tallest one in the window.
    func transcriptScroll(_ w: UIWindow) -> UIScrollView? {
        var best: UIScrollView?
        func walk(_ v: UIView) {
            if let s = v as? UIScrollView, s.bounds.height > (best?.bounds.height ?? 100) { best = s }
            v.subviews.forEach(walk)
        }
        walk(w)
        return best
    }

    /// The numbered words on screen right now, with where each sits
    /// (window points, y down), read back off the rendered window.
    struct SeenWord: Sendable { let index: Int; let top: CGFloat; let bottom: CGFloat }

    /// The render happens here; the recognition runs off the main actor
    /// so the probe's frame gaps stay the app's own.
    func seenWords(_ w: UIWindow) async -> [SeenWord] {
        let image = UIGraphicsImageRenderer(bounds: w.bounds).image { _ in
            w.drawHierarchy(in: w.bounds, afterScreenUpdates: false)
        }
        guard let cg = image.cgImage else { return [] }
        let h = w.bounds.height
        return await Task.detached(priority: .userInitiated) {
            let request = VNRecognizeTextRequest()
            request.recognitionLevel = .accurate
            request.usesLanguageCorrection = false
            try? VNImageRequestHandler(cgImage: cg).perform([request])
            var out: [SeenWord] = []
            for obs in request.results ?? [] {
                guard let text = obs.topCandidates(1).first?.string else { continue }
                let box = obs.boundingBox
                for token in text.split(whereSeparator: { !$0.isLetter && !$0.isNumber }) {
                    guard token.count == 4, token.first == "w" || token.first == "W", let n = Int(token.dropFirst()) else { continue }
                    out.append(SeenWord(index: n, top: (1 - box.maxY) * h, bottom: (1 - box.minY) * h))
                }
            }
            return out
        }.value
    }

    private func receivedMax(_ text: String) -> Int {
        var best = -1
        for token in text.split(whereSeparator: { $0 == " " || $0 == "\n" }) where token.count == 4 && token.first == "w" {
            if let n = Int(token.dropFirst()) { best = max(best, n) }
        }
        return best
    }

    private func seedHistory(_ app: AppModel, _ conv: PsmithConversation) async throws {
        for i in 0..<historyTurns {
            try await seedTurn(app, conv, "heavy filler \(i) " + String(repeating: "q", count: i % 7), timeout: 30)
        }
    }

    struct Run {
        let frames: [TranscriptFrameProbe.Frame]
        /// (time, lowest numbered word seen, its top edge in window points)
        let firstWord: [(t: TimeInterval, index: Int, top: CGFloat)]
        let dir: URL
        let window: UIWindow
        let scroll: UIScrollView
    }

    /// Opens a conversation with seeded history, sends the "count" prompt
    /// and records every frame until three seconds after the reply
    /// settles. `during` runs once the stream has started.
    func streamCount(name: String, clock: ((@escaping () -> TimeInterval) -> Void)? = nil,
                     during: ((UIWindow, UIScrollView, ConversationViewModel) async -> Void)? = nil) async throws -> Run {
        let (app, convos, seeded) = try await signedIn()
        let conv = try await makeConversation(app, seeded, title: "Scroll probe")
        try await seedHistory(app, conv)
        await convos.refresh()
        let w = mountStack(.conversation(conv), app: app, convos: convos)
        await waitFor("the conversation never loaded", timeout: 60) {
            built.last.map { !$0.0.loading && $0.0.hasLoadedFromServer && $0.0.messages.count >= historyTurns * 2 } ?? false
        }
        await spin(1.5)
        let (vm, ui) = built.last!
        guard let scroll = transcriptScroll(w) else { throw XCTSkip("no transcript scroll view") }
        let dir = outDir("\(name)-\(historyTurns)")
        let probe = TranscriptFrameProbe(scroll: scroll, model: vm)
        probe.begin()
        defer { probe.end() }
        clock?({ probe.now })

        vm.draft = "count for the probe"
        Composer(model: vm, ui: ui).send()
        var words: [String] = []
        var firstWord: [(t: TimeInterval, index: Int, top: CGFloat)] = []
        var sawStream = false
        var ranDuring = false
        let deadline = Date().addingTimeInterval(120)
        var settledAt: Date?
        let ocr = ProcessInfo.processInfo.environment["PSMITH_SCROLL_NO_OCR"] == nil
        while Date() < deadline {
            if vm.isStreaming || probe.frames.contains(where: \.streaming) { sawStream = true }
            if sawStream, !ranDuring, let during {
                ranDuring = true
                Task { @MainActor in await during(w, scroll, vm) }
            }
            // Stamped when the frame is taken, not when the reading of it
            // comes back.
            let shotAt = probe.now
            let seen = ocr ? await seenWords(w) : []
            let lo = seen.map(\.index).min() ?? -1, hi = seen.map(\.index).max() ?? -1
            let hiBottom = seen.filter { $0.index == hi }.map(\.bottom).max() ?? -1
            let loTop = seen.filter { $0.index == lo }.map(\.top).min() ?? -1
            if lo >= 0 { firstWord.append((shotAt, lo, loTop)) }
            words.append(String(format: "t=%.2f streaming=%d received=%d seen=%d..%d firstTop=%.0f lastBottom=%.0f offset=%.1f content=%.1f",
                                shotAt, vm.isStreaming ? 1 : 0, receivedMax(vm.streamingText), lo, hi, loTop, hiBottom,
                                scroll.contentOffset.y, scroll.contentSize.height))
            if sawStream && !vm.isStreaming {
                if settledAt == nil { settledAt = Date() }
                if Date().timeIntervalSince(settledAt!) > 3 { break }
            }
            try? await Task.sleep(nanoseconds: 150_000_000)
        }
        probe.end()
        let shot = UIGraphicsImageRenderer(bounds: w.bounds).image { _ in w.drawHierarchy(in: w.bounds, afterScreenUpdates: true) }
        try? shot.pngData()?.write(to: dir.appendingPathComponent("end.png"))
        try probe.csv().write(to: dir.appendingPathComponent("frames.csv"), atomically: true, encoding: .utf8)
        try words.joined(separator: "\n").write(to: dir.appendingPathComponent("words.txt"), atomically: true, encoding: .utf8)
        XCTAssertNotNil(settledAt, "the reply never finished. \(state())")
        print("STREAM-PROBE out=\(dir.path) frames=\(probe.frames.count)")
        return Run(frames: probe.frames, firstWord: firstWord, dir: dir, window: w, scroll: scroll)
    }

    /// The top edge, in window points, of the line of text on screen that
    /// contains `needle`.
    private func lineTop(_ w: UIWindow, containing needle: String) async -> CGFloat? {
        let image = UIGraphicsImageRenderer(bounds: w.bounds).image { _ in
            w.drawHierarchy(in: w.bounds, afterScreenUpdates: true)
        }
        guard let cg = image.cgImage else { return nil }
        let h = w.bounds.height
        return await Task.detached(priority: .userInitiated) {
            let request = VNRecognizeTextRequest()
            request.recognitionLevel = .accurate
            request.usesLanguageCorrection = false
            try? VNImageRequestHandler(cgImage: cg).perform([request])
            for obs in request.results ?? [] {
                if let text = obs.topCandidates(1).first?.string, text.lowercased().contains(needle) {
                    return (1 - obs.boundingBox.maxY) * h
                }
            }
            return nil
        }.value
    }

    private func navigationBarBottom(_ w: UIWindow) -> CGFloat? {
        var found: CGFloat?
        func walk(_ v: UIView) {
            if let bar = v as? UINavigationBar, !bar.isHidden { found = bar.convert(bar.bounds, to: w).maxY }
            v.subviews.forEach(walk)
        }
        walk(w)
        return found
    }

    /// Where the transcript rests: the newest edge, above the composer.
    private func restOffset(_ scroll: UIScrollView) -> CGFloat { -scroll.adjustedContentInset.top }

    /// A reply taller than the screen, nobody touching it. The transcript
    /// follows until the reply's first line reaches the top, then that
    /// line holds there, through the end of the stream and after, while
    /// the rest of the reply keeps arriving below the fold as real,
    /// scrollable content.
    func testALongReplyParksAtItsTopAndKeepsGrowingBelowTheFold() async throws {
        let run = try await streamCount(name: "stream-park")
        let rest = restOffset(run.scroll)
        let streaming = run.frames.filter(\.streaming)
        guard streaming.count > 10 else { return XCTFail("no stream recorded") }

        // The tail arrives as it streams: the content never stops growing
        // for long while words are still coming in. (The count reply adds
        // a line about every 0.6s.)
        var frozenSince = streaming[0].t, longest: TimeInterval = 0, lastContent = streaming[0].content
        for f in streaming {
            if f.content != lastContent { lastContent = f.content; frozenSince = f.t }
            longest = max(longest, f.t - frozenSince)
        }
        XCTAssertLessThan(longest, 2.5, "the reply stopped growing for \(longest)s mid-stream: its tail was held back. \(run.dir.path)")

        // Follow, then park: the viewport leaves the newest edge once, when
        // the reply outgrows the screen.
        guard let park = run.frames.firstIndex(where: { $0.streaming && $0.offset > rest + 4 }) else {
            return XCTFail("the viewport never left the newest edge: nothing went below the fold. \(run.dir.path)")
        }
        for f in run.frames[..<park] where f.streaming {
            XCTAssertEqual(f.offset, rest, accuracy: 1, "the transcript moved off the newest edge at t=\(f.t) before the reply filled the screen")
        }

        // Parked: what sits above the reply doesn't move by a point, in any
        // frame, through the terminal and after. `content - offset` is the
        // distance from the viewport to the oldest end; it only changes if
        // the screen moves over the history.
        let held = run.frames[park].content - run.frames[park].offset
        let worst = run.frames[park...].map { abs(($0.content - $0.offset) - held) }.max() ?? 0
        let when = run.frames[park...].first { abs(($0.content - $0.offset) - held) == worst }?.t ?? 0
        XCTAssertLessThan(worst, 1.5, "the parked reply moved by \(worst)pt at t=\(when). \(run.dir.path)")

        // And on the glass: the reply's first numbered word is still on
        // screen at the end, where it was when the reply parked.
        if ProcessInfo.processInfo.environment["PSMITH_SCROLL_NO_OCR"] == nil {
            let parkT = run.frames[park].t
            let after = run.firstWord.filter { $0.t > parkT + 0.5 }
            XCTAssertFalse(after.isEmpty, "no words read off the screen after the park")
            XCTAssertTrue(after.allSatisfy { $0.index == 0 }, "the reply's first word left the screen after the park: \(after.map { ($0.t, $0.index) })")
            // Parked means at the top and readable: the reply's opening
            // line is on screen, clear of the navigation bar, and close
            // under it, however big the chunk that carried the reply past
            // the screen's height was.
            let opening = await lineTop(run.window, containing: "counting run")
            XCTAssertNotNil(opening, "the reply's first line isn't readable on the parked screen. \(run.dir.path)")
            if let bar = navigationBarBottom(run.window), let opening {
                XCTAssertGreaterThan(opening, bar, "the reply's first line is under the navigation bar")
                XCTAssertLessThan(opening - bar, 40, "the reply parked \(opening - bar)pt under the bar, not at the top")
            }
            // While it streams. (The settled row adds its header line
            // above the text, so the word sits lower after the terminal
            // though the row's top hasn't moved.)
            let endT = streaming.last!.t
            let live = after.filter { $0.t < endT }
            if let a = live.first, let b = live.last {
                XCTAssertEqual(a.top, b.top, accuracy: 4, "the reply's first word moved on screen while parked")
            }
        }
    }

    /// The harness's own check: a synthesized drag moves the transcript
    /// the way a finger does, and the scroll view saw it as tracking.
    func testASynthesizedDragScrollsTheTranscript() async throws {
        let (app, convos, seeded) = try await signedIn()
        let conv = try await makeConversation(app, seeded, title: "Drag check")
        try await seedHistory(app, conv)
        await convos.refresh()
        let w = mountStack(.conversation(conv), app: app, convos: convos)
        await waitFor("the conversation never loaded", timeout: 60) {
            built.last.map { !$0.0.loading && $0.0.hasLoadedFromServer && $0.0.messages.count >= historyTurns * 2 } ?? false
        }
        await spin(1)
        guard let scroll = transcriptScroll(w) else { return XCTFail("no transcript scroll view") }
        guard let finger = TouchSynth(window: w) else { throw XCTSkip("no touch synthesis on this runtime") }
        let probe = TranscriptFrameProbe(scroll: scroll, model: built.last!.0)
        probe.begin()
        let before = scroll.contentOffset.y
        // A finger moving down the screen pulls older messages into view:
        // the inverted list's offset goes up.
        await finger.drag(from: CGPoint(x: 195, y: 300), to: CGPoint(x: 195, y: 560), duration: 0.5, hold: 0.3)
        await spin(0.8)
        probe.end()
        XCTAssertEqual(scroll.contentOffset.y - before, 260, accuracy: 30, "a 260pt drag should move the transcript about 260pt")
        XCTAssertTrue(probe.frames.contains(where: \.tracking), "the scroll view never tracked the touch")
    }

    /// The largest move, in points, of what's on screen over the history
    /// across the frames in `range`, and when. Zero means not one frame
    /// showed the transcript anywhere but where it was.
    private func drift(_ frames: ArraySlice<TranscriptFrameProbe.Frame>) -> (points: CGFloat, at: TimeInterval) {
        guard let first = frames.first else { return (0, 0) }
        let held = first.content - first.offset
        var worst: CGFloat = 0, at: TimeInterval = first.t
        for f in frames {
            let d = abs((f.content - f.offset) - held)
            if d > worst { worst = d; at = f.t }
        }
        return (worst, at)
    }

    /// Scrolling up to read while the reply is still short: from the
    /// moment the finger lifts, nothing the stream does moves the screen,
    /// not while it streams and not when it ends.
    func testScrollingAwayEarlyInAStreamIsLeftAlone() async throws {
        var liftedAt: TimeInterval = 0
        var clock: (() -> TimeInterval)?
        let run = try await streamCount(name: "stream-away-early", clock: { clock = $0 }) { w, _, _ in
            await self.spin(3)
            guard let finger = TouchSynth(window: w) else { return }
            await finger.drag(from: CGPoint(x: 195, y: 300), to: CGPoint(x: 195, y: 560), duration: 0.5, hold: 0.3)
            await self.spin(0.6)
            liftedAt = clock?() ?? 0
        }
        XCTAssertGreaterThan(liftedAt, 0, "the drag never ran")
        guard let from = run.frames.firstIndex(where: { $0.t >= liftedAt }) else { return XCTFail("no frames after the drag") }
        XCTAssertGreaterThan(run.frames[from].offset, restOffset(run.scroll) + 150, "the drag didn't move the transcript")
        XCTAssertTrue(run.frames[from...].contains(where: \.streaming), "the stream ended before the drag")
        let d = drift(run.frames[from...])
        XCTAssertLessThan(d.points, 1.5, "the transcript moved \(d.points)pt under the reader at t=\(d.at). \(run.dir.path)")
    }

    /// A slow drag while the reply is parked and still arriving: the
    /// transcript tracks the finger, point for point, with no jumps as
    /// lines land, and stays where the finger left it.
    func testDraggingWhileTheReplyArrivesTracksTheFinger() async throws {
        var downAt: TimeInterval = 0, liftedAt: TimeInterval = 0
        var clock: (() -> TimeInterval)?
        let run = try await streamCount(name: "stream-drag-parked", clock: { clock = $0 }) { w, _, _ in
            await self.spin(16)
            guard let finger = TouchSynth(window: w) else { return }
            downAt = clock?() ?? 0
            await finger.drag(from: CGPoint(x: 195, y: 300), to: CGPoint(x: 195, y: 500), duration: 3, hold: 0.3)
            liftedAt = clock?() ?? 0
        }
        XCTAssertGreaterThan(liftedAt, 0, "the drag never ran")
        let during = run.frames.filter { $0.t >= downAt && $0.t <= liftedAt }
        XCTAssertTrue(during.contains(where: \.tracking), "the scroll view never tracked the touch")
        XCTAssertTrue(during.allSatisfy(\.streaming), "the stream ended before the drag did")
        XCTAssertGreaterThan(Set(during.map(\.content)).count, 3, "no lines landed during the drag: the test proved nothing")
        // 200pt over 3s is about a point a frame. A line landing without
        // its offset correction is a 23pt jump.
        var worstStep: CGFloat = 0
        for (a, b) in zip(during, during.dropFirst()) {
            worstStep = max(worstStep, abs((b.content - b.offset) - (a.content - a.offset)))
        }
        XCTAssertLessThan(worstStep, 10, "the transcript jumped \(worstStep)pt in one frame under the finger. \(run.dir.path)")
        if let a = during.first, let b = during.last {
            // The finger went 200pt down the screen; the pan takes about
            // 10pt to recognize.
            XCTAssertEqual((a.content - a.offset) - (b.content - b.offset), 195, accuracy: 15,
                           "the transcript didn't travel with the finger")
        }
        guard let from = run.frames.firstIndex(where: { $0.t >= liftedAt + 0.5 }) else { return XCTFail("no frames after the drag") }
        let d = drift(run.frames[from...])
        XCTAssertLessThan(d.points, 1.5, "the transcript moved \(d.points)pt after the finger lifted, at t=\(d.at). \(run.dir.path)")
    }

    /// A flick while the reply arrives: the glide is smooth (no frame
    /// jumps a line) and where it stops is where it stays.
    func testAFlickWhileTheReplyArrivesGlidesAndStops() async throws {
        var liftedAt: TimeInterval = 0
        var clock: (() -> TimeInterval)?
        let run = try await streamCount(name: "stream-flick", clock: { clock = $0 }) { w, _, _ in
            await self.spin(16)
            guard let finger = TouchSynth(window: w) else { return }
            await finger.drag(from: CGPoint(x: 195, y: 300), to: CGPoint(x: 195, y: 420), duration: 0.12, hold: 0)
            liftedAt = clock?() ?? 0
        }
        XCTAssertGreaterThan(liftedAt, 0, "the flick never ran")
        let glide = run.frames.filter { $0.t >= liftedAt && $0.tracking }
        XCTAssertGreaterThan(glide.count, 10, "the flick didn't glide")
        // Where a line lands late in the glide, at a point or two a
        // frame, the transcript covers about what it was covering anyway
        // over the frames around it. A line landing without its offset
        // correction adds its 23pt to that. (Early in the glide the steps
        // are too big, and frame pacing too uneven, to tell.)
        let path = glide.map { $0.content - $0.offset }
        var checked = 0
        if glide.count > 6 {
            for i in 3..<(glide.count - 3) where glide[i].content != glide[i - 1].content {
                let before = abs(path[i - 1] - path[i - 3]) / 2
                guard before < 4 else { continue }
                checked += 1
                let around = abs(path[i + 2] - path[i - 2])
                XCTAssertLessThan(around, 8 * before + 6,
                                  "a line landing at t=\(glide[i].t) moved the glide \(around)pt in four frames (it was doing \(before)pt a frame). \(run.dir.path)")
                XCTAssertTrue(glide[(i + 1)...].count >= 3, "the glide stopped dead when a line landed at t=\(glide[i].t)")
            }
        }
        XCTAssertGreaterThan(checked, 0, "no line landed late in the glide: the test proved nothing. \(run.dir.path)")
        guard let lastGlide = glide.last, let from = run.frames.firstIndex(where: { $0.t >= lastGlide.t + 0.3 }) else {
            return XCTFail("no frames after the glide")
        }
        XCTAssertTrue(run.frames[from...].contains(where: \.streaming), "the stream ended before the glide did")
        let d = drift(run.frames[from...])
        XCTAssertLessThan(d.points, 1.5, "the transcript moved \(d.points)pt after the glide stopped, at t=\(d.at). \(run.dir.path)")
    }

    /// The pill mid-stream says "Follow the reply" and does: the newest
    /// edge, and it stays on it as the tail arrives.
    func testThePillFollowsTheTail() async throws {
        var pressedAt: TimeInterval = 0
        var clock: (() -> TimeInterval)?
        let run = try await streamCount(name: "stream-pill", clock: { clock = $0 }) { _, _, _ in
            await self.spin(20)
            await self.press("Follow the reply")
            await self.spin(0.3)
            pressedAt = clock?() ?? 0
        }
        XCTAssertGreaterThan(pressedAt, 0, "the pill was never pressed")
        let rest = restOffset(run.scroll)
        let after = run.frames.filter { $0.t >= pressedAt + 0.2 }
        XCTAssertTrue(after.contains(where: \.streaming), "the stream ended before the pill was pressed")
        let off = after.filter { abs($0.offset - rest) > 1 }
        XCTAssertTrue(off.isEmpty, "the transcript left the newest edge after the pill: \(off.prefix(5).map { ($0.t, $0.offset) }). \(run.dir.path)")
    }

    /// Scrolled back by a finger with nothing streaming, "Latest
    /// messages" lands on the newest edge and stays.
    func testTappingThePillReturnsToTheNewestEdge() async throws {
        let (app, convos, seeded) = try await signedIn()
        let conv = try await makeConversation(app, seeded, title: "Pill tap")
        try await seedHistory(app, conv)
        await convos.refresh()
        let w = mountStack(.conversation(conv), app: app, convos: convos)
        await waitFor("the conversation never loaded", timeout: 60) {
            built.last.map { !$0.0.loading && $0.0.hasLoadedFromServer && $0.0.messages.count >= historyTurns * 2 } ?? false
        }
        await spin(1)
        guard let scroll = transcriptScroll(w) else { return XCTFail("no transcript scroll view") }
        guard let finger = TouchSynth(window: w) else { throw XCTSkip("no touch synthesis on this runtime") }
        let rest = restOffset(scroll)
        await finger.drag(from: CGPoint(x: 195, y: 250), to: CGPoint(x: 195, y: 600), duration: 0.4, hold: 0.3)
        await spin(0.8)
        XCTAssertGreaterThan(scroll.contentOffset.y, rest + 250, "the drag didn't move the transcript far enough to show the pill")
        let probe = TranscriptFrameProbe(scroll: scroll, model: built.last!.0)
        probe.begin()
        // Through the accessibility action: the synthesized finger drags
        // scroll views but doesn't activate SwiftUI buttons.
        await press("Latest messages")
        await spin(1.5)
        probe.end()
        XCTAssertEqual(scroll.contentOffset.y, rest, accuracy: 1, "the pill didn't return to the newest edge")
        // Once there it stays: the one-shot position's release, a beat
        // later, must not move it.
        if let landed = probe.frames.firstIndex(where: { abs($0.offset - rest) < 1 }) {
            let moved = probe.frames[landed...].filter { abs($0.offset - rest) > 1 }
            XCTAssertTrue(moved.isEmpty, "the transcript left the newest edge after landing: \(moved.prefix(4).map { ($0.t, $0.offset) })")
        }
    }
}
