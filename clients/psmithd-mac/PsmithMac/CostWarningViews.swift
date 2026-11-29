import SwiftUI
import AppKit
import PsmithKit
import PsmithUI

// The context meter and the cost warning (boards "Cost · …"): the ring on
// the header's context chip, the composer's cost label, and the places the
// warning level is set or shown. Each view takes what it draws as values,
// so a snapshot or an event test renders any state without a server.

extension Notification.Name {
    /// Posted after a cost warning level is saved, in General or on a
    /// model's page. Open conversations refetch their forecast: the
    /// threshold in it is the server's, resolved at fetch time.
    static let costThresholdChanged = Notification.Name("PsmithCostThresholdChanged")
}

extension EnvironmentValues {
    /// Preferences a snapshot or event test renders with, in place of the
    /// signed-in user's.
    @Entry var preferencesPreview: PsmithUserPreferences?
    /// A forecast a snapshot or event test renders with, in place of the
    /// view model's fetched one.
    @Entry var costForecastPreview: CostForecast?
}

// MARK: - Wording

enum CostWarningText {
    /// "10", "12.5": a percent without trailing zeros.
    static func percent(_ p: Double) -> String {
        var s = String(format: "%.2f", locale: Locale(identifier: "en_US_POSIX"), p)
        while s.hasSuffix("0") { s.removeLast() }
        if s.hasSuffix(".") { s.removeLast() }
        return s
    }

    /// Where a resolved level comes from: "10% of input price", "fixed
    /// amount", "this model".
    static func source(_ source: CostForecast.ThresholdSource, sharePercent: Double) -> String {
        switch source {
        case .globalShare: "\(percent(sharePercent))% of input price"
        case .globalFixed: "fixed amount"
        case .model: "this model"
        }
    }

    /// "$0.50 · 10% of input price", or why there is no figure.
    static func figure(_ threshold: CostThreshold?, sharePercent: Double) -> String {
        guard let threshold else { return "None · this model has no input price" }
        return "\(CostForecast.formatDollars(threshold.usd)) · \(source(threshold.source, sharePercent: sharePercent))"
    }

    /// A typed number with its "$", "%", commas and spaces dropped.
    static func number(_ s: String) -> Double? {
        let cleaned = s.filter { !"$%, ".contains($0) }
        guard let v = Double(cleaned), v.isFinite else { return nil }
        return v
    }

    /// A share the server takes: above 0, up to the maximum.
    static func share(_ s: String) -> Double? {
        guard let v = number(s), v > 0, v <= PsmithUserPreferences.maxCostWarningSharePercent else { return nil }
        return v
    }

    /// An amount the server takes: above 0.
    static func amount(_ s: String) -> Double? {
        guard let v = number(s), v > 0 else { return nil }
        return v
    }
}

// MARK: - Context meter

/// The ring on the context chip: 13pt across on the boards' 20-unit grid
/// (radius 7, stroke 2.6). It fills clockwise from the top and stops at
/// full.
struct ContextRing: View {
    let meter: ContextMeter
    var size: CGFloat = 13

    var body: some View {
        let unit = size / 20
        let full = meter.fraction >= 1
        ZStack {
            Circle().stroke(Color.white.opacity(0.16), lineWidth: 2.6 * unit)
            Circle()
                .trim(from: 0, to: min(max(meter.fraction, 0), 1))
                .stroke(ContextChip.tint(meter.state) ?? SK.secondary,
                        style: StrokeStyle(lineWidth: 2.6 * unit, lineCap: full ? .butt : .round))
                .rotationEffect(.degrees(-90))
        }
        .frame(width: 14 * unit, height: 14 * unit)
        .frame(width: size, height: size)
        .accessibilityHidden(true)
    }
}

/// The header's context chip: the ring and the token count, in the
/// meter's colour. Neutral under 90% of the warning level, yellow from
/// 90%, red from 100%.
struct ContextChip: View {
    let tokens: Int32
    let meter: ContextMeter
    /// False when no warning level is set: the tooltip names no share.
    let hasLevel: Bool
    let action: () -> Void

    static func tint(_ state: ContextMeter.State) -> Color? {
        switch state {
        case .normal: nil
        case .near: SK.orange
        case .over: SK.red
        }
    }

    /// How full the meter is, in words. The colour says it to the eye;
    /// this says it to VoiceOver and to the tooltip.
    static func share(meter: ContextMeter, hasLevel: Bool) -> String? {
        guard hasLevel else { return nil }
        if meter.state == .over { return "past your warning level" }
        return "\(Int((meter.fraction * 100).rounded(.down)))% of your warning level"
    }

    static func help(tokens: Int32, meter: ContextMeter, hasLevel: Bool) -> String {
        let open = "Click for the context inspector, where you can compress."
        guard let share = share(meter: meter, hasLevel: hasLevel) else {
            return "Context: \(tokens.formatted()) tokens. \(open)"
        }
        let lead = meter.state == .normal ? "Context:" : "Context is"
        return "\(lead) \(tokens.formatted()) tokens, \(share). \(open)"
    }

    var body: some View {
        let tint = Self.tint(meter.state)
        Button(action: action) {
            HStack(spacing: 6) {
                ContextRing(meter: meter)
                Text(ContextWarning.compact(tokens))
                    .sk(12.5, tint ?? SK.text, weight: tint == nil ? .medium : .semibold)
                    .monospacedDigit()
            }
            .padding(.horizontal, 10)
            .frame(height: 28)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .help(Self.help(tokens: tokens, meter: meter, hasLevel: hasLevel))
        .accessibilityLabel("Context \(ContextWarning.compact(tokens))")
        .accessibilityValue(Self.share(meter: meter, hasLevel: hasLevel) ?? "")
    }
}

// MARK: - Composer cost label

/// The composer's cost label: one caption line in the warning colour, left
/// of the send button, when the next message's input is predicted to cost
/// more than the warning level. It comes up by itself when the cache
/// lifetime runs out: one wake-up is scheduled for that moment, and the
/// label is read again when the app comes to the front (a Mac asleep
/// through the moment misses the wake-up).
struct ComposerCostLabel: View {
    let model: ConversationViewModel
    @Environment(\.costForecastPreview) private var preview
    /// Bumped to read the clock again.
    @State private var tick = 0

    private var forecast: CostForecast? {
        guard let preview else { return model.costForecast }
        return model.isStreaming || model.sending ? nil : preview
    }

    var body: some View {
        let now = Self.now(tick)
        let forecast = forecast
        ZStack {
            if let forecast, let warning = forecast.warning(at: now) {
                Text(warning.label)
                    .sk(11.5, SK.orange)
                    .monospacedDigit()
                    .lineLimit(1)
                    .fixedSize()
                    .help(forecast.arithmetic(at: now))
                    .accessibilityLabel(warning.accessibilityLabel)
            }
        }
        .task(id: forecast?.nextChange(after: now)) {
            guard let at = forecast?.nextChange(after: Date()) else { return }
            // A hair past the moment, so the clock read on waking is
            // on the cold side of it.
            try? await Task.sleep(for: .seconds(max(0, at.timeIntervalSinceNow) + 0.05))
            guard !Task.isCancelled else { return }
            tick += 1
        }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            tick += 1
        }
    }

    /// The clock, read through `tick` so a bump re-renders.
    private static func now(_: Int) -> Date { Date() }
}

// MARK: - General

/// General's "Cost warning" group (boards CostGeneralShare,
/// CostGeneralFixed): how the level is worked out, and its one value.
struct CostWarningSettingsGroup: View {
    let preferences: PsmithUserPreferences
    /// A refused save, from the server.
    var serverError: String?
    let setMode: (PsmithCostWarningMode) -> Void
    let setShare: (Double) -> Void
    let setFixed: (Double) -> Void

    @State private var draft = ""
    @State private var invalid = false

    static let shareError = "Enter a share above 0%, up to 1,000%."
    static let amountError = "Enter an amount above $0."

    private var mode: PsmithCostWarningMode { preferences.costWarningMode }

    private var modeDetail: String {
        switch mode {
        case .share:
            let p = preferences.costWarningSharePercent
            return "Warns when a message’s input is predicted to cost more than \(CostWarningText.percent(p))% of the model’s price per million input tokens. That is \(CostForecast.formatDollars(p / 100 * 5)) on a $5 model."
        case .fixed:
            return "Warns at the same amount on every model."
        }
    }

    private var saved: String {
        switch mode {
        case .share: "\(CostWarningText.percent(preferences.costWarningSharePercent))%"
        case .fixed: CostForecast.formatDollars(preferences.costWarningFixedUSD)
        }
    }

    var body: some View {
        SKGroup("Cost warning") {
            SKRow("Warn by", detail: modeDetail) {
                SKSegmented(options: [(PsmithCostWarningMode.share, "Share of input price"), (.fixed, "Fixed amount")],
                            selection: Binding(get: { mode }, set: { if $0 != mode { setMode($0) } }))
            }
            SKRow(title: mode == .share ? "Share" : "Amount",
                  detail: invalid ? (mode == .share ? Self.shareError : Self.amountError)
                      : (mode == .share ? "Up to 1,000%. Saves when you press Return." : "Saves when you press Return."),
                  detailColor: invalid ? SK.red : SK.secondary) {
                HStack(spacing: 8) {
                    TextField("", text: $draft)
                        .skField(width: 70, mono: true)
                        .foregroundStyle(SK.text)
                        .onSubmit(save)
                        // The row's title, not the board's "Share of input
                        // price": the segment above already has that name.
                        .accessibilityLabel(mode == .share ? "Share" : "Amount")
                    Text(mode == .share ? "of input price" : "a message").sk(12.5, SK.secondary)
                }
            }
        } trailing: {
            SKChip.synced
        } footer: {
            VStack(alignment: .leading, spacing: 4) {
                Text("A model can set its own amount on its page in Models.")
                if let serverError {
                    Text(serverError).foregroundStyle(SK.red)
                }
            }
        }
        .onAppear { draft = saved }
        .onChange(of: saved) { _, new in
            draft = new
            invalid = false
        }
        .onChange(of: draft) { _, _ in invalid = false }
    }

    private func save() {
        switch mode {
        case .share:
            guard let v = CostWarningText.share(draft) else { invalid = true; return }
            draft = "\(CostWarningText.percent(v))%"
            setShare(v)
        case .fixed:
            guard let v = CostWarningText.amount(draft) else { invalid = true; return }
            draft = CostForecast.formatDollars(v)
            setFixed(v)
        }
    }
}

// MARK: - Model page

/// A model page's "Cost warning" group (boards CostModelInherit,
/// CostModelCustom): General's level in the page's inherited colour, or
/// this model's own amount. The page's save bar saves it.
struct ModelCostWarningGroup: View {
    @Binding var custom: Bool
    @Binding var amount: String
    /// What General's setting comes to for this model.
    let global: CostThreshold?
    let sharePercent: Double
    let showGeneral: () -> Void

    private var globalFigure: String { CostWarningText.figure(global, sharePercent: sharePercent) }
    private var invalid: Bool { custom && CostWarningText.amount(amount) == nil }

    var body: some View {
        SKGroup("Cost warning") {
            SKRow(title: "Warn above",
                  detail: custom ? (invalid ? CostWarningSettingsGroup.amountError : "Set on this model. Global is \(globalFigure).") : "Inherits from General",
                  detailColor: custom ? (invalid ? SK.red : SK.secondary) : SK.link) {
                HStack(spacing: 10) {
                    if custom {
                        SKTextField(label: "Amount", text: $amount, placeholder: "$0.00", width: 70, mono: true)
                    } else {
                        Text(globalFigure).sk(13, SK.link).monospacedDigit().lineLimit(1)
                    }
                    SKSegmented(options: [(false, "Use global"), (true, "Custom")], selection: Binding(get: { custom }, set: { on in
                        // The field opens on the amount in force, not blank.
                        if on, CostWarningText.amount(amount) == nil, let global {
                            amount = CostForecast.formatDollars(global.usd)
                        }
                        custom = on
                    }))
                }
            }
        } trailing: {
            SKChip.synced
        } footer: {
            HStack(spacing: 0) {
                Text("The global level is in ")
                Button("General", action: showGeneral).buttonStyle(.plain).foregroundStyle(SK.link)
                    .accessibilityHint("Opens General")
                Text(". It warns before a send whose input is predicted to cost more than this.")
            }
        }
    }
}

// MARK: - Inspector

/// The inspector's read-only cost warning (board CostInspector): the level
/// in force and where it comes from, with the two places it is set.
struct InspectorCostWarningCard: View {
    struct Level: Equatable {
        let usd: Double
        let source: CostForecast.ThresholdSource
    }

    /// Nil when nothing resolves (share mode on a model with no input price).
    let level: Level?
    let sharePercent: Double
    /// Nil when the conversation has no model to open.
    let showModelSettings: (() -> Void)?
    let showGeneralSettings: () -> Void

    var body: some View {
        SKGroup {
            SKRawRow(vertical: 6, horizontal: 12) {
                HStack {
                    Text("Cost warning").sk(13)
                    Spacer(minLength: 8)
                    VStack(alignment: .trailing, spacing: 0) {
                        Text(level.map { CostForecast.formatDollars($0.usd) } ?? "None").sk(12.5, mono: true)
                        Text(level.map { CostWarningText.source($0.source, sharePercent: sharePercent) } ?? "this model has no input price")
                            .sk(10.5, SK.tertiary)
                    }
                }
                .accessibilityElement(children: .combine)
            }
        } footer: {
            VStack(alignment: .leading, spacing: 3) {
                Text("Set for the model, not for a conversation.")
                HStack(spacing: 14) {
                    if let showModelSettings {
                        link("Model settings", hint: "Opens Settings on this model’s page", action: showModelSettings)
                    }
                    link("General settings", hint: "Opens Settings, General", action: showGeneralSettings)
                }
            }
        }
        .padding(.top, 22)
    }

    private func link(_ title: String, hint: String, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            HStack(spacing: 3) {
                Text(title).sk(11.5, SK.link)
                Image(systemName: "chevron.right").font(.system(size: 7.5, weight: .bold)).foregroundStyle(SK.link)
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(title)
        .accessibilityHint(hint)
    }
}
