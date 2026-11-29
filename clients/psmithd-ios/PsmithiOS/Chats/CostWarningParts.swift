import SwiftUI
import UIKit
import PsmithKit
import PsmithUI

// The context meter on the Info button and the composer's cost label
// (boards ContextMeterWarn, ContextMeterStates, CostLabel,
// CostLabelStates), with the threshold wording Settings and Info share.

extension Notification.Name {
    /// A cost warning threshold was saved (the global setting or a
    /// model's own). An open conversation refetches its forecast, whose
    /// threshold is resolved on the server.
    static let psmithCostThresholdChanged = Notification.Name("psmith.costThresholdChanged")
}

// MARK: - Context meter

/// The Info button's ring: context tokens over the user's warning level.
/// No number in it; an "i" marks the button.
struct ContextMeterRing: View {
    let meter: ContextMeter

    enum Tone: Equatable { case quiet, near, over }

    static func tone(_ state: ContextMeter.State) -> Tone {
        switch state {
        case .normal: return .quiet
        case .near: return .near
        case .over: return .over
        }
    }

    static func ink(_ tone: Tone) -> Color {
        switch tone {
        case .quiet: return IK.secondary
        case .near: return IK.orange
        case .over: return IK.red
        }
    }

    /// "Conversation info. Context is at 93% of your warning level". The
    /// percent rounds down so it never reads 100% while the ring is yellow.
    static func accessibilityLabel(_ meter: ContextMeter, warningLevel: Int32) -> String {
        guard warningLevel > 0 else { return "Conversation info" }
        if meter.state == .over { return "Conversation info. Context is past your warning level" }
        let percent = Int((meter.fraction * 100).rounded(.down))
        return "Conversation info. Context is at \(percent)% of your warning level"
    }

    var body: some View {
        let tone = Self.tone(meter.state)
        ZStack {
            Circle().stroke(IK.ring(0.12), lineWidth: 2.5)
            if meter.fraction > 0 {
                Circle().trim(from: 0, to: min(max(meter.fraction, 0), 1))
                    .stroke(Self.ink(tone), style: StrokeStyle(lineWidth: 2.5, lineCap: tone == .over ? .butt : .round))
                    .rotationEffect(.degrees(-90))
            }
            InfoGlyph().stroke(IK.strong, style: StrokeStyle(lineWidth: 1.8, lineCap: .round))
        }
        .frame(width: 22, height: 22)
        .frame(width: 28, height: 28)
    }
}

/// The boards' "i": a dot over a stem, drawn about the ring's center.
private struct InfoGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        var p = Path()
        let x = rect.midX, y = rect.midY
        p.move(to: CGPoint(x: x, y: y - 0.8))
        p.addLine(to: CGPoint(x: x, y: y + 3.8))
        p.move(to: CGPoint(x: x, y: y - 4))
        p.addLine(to: CGPoint(x: x, y: y - 3.9))
        return p
    }
}

// MARK: - Cost label

/// Stand-ins for the forecast and the clock, so a test can put the label
/// in any state without a server or a wait.
struct CostLabelHooks: Sendable {
    var forecast: CostForecast?
    var now: @Sendable () -> Date = { Date() }
}

extension EnvironmentValues {
    @Entry var costLabelHooks = CostLabelHooks()
}

/// The composer's cost label: one caption line in the gap before Send.
/// It takes the row's spare width and no height of its own, so the
/// composer is the same size with it and without it.
struct ComposerCostLabel: View {
    let model: ConversationViewModel
    @Environment(\.horizontalSizeClass) private var sizeClass
    @Environment(\.chatPaneWidth) private var paneWidth
    @Environment(\.costLabelHooks) private var hooks
    /// Bumped to read the clock again: at the cache's expiry and when the
    /// app comes back to the foreground.
    @State private var tick = 0

    /// A pane this wide has room for the reason beside a model name: an
    /// iPad, or a phone on its side.
    static let roomyPaneWidth: CGFloat = 560

    /// The wordings to try, longest first. Each is shown whole or not at
    /// all: the reason gives way before the amount does.
    static func wordings(_ w: CostWarning, roomy: Bool) -> [String] {
        var out = roomy ? [w.label, w.shortLabel] : [w.shortLabel]
        let amount = CostWarning.formatAmount(w.amountUSD)
        if !out.contains(amount) { out.append(amount) }
        return out
    }

    /// How long until the label's answer changes without a new forecast,
    /// or nil when it never will. Nil once the cache has expired, so the
    /// wait is armed once and not again.
    static func delay(_ forecast: CostForecast?, now: Date) -> TimeInterval? {
        forecast?.nextChange(after: now).map { $0.timeIntervalSince(now) }
    }

    private var forecast: CostForecast? {
        guard !model.isStreaming, !model.sending else { return nil }
        return hooks.forecast ?? model.costForecast
    }

    private var roomy: Bool { sizeClass == .regular || paneWidth >= Self.roomyPaneWidth }

    private struct Wait: Hashable {
        let model: ObjectIdentifier
        let at: Date?
    }

    var body: some View {
        let _ = tick
        let now = hooks.now()
        let forecast = self.forecast
        ZStack {
            if let warning = forecast?.warning(at: now) {
                ViewThatFits(in: .horizontal) {
                    ForEach(Self.wordings(warning, roomy: roomy), id: \.self) { text in
                        Text(text)
                            .font(.system(size: 12))
                            .monospacedDigit()
                            .foregroundStyle(IK.orange)
                            .lineLimit(1)
                            .fixedSize()
                    }
                }
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(warning.accessibilityLabel)
            }
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
        .padding(.trailing, 4)
        .task(id: Wait(model: ObjectIdentifier(model), at: forecast?.nextChange(after: now))) {
            guard let wait = Self.delay(forecast, now: hooks.now()) else { return }
            // A hair past the expiry, so the clock read after waking is on
            // the far side of it.
            try? await Task.sleep(for: .seconds(wait + 0.05))
            guard !Task.isCancelled else { return }
            tick &+= 1
        }
        // A suspended app's wait doesn't run down; the clock is read again
        // on the way back.
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.didBecomeActiveNotification)) { _ in
            tick &+= 1
        }
    }
}

// MARK: - Threshold wording

/// How a cost warning threshold reads in Settings and on Info.
enum CostThresholdText {
    private static let posix = Locale(identifier: "en_US_POSIX")

    /// "0.50", "2.00", "0.005": two decimals, more only when the amount
    /// needs them.
    static func dollars(_ usd: Double) -> String {
        let cents = usd * 100
        if abs(cents - cents.rounded()) < 1e-6 { return String(format: "%.2f", locale: posix, usd) }
        return trimmed(String(format: "%.4f", locale: posix, usd), keep: 2)
    }

    /// "$0.50".
    static func amount(_ usd: Double) -> String { "$" + dollars(usd) }

    /// "10", "12.5".
    static func share(_ percent: Double) -> String {
        trimmed(String(format: "%.2f", locale: posix, percent), keep: 0)
    }

    /// "10%".
    static func percent(_ percent: Double) -> String { share(percent) + "%" }

    private static func trimmed(_ s: String, keep decimals: Int) -> String {
        guard let dot = s.firstIndex(of: ".") else { return s }
        var out = s
        while out.hasSuffix("0"), out.distance(from: dot, to: out.endIndex) - 1 > decimals { out.removeLast() }
        if out.hasSuffix(".") { out.removeLast() }
        return out
    }

    /// A typed number, with or without its unit, in the device's decimal
    /// separator or a point.
    static func parse(_ text: String) -> Double? {
        let t = text.trimmingCharacters(in: CharacterSet.whitespaces.union(CharacterSet(charactersIn: "$%")))
        guard !t.isEmpty else { return nil }
        if let v = Double(t) { return v.isFinite ? v : nil }
        let f = NumberFormatter()
        f.locale = .current
        f.numberStyle = .decimal
        return f.number(from: t)?.doubleValue
    }

    /// The server's own bounds, so a refusal never comes back from a save.
    static func validShare(_ v: Double?) -> Bool {
        guard let v else { return false }
        return v > 0 && v <= PsmithUserPreferences.maxCostWarningSharePercent
    }

    static func validAmount(_ v: Double?) -> Bool {
        guard let v else { return false }
        return v > 0
    }

    /// Where a threshold comes from: "10% of input price", "fixed
    /// amount", "this model".
    static func source(_ source: CostForecast.ThresholdSource, sharePercent: Double?) -> String {
        switch source {
        case .model: return "this model"
        case .globalFixed: return "fixed amount"
        case .globalShare: return sharePercent.map { "\(percent($0)) of input price" } ?? "share of input price"
        }
    }

    /// "$0.50 · 10% of input price": what the global setting comes to for
    /// one model. Nil when share mode has no input price to work from.
    static func global(_ preferences: PsmithUserPreferences, inputPerMillion: Double?) -> (amount: String, source: String)? {
        guard let t = CostThreshold.resolve(preferences: preferences, modelOverrideUSD: nil, inputPerMillion: inputPerMillion)
        else { return nil }
        return (amount(t.usd), source(t.source, sharePercent: preferences.costWarningSharePercent))
    }
}

/// The boards' amount well: 96 by 34, monospaced, right-aligned, with
/// the unit drawn beside the number so only the number is typed.
struct CostAmountField: View {
    enum Unit { case dollars, percent }

    @Binding var text: String
    let unit: Unit
    var invalid = false
    let placeholder: String
    let label: String
    @FocusState private var focused: Bool

    var body: some View {
        HStack(spacing: 0) {
            Spacer(minLength: 0)
            if unit == .dollars { Text("$") }
            TextField(text: $text, prompt: Text(placeholder).foregroundStyle(IK.tertiary)) { Text(label) }
                .keyboardType(.decimalPad)
                .multilineTextAlignment(.trailing)
                .focused($focused)
                .fixedSize()
                .accessibilityLabel(label)
            if unit == .percent { Text("%") }
        }
        .font(.system(size: 15, design: .monospaced))
        .foregroundStyle(invalid ? IK.red : IK.text)
        .padding(.horizontal, 10)
        .frame(width: 96, height: 34)
        .background(RoundedRectangle(cornerRadius: 9).fill(IKS.field))
        .overlay(RoundedRectangle(cornerRadius: 9).strokeBorder(IK.ring(0.08), lineWidth: 1))
        .contentShape(Rectangle())
        .onTapGesture { focused = true }
    }
}
