import Testing
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI
import SnapshotHarness

/// The "Proposed 27 Nov" boards as snapshots: the context meter on the
/// header chip, the composer's cost label, the inspector's read-only cost
/// warning, and the cost warning groups in General and on a model's page.
@MainActor
struct CostSnapshots {
    private static let window = [("default", CGSize(width: 1280, height: 800))]

    /// The boards' forecast: a $5 model, 150k of context, a $0.50 level.
    static func forecast(
        warm: Double = 0.08, cold: Double = 0.94, expires: Date? = nil,
        reason: CostForecast.ColdReason = .expired,
        input: Int32 = 150_000, cached: Int32 = 0,
        threshold: Double = 0.50, source: CostForecast.ThresholdSource = .globalShare
    ) -> CostForecast {
        CostForecast(thresholdUSD: threshold, thresholdSource: source, sharePercent: source == .globalShare ? 10 : nil,
                     warmCostUSD: warm, coldCostUSD: cold, cacheExpiresAt: expires, coldReason: reason,
                     inputTokens: input, cachedTokens: cached,
                     inputPerMillion: 5, cacheReadPerMillion: 0.50, cacheWritePerMillion: 6.25)
    }

    /// The main window on the boards' conversation.
    private func window(
        tokens: Int32 = 149_000,
        preferences: PsmithUserPreferences = PsmithUserPreferences(contextWarningTokens: 160_000),
        forecast: CostForecast? = nil,
        draft: String = "",
        configure: (ConversationViewModel, Navigator) -> Void = { _, _ in }
    ) -> some View {
        let app = SnapshotStubs.makeAppModel(profiles: BoardProbe.profiles, connectivityState: .online)
        let convos = SnapshotStubs.makeConversationsModel(client: app.client, conversations: BoardProbe.conversations,
                                                          profiles: BoardProbe.profiles, selectedID: "c-scroll")
        let model = SnapshotStubs.makeConversationViewModel(
            conversation: BoardProbe.conversations[1], client: app.client, messages: BoardProbe.thread, tokenCount: tokens)
        model.draft = draft
        let navigator = Navigator()
        configure(model, navigator)
        return PsmithMacEnvironment(app: app, convos: convos, navigator: navigator, windowState: WindowState()) {
            BoardProbe.Window(convos: convos, model: model)
                .environment(\.theme, .slate)
                .environment(\.preferencesPreview, preferences)
                .environment(\.costForecastPreview, forecast)
                .background(Theme.slate.chrome)
        }
    }

    // MARK: Context meter

    /// Board CostMeter: 149k against a 160k warning level, so the ring is
    /// 93% full and yellow, and nothing about it shows in the transcript.
    @Test func meterAt93Percent() {
        assertViewSnapshots(window(), sizes: Self.window)
    }

    /// Board CostMeterStates: neutral, yellow from 90%, red and full from
    /// 100%, and the empty track with no warning level.
    @Test func meterStates() {
        func control(_ tokens: Int32, level: Int32) -> some View {
            MKCapsule {
                ContextChip(tokens: tokens, meter: ContextMeter.evaluate(tokens: tokens, warningLevel: level), hasLevel: level > 0) {}
            }
        }
        func large(_ tokens: Int32, level: Int32) -> some View {
            ContextRing(meter: ContextMeter.evaluate(tokens: tokens, warningLevel: level), size: 64)
        }
        assertViewSnapshots(
            Grid(horizontalSpacing: 28, verticalSpacing: 18) {
                GridRow { large(64_000, level: 160_000); large(144_000, level: 160_000); large(174_000, level: 160_000); large(64_000, level: 0) }
                GridRow { control(64_000, level: 160_000); control(144_000, level: 160_000); control(174_000, level: 160_000); control(64_000, level: 0) }
            }
            .padding(24)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Theme.slate.chrome),
            sizes: [("states", CGSize(width: 440, height: 170))])
    }

    // MARK: Cost label

    private static let draft = "Pick this up again. Does the same fix cover the summary card in the inspector?"

    /// Board CostLabel.
    @Test func labelWhenTheCacheExpired() {
        assertViewSnapshots(window(forecast: Self.forecast(), draft: Self.draft), sizes: Self.window)
    }

    @Test func labelWhenTheModelChanged() {
        assertViewSnapshots(window(forecast: Self.forecast(reason: .modelChanged), draft: Self.draft), sizes: Self.window)
    }

    /// A warm cache and a very large context: no reason, only the amount.
    @Test func labelWhenAWarmSendIsOverTheLevel() {
        let f = Self.forecast(warm: 0.52, cold: 6.16, expires: .distantFuture, input: 984_800, cached: 980_000)
        assertViewSnapshots(window(forecast: f, draft: Self.draft), sizes: Self.window)
    }

    /// Under the level the row is as it was. The composer is the same
    /// height here as in the three above.
    @Test func noLabelUnderTheLevel() {
        let f = Self.forecast(expires: .distantFuture, input: 150_000, cached: 140_000)
        assertViewSnapshots(window(forecast: f, draft: Self.draft), sizes: Self.window)
    }

    // MARK: Inspector

    private static let inspectorSize = [("inspector", CGSize(width: 340, height: 640))]

    /// The Settings tab with its call settings loaded, on the inspector's ground.
    private func inspector(_ forecast: CostForecast?) -> some View {
        var own = PsmithCallSettings()
        own.temperature = 0.7
        let model = SnapshotStubs.makeConversationViewModel(
            conversationCallSettingsDraft: own, resolvedCallSettings: PsmithCallSettings(temperature: 1.0),
            settingsResolvedProfile: SnapshotFixtures.profile())
        let env = SnapshotEnvironment.standard(conversations: [model.conversation], selectedID: model.conversation.id)
        return PsmithMacEnvironment(app: env.app, convos: env.convos, navigator: env.navigator, windowState: env.windowState) {
            ConversationInspector(model: model, tab: .constant(.settings), preparesSettings: false)
                .environment(\.theme, .slate)
                .environment(\.costForecastPreview, forecast)
                .background(MKWell())
        }
    }

    /// Board CostInspector.
    @Test func inspectorCostWarningFromAShare() {
        assertViewSnapshots(inspector(Self.forecast(expires: .distantFuture)), sizes: Self.inspectorSize)
    }

    @Test func inspectorCostWarningFromAFixedAmount() {
        assertViewSnapshots(inspector(Self.forecast(expires: .distantFuture, threshold: 0.75, source: .globalFixed)), sizes: Self.inspectorSize)
    }

    @Test func inspectorCostWarningFromTheModel() {
        assertViewSnapshots(inspector(Self.forecast(expires: .distantFuture, threshold: 0.05, source: .model)), sizes: Self.inspectorSize)
    }

    // MARK: Settings

    private static let settingsSize = [("window", CGSize(width: 1052, height: 900))]

    private func settings(_ pane: SettingsCategory, preferences: PsmithUserPreferences,
                          providers: ProvidersViewModel = SnapshotStubs.makeProvidersModel()) -> some View {
        let env = SnapshotEnvironment.standard(navMode: .settings)
        env.navigator.settingsCategory = pane
        return PsmithMacEnvironment(app: env.app, convos: env.convos, navigator: env.navigator, windowState: env.windowState) {
            SettingsView(providersModel: providers, profilesModel: SnapshotStubs.makeProfilesModel(),
                         mcpServersModel: SnapshotStubs.makeMCPServersModel())
                .environment(\.preferencesPreview, preferences)
        }
    }

    /// Board CostGeneralShare.
    @Test func generalCostWarningAsAShare() {
        assertViewSnapshots(settings(.general, preferences: PsmithUserPreferences(contextWarningTokens: 160_000)), sizes: Self.settingsSize)
    }

    /// Board CostGeneralFixed.
    @Test func generalCostWarningAsAFixedAmount() {
        let prefs = PsmithUserPreferences(contextWarningTokens: 160_000, costWarningMode: .fixed)
        assertViewSnapshots(settings(.general, preferences: prefs), sizes: Self.settingsSize)
    }

    static func model(input: Double, costWarningUSD: Double?) -> PsmithUserModel {
        PsmithUserModel(
            providerID: "provider-anthropic", modelID: "claude-opus-4-7", displayName: "Claude Opus 4.7",
            contextWindow: 200_000, maxOutputTokens: 32_000,
            pricing: PsmithModelPricing(inputPerMillion: input, outputPerMillion: input * 5,
                                        cacheReadPerMillion: input / 10, cacheWritePerMillion: input * 1.25),
            knowledgeCutoff: "2026-01", modalities: ["text", "image"],
            capabilities: PsmithModelCapabilities(streaming: true, thinking: true, toolUse: true, vision: true, promptCaching: true),
            favorite: true, metadataSource: "catalog", costWarningUSD: costWarningUSD)
    }

    private func modelPage(_ model: PsmithUserModel) -> some View {
        let providers = SnapshotStubs.makeProvidersModel(enabledModels: [model])
        providers.detailMode = .editingModel(model.modelID)
        return settings(.models, preferences: PsmithUserPreferences(), providers: providers)
    }

    /// Board CostModelInherit: a $5 model under the default 10% share.
    @Test func modelPageCostWarningFromGeneral() {
        assertViewSnapshots(modelPage(Self.model(input: 5, costWarningUSD: nil)), sizes: Self.settingsSize)
    }

    /// Board CostModelCustom: a $1 model warning at its own $0.05.
    @Test func modelPageWithItsOwnCostWarning() {
        assertViewSnapshots(modelPage(Self.model(input: 1, costWarningUSD: 0.05)), sizes: Self.settingsSize)
    }
}
