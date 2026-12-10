import UIKit
import Darwin

/// A finger, for tests: real `UITouch` events delivered through
/// `UIApplication.sendEvent`, so a scroll view's pan recognizer tracks,
/// drags and decelerates as it does under a hand. Setting a content
/// offset isn't the same thing: nothing is "tracking", and SwiftUI
/// doesn't count the move as the user's.
///
/// Drags only. A synthesized tap doesn't activate a SwiftUI button
/// (tried 2026-12-10 on iOS 26.5); press those through accessibility.
///
/// Built on UIKit's private touch setters and IOKit's HID event
/// constructors (the approach KIF uses). Test target only.
@MainActor
final class TouchSynth {
    private let window: UIWindow
    private let touch: UITouch
    private var point: CGPoint = .zero

    private typealias HIDRef = UnsafeMutableRawPointer
    private typealias CreateDigitizer = @convention(c) (CFAllocator?, UInt64, UInt32, UInt32, UInt32, UInt32, UInt32,
                                                        Double, Double, Double, Double, Double, Bool, Bool, UInt32) -> HIDRef?
    private typealias CreateFinger = @convention(c) (CFAllocator?, UInt64, UInt32, UInt32, UInt32,
                                                     Double, Double, Double, Double, Double, Bool, Bool, UInt32) -> HIDRef?
    private typealias Append = @convention(c) (HIDRef, HIDRef, UInt32) -> Void
    private typealias SetInt = @convention(c) (HIDRef, UInt32, Int) -> Void

    private static let iokit = dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", RTLD_NOW)
    private static func sym<T>(_ name: String, _: T.Type) -> T? {
        guard let h = iokit, let s = dlsym(h, name) else { return nil }
        return unsafeBitCast(s, to: T.self)
    }

    init?(window: UIWindow) {
        guard Self.sym("IOHIDEventCreateDigitizerEvent", CreateDigitizer.self) != nil else { return nil }
        self.window = window
        touch = UITouch()
    }

    private func imp(_ obj: NSObject, _ sel: String) -> (IMP, Selector)? {
        let s = NSSelectorFromString(sel)
        guard let m = class_getInstanceMethod(type(of: obj), s) else { return nil }
        return (method_getImplementation(m), s)
    }

    private func call(_ obj: NSObject, _ sel: String, int a: Int) {
        guard let (i, s) = imp(obj, sel) else { return }
        unsafeBitCast(i, to: (@convention(c) (NSObject, Selector, Int) -> Void).self)(obj, s, a)
    }

    private func call(_ obj: NSObject, _ sel: String, double a: Double) {
        guard let (i, s) = imp(obj, sel) else { return }
        unsafeBitCast(i, to: (@convention(c) (NSObject, Selector, Double) -> Void).self)(obj, s, a)
    }

    private func call(_ obj: NSObject, _ sel: String, bool a: Bool) {
        guard let (i, s) = imp(obj, sel) else { return }
        unsafeBitCast(i, to: (@convention(c) (NSObject, Selector, Bool) -> Void).self)(obj, s, a)
    }

    private func call(_ obj: NSObject, _ sel: String, object a: AnyObject) {
        guard let (i, s) = imp(obj, sel) else { return }
        unsafeBitCast(i, to: (@convention(c) (NSObject, Selector, AnyObject) -> Void).self)(obj, s, a)
    }

    private func call(_ obj: NSObject, _ sel: String, pointer a: UnsafeMutableRawPointer) {
        guard let (i, s) = imp(obj, sel) else { return }
        unsafeBitCast(i, to: (@convention(c) (NSObject, Selector, UnsafeMutableRawPointer) -> Void).self)(obj, s, a)
    }

    private func call(_ obj: NSObject, _ sel: String, point a: CGPoint, bool b: Bool) {
        guard let (i, s) = imp(obj, sel) else { return }
        unsafeBitCast(i, to: (@convention(c) (NSObject, Selector, CGPoint, Bool) -> Void).self)(obj, s, a, b)
    }

    private func call(_ obj: NSObject, _ sel: String, object a: AnyObject, bool b: Bool) {
        guard let (i, s) = imp(obj, sel) else { return }
        unsafeBitCast(i, to: (@convention(c) (NSObject, Selector, AnyObject, Bool) -> Void).self)(obj, s, a, b)
    }

    private func hidEvent(touching: Bool) -> HIDRef? {
        guard let create = Self.sym("IOHIDEventCreateDigitizerEvent", CreateDigitizer.self),
              let finger = Self.sym("IOHIDEventCreateDigitizerFingerEvent", CreateFinger.self),
              let append = Self.sym("IOHIDEventAppendEvent", Append.self),
              let setInt = Self.sym("IOHIDEventSetIntegerValue", SetInt.self) else { return nil }
        let ts = mach_absolute_time()
        // Transducer type 3 is a hand; mask 2 is "touch", 1 is "range".
        guard let hand = create(kCFAllocatorDefault, ts, 3, 0, 0, 2, 0, 0, 0, 0, 0, 0, false, touching, 0) else { return nil }
        // Field 0xB0019: the digitizer is built into the display.
        setInt(hand, 0xB0019, 1)
        let mask: UInt32 = touching ? 0x2 | 0x1 | 0x4 : 0x2 | 0x1
        if let f = finger(kCFAllocatorDefault, ts, 1, 2, mask, Double(point.x), Double(point.y), 0,
                          touching ? 1 : 0, 0, touching, touching, 0) {
            setInt(f, 0xB0019, 1)
            append(hand, f, 0)
        }
        return hand
    }

    private func deliver(_ phase: UITouch.Phase) {
        call(touch, "setPhase:", int: phase.rawValue)
        call(touch, "_setLocationInWindow:resetPrevious:", point: point, bool: phase == .began)
        call(touch, "setTimestamp:", double: ProcessInfo.processInfo.systemUptime)
        let hid = hidEvent(touching: phase == .began || phase == .moved || phase == .stationary)
        if let hid { call(touch, "_setHidEvent:", pointer: hid) }
        let app = UIApplication.shared
        guard let event = app.perform(NSSelectorFromString("_touchesEvent"))?.takeUnretainedValue() as? UIEvent else { return }
        event.perform(NSSelectorFromString("_clearTouches"))
        if let hid { call(event, "_setHIDEvent:", pointer: hid) }
        call(event, "_addTouch:forDelayedDelivery:", object: touch, bool: false)
        app.sendEvent(event)
    }

    func down(at p: CGPoint) {
        point = p
        call(touch, "setWindow:", object: window)
        call(touch, "setTapCount:", int: 1)
        call(touch, "_setLocationInWindow:resetPrevious:", point: p, bool: true)
        if let view = window.hitTest(p, with: nil) { call(touch, "setView:", object: view) }
        call(touch, "_setIsFirstTouchForView:", bool: true)
        deliver(.began)
    }

    func move(to p: CGPoint) {
        point = p
        deliver(.moved)
    }

    func up() {
        deliver(.ended)
    }

    /// A drag from `a` to `b` over `duration`, with the finger held still
    /// at the end for `hold` before lifting (no fling when it's long
    /// enough).
    func drag(from a: CGPoint, to b: CGPoint, duration: TimeInterval = 0.4, hold: TimeInterval = 0.15) async {
        down(at: a)
        let steps = max(2, Int(duration / 0.016))
        for i in 1...steps {
            try? await Task.sleep(nanoseconds: 16_000_000)
            let f = CGFloat(i) / CGFloat(steps)
            move(to: CGPoint(x: a.x + (b.x - a.x) * f, y: a.y + (b.y - a.y) * f))
        }
        if hold > 0 {
            let n = max(1, Int(hold / 0.016))
            for _ in 0..<n {
                try? await Task.sleep(nanoseconds: 16_000_000)
                deliver(.moved)
            }
        }
        up()
    }
}
