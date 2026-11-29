import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
import PsmithKit
import PsmithUI

/// The cost warning end to end, against the real forecast: a priced model
/// that reports cached tokens, a reply, and the server's own five-minute
/// cache lifetime moved into the past so it runs out while a test watches.
///
/// The model here is this process's `FakeProvider`, not the script's fake:
/// the forecast needs a reply whose usage says most of the prompt came from
/// cache. With $4 input and $0.40 cache read, 150,000 prompt tokens of which
/// 140,000 were cached come to about $0.06 warm and $0.60 cold, either side
/// of the default threshold (10% of $4, $0.40).
@MainActor
final class CostWarningE2ETests: E2ETestCase {
    private static let label = "Cache expired, about $0.60 to send"

    private struct Rig {
        let app: AppModel
        let convos: ConversationsModel
        let fake: FakeProvider
        let provider: PsmithUserModelProvider
        let conversation: PsmithConversation
    }

    /// Kept for the test's length: the listener stops when it deinits.
    private var fakes: [FakeProvider] = []
    private var cleanups: [() async -> Void] = []

    override func tearDown() async throws {
        for c in cleanups.reversed() { await c() }
        cleanups = []
        fakes.forEach { $0.stop() }
        fakes = []
        try await super.tearDown()
    }

    private func ageURL() throws -> URL {
        guard let raw = ProcessInfo.processInfo.environment["PSMITH_E2E_AGE"], let url = URL(string: raw) else {
            throw XCTSkip("PSMITH_E2E_AGE not set; run `make ios-e2e`")
        }
        return url
    }

    /// Moves the conversation's replies `seconds` into the past.
    private func age(_ conv: PsmithConversation, by seconds: Int) async throws {
        var parts = URLComponents(url: try ageURL().appendingPathComponent("age"), resolvingAgainstBaseURL: false)!
        parts.queryItems = [URLQueryItem(name: "conversation", value: conv.id), URLQueryItem(name: "seconds", value: "\(seconds)")]
        let (body, response) = try await URLSession.shared.data(from: parts.url!)
        let status = (response as? HTTPURLResponse)?.statusCode ?? 0
        XCTAssertEqual(status, 200, "aging failed: \(String(decoding: body, as: UTF8.self))")
    }

    /// A conversation on the priced model with one reply in it, the
    /// user's cost warning at its defaults.
    private func rig(_ title: String) async throws -> Rig {
        _ = try ageURL()
        let (app, convos, seeded) = try await signedIn()

        await app.preferences.load()
        let before = app.preferences.preferences
        await app.preferences.setCostWarningSharePercent(PsmithUserPreferences.defaultCostWarningSharePercent)
        await app.preferences.setCostWarningMode(.share)
        cleanups.append {
            await app.preferences.setCostWarningSharePercent(before.costWarningSharePercent)
            await app.preferences.setCostWarningFixedUSD(before.costWarningFixedUSD)
            await app.preferences.setCostWarningMode(before.costWarningMode)
        }

        let fake = FakeProvider(modelID: "priced-model", replyText: "Heard you.")
        try fake.start()
        fakes.append(fake)
        fake.setUsage(promptTokens: 150_000, cachedTokens: 140_000, completionTokens: 1_000)
        let config = #"{"api_key":"e2e","base_url":"\#(fake.baseURL.absoluteString)","use_chat_completions":true}"#
        let provider = try await app.client.modelProviders.create(type: "openai-compatible", label: "Priced \(seeded.tag)",
                                                                  config: Data(config.utf8))
        cleanups.append { try? await app.client.modelProviders.delete(id: provider.id) }
        _ = try await app.client.modelProviders.addManualModel(
            providerID: provider.id, modelID: "priced-model", displayName: "Priced", contextWindow: 400_000,
            maxOutputTokens: nil,
            pricing: PsmithModelPricing(inputPerMillion: 4, outputPerMillion: 20, cacheReadPerMillion: 0.4,
                                        cacheWritePerMillion: nil),
            modalities: ["text"],
            capabilities: PsmithModelCapabilities(streaming: true, thinking: false, toolUse: false, vision: false,
                                                  promptCaching: true),
            knowledgeCutoff: nil, defaultSettings: nil)
        await app.providers.load()

        let conv = try await app.client.conversations.create(
            profileID: seeded.alpha.id, title: "\(title) \(seeded.tag)",
            settings: PsmithConversationSettings(defaultProviderID: provider.id, defaultModelID: "priced-model"))
        try await seedTurn(app, conv, "How big is this context?")
        return Rig(app: app, convos: convos, fake: fake, provider: provider, conversation: conv)
    }

    private func open(_ r: Rig) async -> UIWindow {
        await r.convos.refresh()
        let w = mountStack(.conversation(r.conversation), app: r.app, convos: r.convos)
        await waitFor("the conversation never loaded", timeout: 20) {
            built.last.map { !$0.0.loading && $0.0.hasLoadedFromServer && $0.0.messages.count >= 2 } ?? false
        }
        await waitFor("no forecast arrived", timeout: 10) { built.last?.0.costForecast != nil }
        return w
    }

    private var vm: ConversationViewModel { built.last!.0 }

    private func pop(_ w: UIWindow, to depth: Int) async {
        func nav(_ vc: UIViewController?) -> UINavigationController? {
            guard let vc else { return nil }
            if let n = vc as? UINavigationController { return n }
            for c in vc.children { if let n = nav(c) { return n } }
            return nil
        }
        while E2ETimeline.navigationDepth(w) > depth {
            nav(w.rootViewController)?.popViewController(animated: false)
            await spin(0.5)
        }
        await waitFor("the conversation never settled after the pop", timeout: 15) {
            built.last.map { $0.0.hasLoadedFromServer && !$0.0.loading } ?? false
        }
    }

    // MARK: Expiry

    /// The reply is 285 seconds old when the screen opens, so its cache
    /// has about fifteen left. Nothing is touched; the label arrives.
    func testLabelAppearsWhenTheCacheExpiresWhileTheScreenSitsIdle() async throws {
        let r = try await rig("Cost expiry")
        let fresh = try await r.app.client.conversations.costForecast(conversationID: r.conversation.id)
        let f0 = try XCTUnwrap(fresh, "the server had nothing to price")
        XCTAssertEqual(f0.thresholdUSD, 0.40, accuracy: 0.0001)
        XCTAssertLessThan(f0.warmCostUSD, 0.40)
        XCTAssertGreaterThan(f0.coldCostUSD, 0.40)
        XCTAssertNotNil(f0.cacheExpiresAt, "the reply's cache should be alive")

        try await age(r.conversation, by: 285)
        let w = await open(r)
        let expiry = try XCTUnwrap(vm.costForecast?.cacheExpiresAt, "the aged reply's cache had already gone")
        let left = expiry.timeIntervalSinceNow
        XCTAssertGreaterThan(left, 3, "too little of the cache's life was left to watch it end")
        XCTAssertLessThan(left, 30)
        XCTAssertNil(element(Self.label), "the label showed while the cache was warm")
        let sendBefore = element("Send")?.accessibilityFrame

        let tl = E2ETimeline(name: "cost-label-expiry")
        defer { tl.write() }
        var shownAt: Date?
        await tl.record(w, timeout: left + 12, needles: ["about $0.60"], state: state) {
            if shownAt == nil, self.element(Self.label) != nil { shownAt = Date() }
            return shownAt.map { Date().timeIntervalSince($0) > 1.5 } ?? false
        }
        let shown = try XCTUnwrap(shownAt, "the label never appeared after the cache expired. Frames: \(tl.dir.path)")
        XCTAssertGreaterThanOrEqual(shown.timeIntervalSince(expiry), -0.5, "the label came before the expiry")
        XCTAssertLessThan(shown.timeIntervalSince(expiry), 4, "the label came late")
        XCTAssertNotNil(tl.firstSeen("about $0.60"), "the amount never drew. Frames: \(tl.dir.path)")
        XCTAssertEqual(built.count, 1, "the screen rebuilt its view model while idle")
        XCTAssertEqual(element("Send")?.accessibilityFrame, sendBefore, "the label moved Send")
    }

    // MARK: Threshold

    /// With the cache gone the label is up. Raising the global threshold
    /// past the cost takes it down, and lowering it brings it back: first
    /// under the pushed settings page, then on the conversation itself.
    func testChangingTheGlobalThresholdHidesAndShowsTheLabel() async throws {
        let r = try await rig("Cost threshold")
        try await age(r.conversation, by: 400)
        let w = await open(r)
        await waitFor("the label never showed for an expired cache") { self.element(Self.label) != nil }
        await waitForText("about $0.60")

        // Info, its Settings tab, then the General settings link.
        await press(containing: "Conversation info")
        await waitFor("Info never pushed") { E2ETimeline.navigationDepth(w) >= 3 }
        await press("Settings")
        await waitForText("cost warning")
        await waitForText("$0.40")
        await press("General settings")
        await waitFor("General never pushed") { E2ETimeline.navigationDepth(w) >= 4 }
        await waitFor("no cost warning group") { self.element("Fixed amount") != nil }

        await press("Fixed amount")
        await eventually("the mode never reached the server") {
            try await r.app.client.preferences.get().costWarningMode == .fixed
        }
        await waitFor("no amount field") { self.field("Amount in dollars") != nil || self.field("0.50") != nil }
        let amount = try XCTUnwrap(field("Amount in dollars") ?? field("0.50"))
        await type("1", into: amount)
        await eventually("the amount never reached the server") {
            try await r.app.client.preferences.get().costWarningFixedUSD == 1
        }
        // The conversation is under two pushed pages and was told anyway.
        await waitFor("the open conversation kept its old threshold", timeout: 10) {
            self.vm.costForecast?.thresholdUSD == 1 && self.vm.costWarning() == nil
        }

        await pop(w, to: 2)
        await waitFor("no forecast after the pop") { self.vm.costForecast != nil }
        XCTAssertNil(element(Self.label), "the label stayed up over a $1.00 threshold")
        XCTAssertFalse(screenText().contains("about $0.60"))

        // Back down to fifty cents: $0.60 is over it again.
        await press(containing: "Conversation info")
        await waitFor("Info never pushed") { E2ETimeline.navigationDepth(w) >= 3 }
        await press("Settings")
        await waitForText("$1.00")
        await press("General settings")
        await waitFor("no amount field") { self.field("Amount in dollars") != nil || self.field("0.50") != nil }
        let again = try XCTUnwrap(field("Amount in dollars") ?? field("0.50"))
        await type("0.5", into: again)
        await eventually("the amount never reached the server") {
            try await r.app.client.preferences.get().costWarningFixedUSD == 0.5
        }
        await waitFor("the open conversation kept its old threshold", timeout: 10) { self.vm.costWarning() != nil }
        await pop(w, to: 2)
        await waitFor("the label never came back") { self.element(Self.label) != nil }
        await waitForText("about $0.60")
    }

    /// The model's own amount wins over the global one, is set from the
    /// model's page (reached from Info) and cleared back to global there.
    func testAModelsOwnThresholdSetsAndClears() async throws {
        let r = try await rig("Cost override")
        try await age(r.conversation, by: 400)
        let w = await open(r)
        await waitFor("the label never showed for an expired cache") { self.element(Self.label) != nil }

        func stored() async throws -> Double? {
            try await r.app.client.modelProviders.listModels(providerID: r.provider.id)
                .first { $0.modelID == "priced-model" }?.costWarningUSD
        }
        func openModelPage() async {
            await press(containing: "Conversation info")
            await waitFor("Info never pushed") { E2ETimeline.navigationDepth(w) >= 3 }
            await press("Settings")
            await waitFor("no Model settings link") { self.element("Model settings") != nil }
            await press("Model settings")
            await waitFor("the model page never pushed") { E2ETimeline.navigationDepth(w) >= 4 }
            await waitFor("the model page never loaded", timeout: 10) { self.element("Use global") != nil }
        }

        await openModelPage()
        XCTAssertTrue(labels().contains("$0.40 · 10% of input price"), "Have: \(labels())")
        await press("Custom")
        await waitFor("no amount field") { self.field("Amount in dollars") != nil || self.field("0.50") != nil }
        let amount = try XCTUnwrap(field("Amount in dollars") ?? field("0.50"))
        XCTAssertEqual(amount.text, "0.40", "Custom should start from the global amount")
        await type("2", into: amount)
        await press("Save")
        await eventually("the override never reached the server") { try await stored() == 2 }
        await waitFor("the open conversation kept the global threshold", timeout: 10) {
            self.vm.costForecast?.thresholdSource == .model && self.vm.costWarning() == nil
        }
        await pop(w, to: 2)
        await waitFor("no forecast after the pop") { self.vm.costForecast != nil }
        XCTAssertNil(element(Self.label), "the label stayed up over the model's $2.00")

        await openModelPage()
        await waitFor("the page didn't show the stored override") { self.field("Amount in dollars")?.text == "2.00" || self.field("0.50")?.text == "2.00" }
        await press("Use global")
        await press("Save")
        await eventually("the override never cleared on the server") { try await stored() == nil }
        await waitFor("the open conversation kept the model's threshold", timeout: 10) {
            self.vm.costForecast?.thresholdSource == .globalShare && self.vm.costWarning() != nil
        }
        await pop(w, to: 2)
        await waitFor("the label never came back") { self.element(Self.label) != nil }
    }

    // MARK: Meter

    /// The real conversation, 151,000 tokens in: past a 100k level the
    /// Info button says so, and no context message is in the chat.
    func testContextMeterFollowsTheSyncedWarningLevel() async throws {
        let r = try await rig("Context meter")
        let before = r.app.preferences.preferences.contextWarningTokens
        cleanups.append { await r.app.preferences.setContextWarningTokens(before) }
        await r.app.preferences.setContextWarningTokens(200_000)
        _ = await open(r)
        let tokens = try XCTUnwrap(vm.contextTokens)
        let percent = Int((Double(tokens) / 200_000 * 100).rounded(.down))
        await waitFor("the Info button didn't read \(percent)%") {
            self.element("Conversation info. Context is at \(percent)% of your warning level") != nil
        }
        await r.app.preferences.setContextWarningTokens(100_000)
        await waitFor("the Info button didn't go past the level") {
            self.element("Conversation info. Context is past your warning level") != nil
        }
        let text = screenText()
        XCTAssertFalse(text.contains("% full") || text.contains("slower and dearer"), "a context message is in the chat: \(text)")
    }
}
