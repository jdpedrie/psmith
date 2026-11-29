import SwiftUI
import PsmithKit
import PsmithUI

/// Settings › General (boards SettingsGeneral, GeneralCostShare,
/// GeneralCostFixed): the context warning level and the cost warning,
/// both synced across devices, and this iPhone's conversation cache.
struct SettingsGeneral: View {
    @Environment(AppModel.self) private var app
    /// 25 MB steps across CachePreferences' range.
    @State private var capMB: Int = CachePreferences.capBytes / (1024 * 1024)
    @State private var usedBytes = 0
    @State private var clearing = false
    @State private var confirmingClear = false
    /// Which group the last write came from: the preferences share one
    /// error, and it belongs under the control that caused it.
    @State private var lastWriteWasCost = false

    var body: some View {
        let prefs = app.preferences.preferences
        SettingsGeneralScreen(
            warnTokens: prefs.contextWarningTokens,
            warnError: lastWriteWasCost ? nil : app.preferences.error,
            onSetWarn: { tokens in
                lastWriteWasCost = false
                Task { await app.preferences.setContextWarningTokens(tokens) }
            },
            usedBytes: usedBytes,
            capMB: $capMB,
            clearing: clearing,
            confirmingClear: $confirmingClear,
            onClear: {
                Task {
                    clearing = true
                    defer { clearing = false }
                    try? await app.client.cache?.clear()
                    usedBytes = await app.client.cache?.totalBytes() ?? 0
                }
            },
            costMode: prefs.costWarningMode,
            costSharePercent: prefs.costWarningSharePercent,
            costFixedUSD: prefs.costWarningFixedUSD,
            costError: lastWriteWasCost ? app.preferences.error : nil,
            onSetCostMode: { mode in writeCost { await $0.setCostWarningMode(mode) } },
            onSetCostShare: { percent in writeCost { await $0.setCostWarningSharePercent(percent) } },
            onSetCostFixed: { usd in writeCost { await $0.setCostWarningFixedUSD(usd) } }
        )
        .task { usedBytes = await app.client.cache?.totalBytes() ?? 0 }
        .onChange(of: capMB) { _, mb in
            let bytes = mb * 1024 * 1024
            CachePreferences.capBytes = bytes
            // Lowering the cap reclaims disk now, not at the next write.
            Task {
                try? await app.client.cache?.evictIfOverCap(bytes)
                usedBytes = await app.client.cache?.totalBytes() ?? 0
            }
        }
    }

    /// Saves, then tells an open conversation: its forecast carries the
    /// threshold the server resolved before this write.
    private func writeCost(_ write: @escaping (PreferencesViewModel) async -> Void) {
        lastWriteWasCost = true
        let preferences = app.preferences
        Task {
            await write(preferences)
            NotificationCenter.default.post(name: .psmithCostThresholdChanged, object: nil)
        }
    }
}

struct SettingsGeneralScreen: View {
    let warnTokens: Int32
    let warnError: String?
    let onSetWarn: (Int32) -> Void
    let usedBytes: Int
    @Binding var capMB: Int
    let clearing: Bool
    @Binding var confirmingClear: Bool
    let onClear: () -> Void
    var costMode: PsmithCostWarningMode = .share
    var costSharePercent = PsmithUserPreferences.defaultCostWarningSharePercent
    var costFixedUSD = PsmithUserPreferences.defaultCostWarningFixedUSD
    var costError: String?
    var onSetCostMode: (PsmithCostWarningMode) -> Void = { _ in }
    var onSetCostShare: (Double) -> Void = { _ in }
    var onSetCostFixed: (Double) -> Void = { _ in }
    /// How long the field rests before a valid value saves. There is no
    /// Save button and the decimal pad has no Return, so a pause is the
    /// commit; leaving the field or the page commits at once.
    var costCommitDelay: Duration = .milliseconds(700)

    @State private var editingCustom = false
    @State private var customText = ""
    @State private var costText = ""

    static let presets: [Int32] = [50_000, 75_000, 100_000, 150_000, 200_000]
    private let minMB = CachePreferences.minCapBytes / (1024 * 1024)
    private let maxMB = CachePreferences.maxCapBytes / (1024 * 1024)

    var body: some View {
        IKSettingsPage(title: "General") {
            IKSHead("Context warning", note: "All devices", first: true)
            IKGroup {
                warnMenu
                if editingCustom { customRow }
            }
            if let warnError { IKSError(text: warnError) }
            IKSFooter("The ring on a conversation’s Info button fills as its context nears this size. It turns yellow when close and red once there.")

            IKSHead("Cost warning", note: "All devices")
            IKGroup {
                IKSSegmented(options: [(PsmithCostWarningMode.share, "Share of input price"), (.fixed, "Fixed amount")],
                             selection: Binding(get: { costMode }, set: { mode in
                                 guard mode != costMode else { return }
                                 commitCost()
                                 onSetCostMode(mode)
                             }))
                    .padding(.horizontal, 12)
                    .padding(.vertical, 10)
                IKSRow {
                    Text("Warn above").frame(maxWidth: .infinity, alignment: .leading)
                    CostAmountField(text: $costText, unit: costMode == .share ? .percent : .dollars,
                                    invalid: costInvalid,
                                    placeholder: costMode == .share ? "10" : "0.50",
                                    label: costMode == .share ? "Share of the model’s input price" : "Amount in dollars")
                }
            }
            if costInvalid && !costText.trimmingCharacters(in: .whitespaces).isEmpty {
                IKSError(text: costMode == .share ? "Enter a share above 0%, up to 1,000%." : "Enter an amount above $0.")
            }
            if let costError { IKSError(text: costError) }
            IKSFooter(costFooter)

            IKSHead("On-device cache", note: "This iPhone")
            IKGroup {
                IKSValueRow(title: "Used", value: SettingsFormat.bytes(usedBytes), mono: true)
                IKSRow {
                    Text("Cap").frame(maxWidth: .infinity, alignment: .leading)
                    Text("\(capMB) MB").font(.system(size: 13, design: .monospaced)).foregroundStyle(IK.secondary)
                    IKSStepper(lowerLabel: "Lower cap by 25 MB", raiseLabel: "Raise cap by 25 MB",
                               canLower: capMB - 25 >= minMB, canRaise: capMB + 25 <= maxMB,
                               lower: { capMB = max(minMB, capMB - 25) },
                               raise: { capMB = min(maxMB, capMB + 25) })
                }
                if confirmingClear {
                    IKSInsetConfirm(
                        question: "Clear \(SettingsFormat.bytes(usedBytes)) from this iPhone?",
                        detail: "Conversations reload from the server the next time you open them. Nothing on the server changes.",
                        confirmLabel: "Clear",
                        onCancel: { confirmingClear = false },
                        onConfirm: { confirmingClear = false; onClear() }
                    )
                } else {
                    Button { confirmingClear = true } label: {
                        IKSRow {
                            Text(clearing ? "Clearing…" : "Clear cache").foregroundStyle(IK.red)
                            Spacer(minLength: 0)
                            if clearing { ProgressView().controlSize(.small) }
                        }
                    }
                    .buttonStyle(.plain)
                    .disabled(clearing)
                }
            }
            IKSFooter("Keeps recent conversations here so they stay readable when the server is unreachable. Lowering the cap trims it now.")
        }
        .onChange(of: CostStored(mode: costMode, value: costStored), initial: true) { old, new in
            // What's typed stays while it still means the stored value
            // ("0.5" for 0.50); a mode switch always shows the new unit's.
            if old.mode != new.mode || CostThresholdText.parse(costText) != new.value {
                costText = costMode == .share ? CostThresholdText.share(new.value) : CostThresholdText.dollars(new.value)
            }
        }
        .task(id: costText) {
            try? await Task.sleep(for: costCommitDelay)
            guard !Task.isCancelled else { return }
            commitCost()
        }
        .onDisappear { commitCost() }
    }

    private struct CostStored: Equatable {
        let mode: PsmithCostWarningMode
        let value: Double
    }

    private var costStored: Double { costMode == .share ? costSharePercent : costFixedUSD }

    private var costInvalid: Bool {
        let v = CostThresholdText.parse(costText)
        return costMode == .share ? !CostThresholdText.validShare(v) : !CostThresholdText.validAmount(v)
    }

    /// Saves what's typed when it is a valid value that isn't the stored one.
    private func commitCost() {
        guard !costInvalid, let v = CostThresholdText.parse(costText), v != costStored else { return }
        if costMode == .share { onSetCostShare(v) } else { onSetCostFixed(v) }
    }

    private var costFooter: String {
        let own = "A model can set its own amount in its settings."
        switch costMode {
        case .share:
            let example = CostThresholdText.amount(costSharePercent / 100 * 5)
            return "Warns when a message’s input is predicted to cost more than \(CostThresholdText.percent(costSharePercent)) of the model’s price per million input tokens. That is \(example) on a $5 model. \(own)"
        case .fixed:
            return "Warns when a message’s input is predicted to cost more than \(CostThresholdText.amount(costFixedUSD)), the same amount on every model. \(own)"
        }
    }

    private var warnMenu: some View {
        Menu {
            Picker("Warn at", selection: Binding(get: { warnTokens }, set: { onSetWarn($0) })) {
                Text("Off").tag(Int32(0))
                ForEach(Self.presets, id: \.self) { Text("\(ContextWarning.compact($0)) tokens").tag($0) }
                if warnTokens > 0, !Self.presets.contains(warnTokens) {
                    Text("\(ContextWarning.compact(warnTokens)) tokens").tag(warnTokens)
                }
            }
            Button("Custom…") {
                customText = warnTokens > 0 ? String(warnTokens / 1_000) : ""
                editingCustom = true
            }
        } label: {
            IKSRow {
                Text("Warn at").foregroundStyle(IK.text).frame(maxWidth: .infinity, alignment: .leading)
                Text(warnTokens == 0 ? "Off" : "\(ContextWarning.compact(warnTokens)) tokens")
                    .font(.system(size: 15)).foregroundStyle(IK.secondary)
                Image(systemName: "chevron.up.chevron.down").font(.system(size: 12, weight: .semibold)).foregroundStyle(IK.chevron)
            }
        }
        .buttonStyle(.plain)
    }

    /// Custom size, edited in place: thousands of tokens, 1 to 2,000.
    private var customRow: some View {
        IKSRow {
            TextField("Thousands of tokens", text: $customText)
                .keyboardType(.numberPad)
                .font(.system(size: 15, design: .monospaced))
                .accessibilityLabel("Warn at, in thousands of tokens")
            Button("Cancel") { editingCustom = false }.ikButton()
            Button("Save") {
                if let k = Int32(customText.trimmingCharacters(in: .whitespaces)), k > 0, k <= 2_000 {
                    onSetWarn(k * 1_000)
                }
                editingCustom = false
            }
            .ikButton(.primary)
        }
    }
}
