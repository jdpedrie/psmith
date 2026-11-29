import SwiftUI
import XCTest
@testable import PsmithiOS
import PsmithKit
import PsmithUI

/// The cost warning boards' content: forecasts for each wording and the
/// models the settings boards price.
@MainActor
enum CostBoard {
    /// Cold since `ago`: "Cache expired · about $0.94".
    static func expired(_ now: Date = Date()) -> CostForecast {
        CostForecast(thresholdUSD: 0.50, thresholdSource: .globalShare, sharePercent: 10,
                     warmCostUSD: 0.081, coldCostUSD: 0.94, cacheExpiresAt: nil, coldReason: .expired,
                     inputTokens: 151_000, cachedTokens: 150_000, inputPerMillion: 5,
                     cacheReadPerMillion: 0.5, cacheWritePerMillion: 6.25)
    }

    /// Warm until `expiry`, cold and over the threshold after it.
    static func expiring(at expiry: Date) -> CostForecast {
        CostForecast(thresholdUSD: 0.50, thresholdSource: .globalShare, sharePercent: 10,
                     warmCostUSD: 0.081, coldCostUSD: 0.94, cacheExpiresAt: expiry, coldReason: .expired,
                     inputTokens: 151_000, cachedTokens: 150_000, inputPerMillion: 5,
                     cacheReadPerMillion: 0.5, cacheWritePerMillion: 6.25)
    }

    static var modelChanged: CostForecast {
        CostForecast(thresholdUSD: 0.50, thresholdSource: .globalShare, sharePercent: 10,
                     warmCostUSD: 0.94, coldCostUSD: 0.94, cacheExpiresAt: nil, coldReason: .modelChanged,
                     inputTokens: 151_000, inputPerMillion: 5)
    }

    /// Warm and still over the threshold: "About $0.52 to send".
    static var large: CostForecast {
        CostForecast(thresholdUSD: 0.50, thresholdSource: .globalShare, sharePercent: 10,
                     warmCostUSD: 0.52, coldCostUSD: 5.10, cacheExpiresAt: Date().addingTimeInterval(3_600),
                     coldReason: .expired, inputTokens: 1_020_000, cachedTokens: 1_000_000, inputPerMillion: 5,
                     cacheReadPerMillion: 0.5)
    }

    static func hooks(_ forecast: CostForecast?) -> CostLabelHooks { CostLabelHooks(forecast: forecast) }

    static func priced(_ id: String, _ name: String, input: Double, output: Double, cacheRead: Double, cacheWrite: Double,
                       defaults: PsmithCallSettings? = nil, costWarningUSD: Double? = nil) -> PsmithUserModel {
        PsmithUserModel(
            providerID: "provider-anthropic", modelID: id, displayName: name, contextWindow: 200_000, maxOutputTokens: 32_000,
            pricing: PsmithModelPricing(inputPerMillion: input, outputPerMillion: output,
                                        cacheReadPerMillion: cacheRead, cacheWritePerMillion: cacheWrite),
            knowledgeCutoff: nil, modalities: ["text", "image"],
            capabilities: PsmithModelCapabilities(streaming: true, thinking: true, toolUse: true, vision: true,
                                                  promptCaching: false),
            favorite: false, defaultSettings: defaults, metadataSource: "catalog", costWarningUSD: costWarningUSD)
    }

    /// The boards price Opus at $5 / $25 so the figures agree with the
    /// $0.50 example.
    static var opus: PsmithUserModel {
        priced("claude-opus-4-7", "Claude Opus 4.7", input: 5, output: 25, cacheRead: 0.5, cacheWrite: 6.25,
               defaults: PsmithCallSettings(temperature: 0.7))
    }

    static var haikuCustom: PsmithUserModel {
        priced("claude-haiku-4-5", "Claude Haiku 4.5", input: 1, output: 5, cacheRead: 0.1, cacheWrite: 1.25,
               costWarningUSD: 0.05)
    }

    /// One composer as the wording board draws it: at `width`, beside
    /// `modelName`, with the pane as wide as the board's device.
    static func composer(_ forecast: CostForecast, width: CGFloat, pane: CGFloat, modelName: String = "Claude Opus 4.7",
                         draft: String = "") -> some View {
        let app = SnapshotStubs.makeAppModel(models: [Convo.opus, Convo.haiku], profiles: Board.profiles)
        let convos = SnapshotStubs.makeConversationsModel(client: app.client, conversations: Board.mainList,
                                                         profiles: Board.profiles)
        let vm = Convo.model(Convo.conversation, client: app.client, draft: draft)
        if modelName != "Claude Opus 4.7" {
            let other = SnapshotFixtures.userModel(modelID: "other-model", displayName: modelName)
            vm.availableModels.append(other)
            vm.selectedModelID = "other-model"
        }
        return Composer(model: vm, ui: ConversationUIState())
            .frame(width: width)
            .environment(app)
            .environment(convos)
            .environment(\.chatPaneWidth, pane)
            .environment(\.costLabelHooks, hooks(forecast))
    }
}

/// Renders the cost warning and context meter boards with their own
/// content, dark and light, for laying over the boards.
@MainActor
final class CostWarningProbeTests: XCTestCase {
    private let wide = [IKRender.Size(label: "600", width: 600, height: 760)]

    // MARK: Conversation

    func testContextMeterWarn() {
        IKRender.shoot("ContextMeterWarn") {
            ConversationProbeTests.screen(.init(tokenCount: 93_000, warningLevel: 100_000))
        }
    }

    func testContextMeterStates() {
        IKRender.shoot("ContextMeterStates", sizes: [IKRender.Size(label: "390", width: 390, height: 300)]) {
            HStack(spacing: 4) {
                ForEach([40_000, 90_000, 100_000, 140_000, 0] as [Int32], id: \.self) { tokens in
                    let level: Int32 = tokens == 0 ? 0 : 100_000
                    VStack(spacing: 10) {
                        ContextMeterRing(meter: .evaluate(tokens: tokens == 0 ? 50_000 : tokens, warningLevel: level))
                            .scaleEffect(2)
                            .frame(width: 66, height: 66)
                            .ikGlass(in: Circle())
                        Text(tokens == 0 ? "None set" : "\(tokens / 1_000)k").font(.system(size: 12.5))
                            .foregroundStyle(IK.secondary)
                    }
                    .frame(maxWidth: .infinity)
                }
            }
            .padding(.horizontal, 12)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Theme.slate.chrome.ignoresSafeArea())
        }
    }

    func testCostLabel() {
        IKRender.shoot("CostLabel") {
            ConversationProbeTests.screen(.init(tokenCount: 41_000, draft: "And on older phones?", warningLevel: 100_000))
                .environment(\.costLabelHooks, CostBoard.hooks(CostBoard.expired()))
        }
    }

    func testCostLabelStates() {
        IKRender.shoot("CostLabelStates", sizes: wide) {
            VStack(alignment: .leading, spacing: 24) {
                CostBoard.composer(CostBoard.expired(), width: 568, pane: 600)
                CostBoard.composer(CostBoard.modelChanged, width: 568, pane: 600)
                CostBoard.composer(CostBoard.large, width: 568, pane: 600)
                CostBoard.composer(CostBoard.expired(), width: 366, pane: 390)
                CostBoard.composer(CostBoard.expired(), width: 366, pane: 390, modelName: "Claude Sonnet 4.5")
            }
            .padding(16)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .background(Theme.slate.chrome.ignoresSafeArea())
        }
    }

    func testInfoCostWarning() {
        IKRender.shoot("InfoCostWarning") {
            let vm = PagesBoard.viewModel()
            vm.availableModels = [CostBoard.priced("claude-opus-4-7", "Claude Opus 4.7", input: 5, output: 25, cacheRead: 0.5,
                                                   cacheWrite: 6.25, defaults: PsmithCallSettings(explicitCache: false))]
            let app = PagesBoard.app()
            let convos = SnapshotStubs.makeConversationsModel(client: app.client, conversations: [PagesBoard.conversation],
                                                             profiles: Board.profiles)
            return PushedHost { ConversationInfoScreen(model: vm, tab: .settings, autoload: false) }
                .environment(app).environment(convos)
        }
    }

    // MARK: Settings

    private func general(_ mode: PsmithCostWarningMode) -> some View {
        SettingsPushed {
            SettingsGeneralScreen(warnTokens: 100_000, warnError: nil, onSetWarn: { _ in },
                                  usedBytes: Int(38.4 * 1_048_576), capMB: .constant(100), clearing: false,
                                  confirmingClear: .constant(false), onClear: {}, costMode: mode)
        }
        .settingsEnvironment(SettingsBoard.app())
    }

    func testGeneralCostShare() { IKRender.shoot("GeneralCostShare") { self.general(.share) } }

    func testGeneralCostFixed() { IKRender.shoot("GeneralCostFixed") { self.general(.fixed) } }

    func testModelCostGlobal() {
        IKRender.shoot("ModelCostGlobal") {
            PushedHost { ModelDetailScreen(provider: ModelsBoard.anthropic, mode: .edit(CostBoard.opus)) }
                .environment(ModelsBoard.app())
        }
    }

    func testModelCostCustom() {
        IKRender.shoot("ModelCostCustom") {
            PushedHost { ModelDetailScreen(provider: ModelsBoard.anthropic, mode: .edit(CostBoard.haikuCustom)) }
                .environment(ModelsBoard.app())
        }
    }
}
