import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// Pure tests for the cost forecast's client-side logic: when a warning
/// shows, what it says, and the context meter. No server.
@Suite("CostForecast logic")
struct CostForecastLogicTests {
    private let t0 = Date(timeIntervalSince1970: 1_800_000_000)

    private func forecast(
        threshold: Double = 0.50,
        warm: Double = 0.08,
        cold: Double = 0.94,
        expiresIn: TimeInterval? = 240,
        reason: CostForecast.ColdReason = .expired
    ) -> CostForecast {
        CostForecast(
            thresholdUSD: threshold,
            thresholdSource: .globalShare,
            sharePercent: 10,
            warmCostUSD: warm,
            coldCostUSD: cold,
            cacheExpiresAt: expiresIn.map { t0.addingTimeInterval($0) },
            coldReason: reason
        )
    }

    // MARK: warning(at:)

    @Test("a warm send under the threshold shows nothing")
    func warmUnderThreshold() {
        #expect(forecast().warning(at: t0) == nil)
        #expect(forecast().warning(at: t0.addingTimeInterval(239.9)) == nil)
    }

    @Test("once the cache expires the cold cost shows, with the reason")
    func coldAfterExpiry() {
        let w = forecast().warning(at: t0.addingTimeInterval(241))
        #expect(w == CostWarning(amountUSD: 0.94, reason: .cacheExpired))
    }

    @Test("the expiry instant itself is cold")
    func expiryInstantIsCold() {
        let f = forecast()
        #expect(f.isWarm(at: t0.addingTimeInterval(239.999)))
        #expect(!f.isWarm(at: t0.addingTimeInterval(240)))
        #expect(f.warning(at: t0.addingTimeInterval(240))?.reason == .cacheExpired)
        #expect(f.cost(at: t0) == 0.08)
        #expect(f.cost(at: t0.addingTimeInterval(240)) == 0.94)
    }

    @Test("no expiry means cold already")
    func absentExpiryIsCold() {
        #expect(forecast(expiresIn: nil).warning(at: t0) == CostWarning(amountUSD: 0.94, reason: .cacheExpired))
        #expect(forecast(expiresIn: nil, reason: .modelChanged).warning(at: t0) == CostWarning(amountUSD: 0.94, reason: .modelChanged))
        #expect(forecast(expiresIn: nil, reason: .none).warning(at: t0) == CostWarning(amountUSD: 0.94, reason: .none))
    }

    @Test("the threshold is exclusive: a cost equal to it shows nothing")
    func thresholdIsStrict() {
        #expect(forecast(threshold: 0.94, expiresIn: nil).warning(at: t0) == nil)
        #expect(forecast(threshold: 0.9399, expiresIn: nil).warning(at: t0) != nil)
        #expect(forecast(threshold: 0.08).warning(at: t0) == nil)
        #expect(forecast(threshold: 0.0799).warning(at: t0) != nil)
    }

    @Test("a warm send over the threshold warns without blaming the cache")
    func warmOverThresholdHasNoReason() {
        // The server's reason describes the cold cost. While the warm
        // cost is the one shown, it does not apply.
        let f = forecast(threshold: 0.05, reason: .expired)
        #expect(f.warning(at: t0) == CostWarning(amountUSD: 0.08, reason: .none))
        #expect(f.warning(at: t0.addingTimeInterval(300)) == CostWarning(amountUSD: 0.94, reason: .cacheExpired))
    }

    @Test("a cold cost under the threshold shows nothing, whatever the reason")
    func coldUnderThreshold() {
        #expect(forecast(threshold: 2, expiresIn: nil, reason: .modelChanged).warning(at: t0) == nil)
    }

    // MARK: nextChange(after:)

    @Test("the next change is the cache expiry, while it is still ahead")
    func nextChange() {
        let f = forecast()
        #expect(f.nextChange(after: t0) == t0.addingTimeInterval(240))
        #expect(f.nextChange(after: t0.addingTimeInterval(240)) == nil)
        #expect(f.nextChange(after: t0.addingTimeInterval(500)) == nil)
        #expect(forecast(expiresIn: nil).nextChange(after: t0) == nil)
    }

    // MARK: wording

    @Test("the three wordings, the short form, and the accessibility sentence")
    func wording() {
        let expired = CostWarning(amountUSD: 0.9375, reason: .cacheExpired)
        #expect(expired.label == "Cache expired · about $0.94")
        #expect(expired.shortLabel == "about $0.94")
        #expect(expired.accessibilityLabel == "Cache expired, about $0.94 to send")

        let changed = CostWarning(amountUSD: 0.9375, reason: .modelChanged)
        #expect(changed.label == "Model changed · about $0.94")
        #expect(changed.shortLabel == "about $0.94")
        #expect(changed.accessibilityLabel == "Model changed, about $0.94 to send")

        let plain = CostWarning(amountUSD: 0.52, reason: .none)
        #expect(plain.label == "About $0.52 to send")
        #expect(plain.shortLabel == "about $0.52")
        #expect(plain.accessibilityLabel == "About $0.52 to send")
    }

    @Test("amounts: two decimals, and under a cent says so")
    func amounts() {
        #expect(CostWarning.formatAmount(0.9375) == "$0.94")
        #expect(CostWarning.formatAmount(0.52) == "$0.52")
        #expect(CostWarning.formatAmount(0.5) == "$0.50")
        #expect(CostWarning.formatAmount(0.01) == "$0.01")
        #expect(CostWarning.formatAmount(12) == "$12.00")
        #expect(CostWarning.formatAmount(1234.5) == "$1234.50")
        #expect(CostWarning.formatAmount(0.0099) == "under $0.01")
        #expect(CostWarning.formatAmount(0) == "under $0.01")

        let tiny = CostWarning(amountUSD: 0.004, reason: .cacheExpired)
        #expect(tiny.shortLabel == "under $0.01")
        #expect(tiny.label == "Cache expired · under $0.01")
        #expect(tiny.accessibilityLabel == "Cache expired, under $0.01 to send")
        #expect(CostWarning(amountUSD: 0.004, reason: .none).label == "Under $0.01 to send")
    }

    // MARK: CostThreshold

    @Test("the client resolves a threshold the way the server does")
    func thresholdResolution() {
        var prefs = PsmithUserPreferences.defaults
        #expect(CostThreshold.resolve(preferences: prefs, modelOverrideUSD: nil, inputPerMillion: 5) == CostThreshold(usd: 0.5, source: .globalShare))
        #expect(CostThreshold.resolve(preferences: prefs, modelOverrideUSD: nil, inputPerMillion: 1) == CostThreshold(usd: 0.1, source: .globalShare))
        #expect(CostThreshold.resolve(preferences: prefs, modelOverrideUSD: nil, inputPerMillion: nil) == nil)
        #expect(CostThreshold.resolve(preferences: prefs, modelOverrideUSD: nil, inputPerMillion: 0) == nil)
        #expect(CostThreshold.resolve(preferences: prefs, modelOverrideUSD: 2, inputPerMillion: nil) == CostThreshold(usd: 2, source: .model))

        prefs.costWarningMode = .fixed
        prefs.costWarningFixedUSD = 0.75
        #expect(CostThreshold.resolve(preferences: prefs, modelOverrideUSD: nil, inputPerMillion: nil) == CostThreshold(usd: 0.75, source: .globalFixed))
        #expect(CostThreshold.resolve(preferences: prefs, modelOverrideUSD: 2, inputPerMillion: 5) == CostThreshold(usd: 2, source: .model))

        let model = PsmithUserModel(
            providerID: "p", modelID: "m", displayName: "M", contextWindow: nil, maxOutputTokens: nil,
            pricing: PsmithModelPricing(inputPerMillion: 3, outputPerMillion: nil, cacheReadPerMillion: nil, cacheWritePerMillion: nil),
            knowledgeCutoff: nil, modalities: [], capabilities: nil, favorite: false, costWarningUSD: 0.2
        )
        #expect(CostThreshold.resolve(preferences: .defaults, model: model) == CostThreshold(usd: 0.2, source: .model))
    }

    // MARK: ContextMeter

    @Test("the meter: fraction capped at 1, near from 90%, over from 100%")
    func contextMeter() {
        #expect(ContextMeter.evaluate(tokens: 0, warningLevel: 100_000) == ContextMeter(fraction: 0, state: .normal))
        #expect(ContextMeter.evaluate(tokens: 50_000, warningLevel: 100_000) == ContextMeter(fraction: 0.5, state: .normal))
        #expect(ContextMeter.evaluate(tokens: 89_999, warningLevel: 100_000).state == .normal)
        #expect(ContextMeter.evaluate(tokens: 90_000, warningLevel: 100_000) == ContextMeter(fraction: 0.9, state: .near))
        #expect(ContextMeter.evaluate(tokens: 99_999, warningLevel: 100_000).state == .near)
        #expect(ContextMeter.evaluate(tokens: 100_000, warningLevel: 100_000) == ContextMeter(fraction: 1, state: .over))
        #expect(ContextMeter.evaluate(tokens: 250_000, warningLevel: 100_000) == ContextMeter(fraction: 1, state: .over))
    }

    @Test("no warning level, or no token count, reads empty")
    func contextMeterWithoutLevel() {
        let empty = ContextMeter(fraction: 0, state: .normal)
        #expect(ContextMeter.evaluate(tokens: 250_000, warningLevel: 0) == empty)
        #expect(ContextMeter.evaluate(tokens: 250_000, warningLevel: -1) == empty)
        #expect(ContextMeter.evaluate(tokens: nil, warningLevel: 100_000) == empty)
    }

    // MARK: cached preferences

    @Test("preferences cached before the cost fields existed still decode")
    func oldCachedPreferencesDecode() throws {
        let old = Data(#"{"contextWarningTokens":75000}"#.utf8)
        let prefs = try JSONDecoder().decode(PsmithUserPreferences.self, from: old)
        #expect(prefs.contextWarningTokens == 75_000)
        #expect(prefs.costWarningMode == .share)
        #expect(prefs.costWarningSharePercent == 10)
        #expect(prefs.costWarningFixedUSD == 0.5)

        let current = PsmithUserPreferences(contextWarningTokens: 1, costWarningMode: .fixed, costWarningSharePercent: 2.5, costWarningFixedUSD: 3)
        #expect(try JSONDecoder().decode(PsmithUserPreferences.self, from: JSONEncoder().encode(current)) == current)
    }
}

/// Layer 1 tests for the cost forecast against a real psmithd: the
/// preferences and model override that set the threshold, the forecast
/// RPC, and the view model that holds it.
///
/// The fake model prices at $4 input and $0.40 cache read per million.
/// Its replies report a 150,000-token prompt (140,000 cached) and 1,000
/// completion tokens, so the next send is 151,000 tokens:
///   warm  = 150,000 x 0.40 + 1,000 x 4.00 = $0.064
///   cold  = 151,000 x 4.00              = $0.604
/// against a default threshold of 10% of $4 = $0.40.
@Suite("CostForecast", .serialized)
@MainActor
struct CostForecastTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    private struct Ready {
        let client: PsmithClient
        let fake: FakeProvider
        let provider: PsmithUserModelProvider
        let model: PsmithUserModel
        let conversation: PsmithConversation
        let hub: StreamHub
        let vm: ConversationViewModel
    }

    private static let warm = 0.064
    private static let cold = 0.604

    private func makeReady(_ prefix: String, priced: Bool = true, withCompression: Bool = false) async throws -> Ready {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: prefix)
        let seeded = try await Fixtures.seedReadyToChat(client: client, withCompression: withCompression)
        seeded.fake.setUsage(promptTokens: 150_000, cachedTokens: 140_000, completionTokens: 1_000)
        var model = seeded.model
        if priced {
            model = try await Fixtures.priceModel(
                client: client, providerID: seeded.provider.id, modelID: seeded.model.modelID,
                inputPerMillion: 4, cacheReadPerMillion: 0.4
            )
        }
        let conv = try await client.conversations.create(profileID: seeded.profile.id, settings: nil)
        let hub = StreamHub(subscriber: client.streams)
        let vm = ConversationViewModel(
            conversation: conv,
            client: client,
            hub: hub,
            onTerminal: { },
            localTitler: nil
        )
        return Ready(client: client, fake: seeded.fake, provider: seeded.provider, model: model, conversation: conv, hub: hub, vm: vm)
    }

    private func waitFor(deadlineSeconds: Double = 15.0, _ predicate: @MainActor () -> Bool) async {
        let limit = Date().addingTimeInterval(deadlineSeconds)
        while Date() < limit {
            if predicate() { return }
            await Task.yield()
            try? await Task.sleep(nanoseconds: 5_000_000)
        }
    }

    /// Sends and waits until the reply has landed AND the forecast that
    /// follows it has been fetched.
    private func sendAndAwait(_ vm: ConversationViewModel, text: String = "hi") async {
        let before = vm.messages.count
        vm.draft = text
        await vm.send()
        await waitFor {
            vm.streamRunID == nil && !vm.sending
                && vm.messages.count >= before + 2
                && vm.messages.last?.role == .assistant
        }
        await waitFor(deadlineSeconds: 5) { vm.costForecast != nil }
    }

    private func near(_ a: Double?, _ b: Double) -> Bool {
        guard let a else { return false }
        return abs(a - b) < 1e-9
    }

    // MARK: - Preferences

    @Test("cost warning preferences default to a 10% share and a $0.50 fixed amount")
    func preferenceDefaults() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "cost-pref-default")
        let prefs = try await client.preferences.get()
        #expect(prefs.costWarningMode == .share)
        #expect(prefs.costWarningSharePercent == 10)
        #expect(prefs.costWarningFixedUSD == 0.5)
        #expect(prefs == .defaults)
    }

    @Test("each cost warning preference is stored, sparse, and seen on other devices")
    func preferenceUpdates() async throws {
        let (phone, user) = try await TestSession.freshUser(server: server, usernamePrefix: "cost-pref-sync")
        _ = try await phone.preferences.update(contextWarningTokens: 80_000)
        #expect(try await phone.preferences.update(costWarningMode: .fixed).costWarningMode == .fixed)
        #expect(try await phone.preferences.update(costWarningSharePercent: 2.5).costWarningSharePercent == 2.5)
        let written = try await phone.preferences.update(costWarningFixedUSD: 1.25)
        #expect(written == PsmithUserPreferences(contextWarningTokens: 80_000, costWarningMode: .fixed, costWarningSharePercent: 2.5, costWarningFixedUSD: 1.25))

        let mac = try await TestSession.secondClient(server: server, for: user)
        #expect(try await mac.preferences.get() == written)
        #expect(try await mac.preferences.update(costWarningMode: .share).costWarningMode == .share)
    }

    @Test("out-of-range cost warning preferences are refused")
    func preferenceBounds() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "cost-pref-bounds")
        for bad in [0.0, -1.0, 1000.5] {
            await #expect(throws: (any Error).self) {
                _ = try await client.preferences.update(costWarningSharePercent: bad)
            }
        }
        for bad in [0.0, -0.5] {
            await #expect(throws: (any Error).self) {
                _ = try await client.preferences.update(costWarningFixedUSD: bad)
            }
        }
        #expect(try await client.preferences.get() == .defaults)
    }

    @Test("the preferences view model sets each cost field optimistically and keeps the server's answer")
    func preferencesViewModel() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "cost-pref-vm")
        let vm = PreferencesViewModel(client: client)
        await vm.load()
        await vm.setContextWarningTokens(60_000)
        await vm.setCostWarningMode(.fixed)
        await vm.setCostWarningSharePercent(25)
        await vm.setCostWarningFixedUSD(2)
        #expect(vm.error == nil)
        let want = PsmithUserPreferences(contextWarningTokens: 60_000, costWarningMode: .fixed, costWarningSharePercent: 25, costWarningFixedUSD: 2)
        #expect(vm.preferences == want)

        let fresh = PreferencesViewModel(client: client)
        await fresh.load()
        #expect(fresh.preferences == want)
    }

    @Test("a refused cost preference rolls the view model back and reports it")
    func preferencesViewModelRollsBack() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "cost-pref-rollback")
        let vm = PreferencesViewModel(client: client)
        await vm.load()
        await vm.setCostWarningSharePercent(-3)
        #expect(vm.preferences.costWarningSharePercent == 10)
        #expect(vm.error != nil)
        await vm.setCostWarningFixedUSD(0)
        #expect(vm.preferences.costWarningFixedUSD == 0.5)
        #expect(vm.error != nil)

        let dead = PreferencesViewModel(client: PsmithClient(
            host: URL(string: "http://127.0.0.1:1")!,
            tokenStore: InMemoryTokenStore(initial: "token"),
            authState: AuthState()
        ))
        await dead.setCostWarningMode(.fixed)
        #expect(dead.preferences.costWarningMode == .share)
        #expect(dead.error != nil)
    }

    // MARK: - Model override

    @Test("a model's cost warning override is set, read back, and cleared")
    func modelOverrideRoundTrip() async throws {
        let r = try await makeReady("cost-model-override")
        #expect(r.model.costWarningUSD == nil)

        let set = try await r.client.modelProviders.setModelCostWarning(providerID: r.provider.id, modelID: r.model.modelID, usd: 0.75)
        #expect(set.costWarningUSD == 0.75)
        // Setting the override leaves the rate card alone.
        #expect(set.pricing?.inputPerMillion == 4)
        #expect(set.pricing?.cacheReadPerMillion == 0.4)
        let listed = try await r.client.modelProviders.listModels(providerID: r.provider.id)
        #expect(listed.first { $0.modelID == r.model.modelID }?.costWarningUSD == 0.75)

        // A pricing edit leaves the override alone.
        let repriced = try await Fixtures.priceModel(client: r.client, providerID: r.provider.id, modelID: r.model.modelID, inputPerMillion: 4, cacheReadPerMillion: 0.4)
        #expect(repriced.costWarningUSD == 0.75)

        let cleared = try await r.client.modelProviders.setModelCostWarning(providerID: r.provider.id, modelID: r.model.modelID, usd: nil)
        #expect(cleared.costWarningUSD == nil)
        let relisted = try await r.client.modelProviders.listModels(providerID: r.provider.id)
        #expect(relisted.first { $0.modelID == r.model.modelID }?.costWarningUSD == nil)

        await #expect(throws: (any Error).self) {
            _ = try await r.client.modelProviders.setModelCostWarning(providerID: r.provider.id, modelID: r.model.modelID, usd: 0)
        }
    }

    @Test("the providers view model sets and clears the override in its model list")
    func providersViewModelOverride() async throws {
        let r = try await makeReady("cost-model-vm")
        let vm = ProvidersViewModel(client: r.client)
        await vm.load()
        await vm.selectProvider(r.provider.id)
        #expect(vm.enabledModels.first { $0.modelID == r.model.modelID }?.costWarningUSD == nil)

        let updated = try await vm.setModelCostWarning(providerID: r.provider.id, modelID: r.model.modelID, usd: 1.5)
        #expect(updated.costWarningUSD == 1.5)
        #expect(vm.enabledModels.first { $0.modelID == r.model.modelID }?.costWarningUSD == 1.5)

        // The favorite toggle rebuilds the row; the override rides along.
        await vm.toggleModelFavorite(modelID: r.model.modelID)
        #expect(vm.enabledModels.first { $0.modelID == r.model.modelID }?.costWarningUSD == 1.5)

        try await vm.setModelCostWarning(providerID: r.provider.id, modelID: r.model.modelID, usd: nil)
        #expect(vm.enabledModels.first { $0.modelID == r.model.modelID }?.costWarningUSD == nil)

        await #expect(throws: (any Error).self) {
            try await vm.setModelCostWarning(providerID: r.provider.id, modelID: r.model.modelID, usd: -1)
        }
        #expect(vm.enabledModels.first { $0.modelID == r.model.modelID }?.costWarningUSD == nil)
    }

    // MARK: - Repository

    @Test("the forecast prices the next send warm and cold, with the resolved threshold")
    func repositoryForecast() async throws {
        let r = try await makeReady("cost-repo")
        await r.vm.load()
        await sendAndAwait(r.vm)

        let f = try #require(try await r.client.conversations.costForecast(
            conversationID: r.conversation.id, providerID: r.provider.id, modelID: r.model.modelID
        ))
        #expect(near(f.warmCostUSD, Self.warm))
        #expect(near(f.coldCostUSD, Self.cold))
        #expect(f.inputTokens == 151_000)
        #expect(f.cachedTokens == 150_000)
        #expect(f.inputPerMillion == 4)
        #expect(f.cacheReadPerMillion == 0.4)
        #expect(f.cacheWritePerMillion == nil)
        #expect(near(f.thresholdUSD, 0.4))
        #expect(f.thresholdSource == .globalShare)
        #expect(f.sharePercent == 10)
        #expect(f.coldReason == .expired)
        // The fake reports cached tokens, so the server assumes a
        // five-minute cache measured from the request.
        let expires = try #require(f.cacheExpiresAt)
        #expect(expires > Date().addingTimeInterval(200))
        #expect(expires < Date().addingTimeInterval(301))

        // With no model named the server picks the one a plain send
        // would use, which here is the same one.
        let implied = try await r.client.conversations.costForecast(conversationID: r.conversation.id)
        #expect(implied == f)
    }

    @Test("the threshold follows the preferences and the model override")
    func repositoryThresholdSources() async throws {
        let r = try await makeReady("cost-repo-threshold")
        await r.vm.load()
        await sendAndAwait(r.vm)
        func fetch() async throws -> CostForecast {
            try #require(try await r.client.conversations.costForecast(conversationID: r.conversation.id, providerID: r.provider.id, modelID: r.model.modelID))
        }

        func check(_ f: CostForecast, usd: Double, source: CostForecast.ThresholdSource, share: Double?) {
            #expect(near(f.thresholdUSD, usd))
            #expect(f.thresholdSource == source)
            #expect(f.sharePercent == share)
        }

        _ = try await r.client.preferences.update(costWarningSharePercent: 25)
        check(try await fetch(), usd: 1.0, source: .globalShare, share: 25)

        _ = try await r.client.preferences.update(costWarningMode: .fixed, costWarningFixedUSD: 0.05)
        check(try await fetch(), usd: 0.05, source: .globalFixed, share: nil)

        _ = try await r.client.modelProviders.setModelCostWarning(providerID: r.provider.id, modelID: r.model.modelID, usd: 3)
        check(try await fetch(), usd: 3, source: .model, share: nil)

        _ = try await r.client.modelProviders.setModelCostWarning(providerID: r.provider.id, modelID: r.model.modelID, usd: nil)
        check(try await fetch(), usd: 0.05, source: .globalFixed, share: nil)
    }

    @Test("an unpriced model has no forecast, and someone else's conversation is refused")
    func repositoryUnavailableAndRefused() async throws {
        let r = try await makeReady("cost-repo-unpriced", priced: false)
        await r.vm.load()
        await sendAndAwait(r.vm)
        #expect(try await r.client.conversations.costForecast(conversationID: r.conversation.id, providerID: r.provider.id, modelID: r.model.modelID) == nil)

        let (stranger, _) = try await TestSession.freshUser(server: server, usernamePrefix: "cost-repo-stranger")
        await #expect(throws: (any Error).self) {
            _ = try await stranger.conversations.costForecast(conversationID: r.conversation.id)
        }
    }

    // MARK: - ConversationViewModel

    @Test("the view model fetches a forecast on load and after each reply")
    func viewModelFetchesOnLoadAndAfterReply() async throws {
        let r = try await makeReady("cost-vm-reply")
        await r.vm.load()
        // Before any reply the context is a few words of seed text.
        #expect((r.vm.costForecast?.inputTokens ?? 0) < 1_000)
        #expect(r.vm.costWarning() == nil)

        await sendAndAwait(r.vm)
        let f = try #require(r.vm.costForecast)
        #expect(f.inputTokens == 151_000)
        #expect(near(f.warmCostUSD, Self.warm))
        #expect(near(f.coldCostUSD, Self.cold))

        // Warm now: under the $0.40 threshold, nothing to show.
        #expect(r.vm.costWarning() == nil)
        // The one moment the answer changes is the cache expiry.
        let expires = try #require(f.cacheExpiresAt)
        #expect(r.vm.costWarningNextChange() == expires)
        let later = r.vm.costWarning(at: expires.addingTimeInterval(1))
        #expect(later?.reason == .cacheExpired)
        #expect(later?.label == "Cache expired · about $0.60")
        #expect(r.vm.costWarningNextChange(after: expires) == nil)

        // A fresh view model on the same conversation (reopening it)
        // gets the same forecast from load alone.
        let reopened = ConversationViewModel(conversation: r.conversation, client: r.client, hub: StreamHub(subscriber: r.client.streams), onTerminal: { }, localTitler: nil)
        await reopened.load()
        #expect(reopened.costForecast == f)
    }

    @Test("once the cache lifetime has passed the forecast is cold and says why")
    func viewModelExpired() async throws {
        let r = try await makeReady("cost-vm-expired")
        await r.vm.load()
        await sendAndAwait(r.vm)
        #expect(r.vm.costWarning() == nil)

        try Fixtures.ageConversation(server: server, conversationID: r.conversation.id, bySeconds: 400)
        await r.vm.refreshCostForecast()
        let f = try #require(r.vm.costForecast)
        #expect(f.cacheExpiresAt == nil)
        #expect(f.coldReason == .expired)
        #expect(r.vm.costWarning() == CostWarning(amountUSD: f.coldCostUSD, reason: .cacheExpired))
        #expect(r.vm.costWarning()?.shortLabel == "about $0.60")
        #expect(r.vm.costWarningNextChange() == nil)
    }

    @Test("switching model refetches: the new model is cold and priced on its own card")
    func viewModelModelSwitch() async throws {
        let r = try await makeReady("cost-vm-switch")
        _ = try await r.client.modelProviders.addManualModel(
            providerID: r.provider.id, modelID: "other-model", displayName: "Other",
            contextWindow: nil, maxOutputTokens: nil,
            pricing: PsmithModelPricing(inputPerMillion: 10, outputPerMillion: nil, cacheReadPerMillion: 1, cacheWritePerMillion: nil),
            modalities: [], capabilities: nil, knowledgeCutoff: nil, defaultSettings: nil
        )
        await r.vm.load()
        await sendAndAwait(r.vm)
        #expect(r.vm.costForecast?.coldReason == .expired)

        await r.vm.selectModel(providerID: r.provider.id, modelID: "other-model")
        let f = try #require(r.vm.costForecast)
        #expect(f.coldReason == .modelChanged)
        #expect(f.cacheExpiresAt == nil)
        #expect(near(f.coldCostUSD, 1.51))
        #expect(near(f.thresholdUSD, 1.0))
        #expect(r.vm.costWarning()?.label == "Model changed · about $1.51")
        #expect(r.vm.costWarning()?.accessibilityLabel == "Model changed, about $1.51 to send")

        // Back to the model that produced the reply: its cache is
        // still there.
        await r.vm.selectModel(providerID: r.provider.id, modelID: r.model.modelID)
        #expect(r.vm.costForecast?.coldReason == .expired)
        #expect(r.vm.costForecast?.cacheExpiresAt != nil)
        #expect(r.vm.costWarning() == nil)
    }

    @Test("editing a message busts the cache and the forecast says so without blaming the clock")
    func viewModelEdit() async throws {
        let r = try await makeReady("cost-vm-edit")
        await r.vm.load()
        await sendAndAwait(r.vm)
        #expect(r.vm.costForecast?.cacheExpiresAt != nil)

        let user = try #require(r.vm.messages.last { $0.role == .user })
        await r.vm.editMessage(id: user.id, content: "something else")
        let f = try #require(r.vm.costForecast)
        #expect(f.cacheExpiresAt == nil)
        #expect(f.coldReason == .none)
        #expect(r.vm.costWarning()?.label == "About $0.60 to send")
    }

    @Test("deleting a message busts the cache too")
    func viewModelDelete() async throws {
        let r = try await makeReady("cost-vm-delete")
        await r.vm.load()
        await sendAndAwait(r.vm, text: "one")
        await sendAndAwait(r.vm, text: "two")
        #expect(r.vm.costForecast?.cacheExpiresAt != nil)

        // Stitch-delete the first question: the last reply stays, the
        // prefix under it changed.
        let first = try #require(r.vm.messages.first { $0.role == .user && $0.content == "one" })
        await r.vm.deleteMessage(id: first.id)
        let f = try #require(r.vm.costForecast)
        #expect(f.cacheExpiresAt == nil)
        #expect(f.coldReason == .none)
        #expect(f.inputTokens == 151_000)
    }

    @Test("a new context from compression starts cold on the summary alone")
    func viewModelCompression() async throws {
        let r = try await makeReady("cost-vm-compact", withCompression: true)
        await r.vm.load()
        await sendAndAwait(r.vm)
        #expect(r.vm.costForecast?.inputTokens == 151_000)

        await r.vm.compact()
        await waitFor(deadlineSeconds: 30) {
            !r.vm.isCompacting && r.vm.streamRunID == nil && r.vm.pendingCompressionSummary != nil
        }
        let summary = try #require(r.vm.pendingCompressionSummary)
        await r.vm.promoteCompaction(messageID: summary.id)

        let f = try #require(r.vm.costForecast)
        #expect(f.inputTokens < 1_000)
        #expect(f.cacheExpiresAt == nil)
        #expect(f.coldReason == .none)
        #expect(r.vm.costWarning() == nil)
    }

    @Test("the forecast is hidden while a send is in flight or a reply is streaming")
    func viewModelHiddenWhileStreaming() async throws {
        let r = try await makeReady("cost-vm-streaming")
        await r.vm.load()
        await sendAndAwait(r.vm)
        _ = try await r.client.preferences.update(costWarningMode: .fixed, costWarningFixedUSD: 0.01)
        await r.vm.refreshCostForecast()
        #expect(r.vm.costForecast != nil)
        #expect(r.vm.costWarning()?.label == "About $0.06 to send")

        r.vm.sending = true
        #expect(r.vm.costForecast == nil)
        #expect(r.vm.costWarning() == nil)
        #expect(r.vm.costWarningNextChange() == nil)
        r.vm.sending = false
        #expect(r.vm.costForecast != nil)

        let context = try #require(r.vm.activeContext)
        r.hub.register(runID: UUID().uuidString, conversationID: r.conversation.id, contextID: context.id, purpose: .assistantResponse)
        #expect(r.vm.isStreaming)
        #expect(r.vm.costForecast == nil)
        #expect(r.vm.costWarning() == nil)
        r.hub.clear(conversationID: r.conversation.id)
        #expect(r.vm.costForecast != nil)
    }

    @Test("a draft conversation has no forecast")
    func viewModelDraft() async throws {
        let r = try await makeReady("cost-vm-draft")
        let draft = ConversationViewModel.draft(client: r.client, hub: StreamHub(subscriber: r.client.streams), onTerminal: { })
        await draft.refreshCostForecast()
        #expect(draft.costForecast == nil)
        #expect(draft.costWarning() == nil)
    }

    @Test("the context meter reads the conversation's tokens against the warning level")
    func viewModelContextMeter() async throws {
        let r = try await makeReady("cost-vm-meter")
        await r.vm.load()
        #expect(r.vm.contextMeter(warningLevel: 100_000) == ContextMeter(fraction: 0, state: .normal))
        await sendAndAwait(r.vm)

        // 150,000 prompt + 1,000 output.
        #expect(r.vm.contextTokens == 151_000)
        #expect(r.vm.contextMeter(warningLevel: 0) == ContextMeter(fraction: 0, state: .normal))
        #expect(r.vm.contextMeter(warningLevel: 302_000) == ContextMeter(fraction: 0.5, state: .normal))
        #expect(r.vm.contextMeter(warningLevel: 160_000).state == .near)
        #expect(r.vm.contextMeter(warningLevel: 151_000) == ContextMeter(fraction: 1, state: .over))
        #expect(r.vm.contextMeter(warningLevel: 100_000) == ContextMeter(fraction: 1, state: .over))
    }
}
