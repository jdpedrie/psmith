import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The cost warning against a real server: the composer's label coming up
/// when the cache lifetime runs out, following the warning level as it is
/// changed in Settings, and a model's own level set and cleared from the
/// page the inspector's link opens.
@Suite(.serialized, .enabled(if: MacE2E.enabled))
@MainActor
struct CostWarningE2ETests {
    /// Moves a conversation's replies into the past, as if `seconds` had
    /// gone by: the server times a cache's lifetime from the last request.
    private func age(_ conv: PsmithConversation, by seconds: Int) throws {
        try MacE2E.sql("""
            UPDATE messages SET created_at = created_at - interval '\(seconds) seconds'
            WHERE context_id IN (SELECT id FROM contexts WHERE conversation_id = '\(conv.id)');
            UPDATE stream_runs SET started_at = started_at - interval '\(seconds) seconds'
            WHERE conversation_id = '\(conv.id)';
            """)
    }

    private func help(_ e: NSObject?) -> String { e.flatMap { MacE2E.ax($0, "accessibilityHelp") as? String } ?? "" }

    private func restorePreferences(_ e: MacE2E) async {
        _ = try? await e.app.client.preferences.update(costWarningMode: .share, costWarningSharePercent: 10, costWarningFixedUSD: 0.5)
        await e.app.preferences.load()
    }

    @Test func theCostLabelComesUpWhenTheCacheExpiresAndFollowsTheWarningLevel() async throws {
        try await MacE2E.run { e in
            try await e.withCleanup({ await restorePreferences(e) }) {
                await restorePreferences(e)
                let pid = e.seed.provider.id
                // $4 a million in, $0.40 cached: 10% of the input price is a $0.40 level.
                _ = try await e.app.client.modelProviders.updateModelFull(
                    providerID: pid, modelID: "model-one", displayName: nil, contextWindow: nil, maxOutputTokens: nil,
                    pricing: PsmithModelPricing(inputPerMillion: 4, outputPerMillion: 20, cacheReadPerMillion: 0.4, cacheWritePerMillion: nil),
                    modalities: nil, capabilities: nil, knowledgeCutoff: nil, defaultSettings: nil)
                let conv = try await e.makeConversation("Cost")
                let reply = try #require(try await e.seedTurn(conv, "echo cost").last { $0.role == .assistant })
                // A 150,000-token prompt, 140,000 of it served from cache (the
                // row keeps the uncached part apart): cheap while the cache
                // lives, $0.60 once it is gone.
                try MacE2E.sql("UPDATE messages SET input_tokens = 10000, cache_read_tokens = 140000, output_tokens = 1000 WHERE id = '\(reply.id)'")
                // The assumed lifetime is five minutes; this leaves seconds of it.
                try age(conv, by: 280)

                let home = await e.mountHome()
                await e.open(conv, minMessages: 2)
                let m = try #require(e.model)
                await e.waitFor("the forecast never loaded") { m.costForecast != nil }
                let f = try #require(m.costForecast)
                #expect(abs(f.thresholdUSD - 0.40) < 0.0001 && f.thresholdSource == .globalShare)
                #expect(abs(f.coldCostUSD - 0.604) < 0.01 && f.warmCostUSD < 0.2, "warm \(f.warmCostUSD), cold \(f.coldCostUSD)")
                let expiry = try #require(f.cacheExpiresAt, "the server sees no live cache")
                try #require(expiry > Date(), "the cache ran out before the test could look")
                let cold = "Cache expired, about $0.60 to send"
                #expect(!e.hasLabel(cold), "nothing shows while the cache is warm")
                let composer = try #require(e.composer())
                let frame = composer.convert(composer.bounds, to: nil)

                // Nothing is touched from here: the label arrives when the lifetime runs out.
                await e.waitForLabel(cold, timeout: 40)
                #expect(Date() >= expiry, "the label showed before the cache expired")
                #expect(Date().timeIntervalSince(expiry) < 5, "and promptly: \(Date().timeIntervalSince(expiry))s after")
                #expect(help(e.element(cold)).hasSuffix("input tokens at $4.00 per million. Warning level $0.40."), "tooltip: \(help(e.element(cold)))")
                #expect(composer.convert(composer.bounds, to: nil) == frame, "the composer moved when the label came")
                await e.waitForText("cache expired")

                // The level, changed in Settings, moves the label in the open conversation.
                let settings = await e.mountSettings(.general)
                await e.waitForLabel("Warn by")
                await e.press("Fixed amount")
                await e.eventually("the mode never reached the server") {
                    try await e.app.client.preferences.get().costWarningMode == .fixed
                }
                await e.waitForLabel("Amount")
                await e.fill("Amount", "0")
                await e.submitField("Amount")
                await e.waitForLabel(CostWarningSettingsGroup.amountError)
                #expect(try await e.app.client.preferences.get().costWarningFixedUSD == 0.5, "a refused amount was saved")
                await e.fill("Amount", "5")
                await e.submitField("Amount")
                await e.eventually("the amount never reached the server") {
                    try await e.app.client.preferences.get().costWarningFixedUSD == 5
                }
                e.focus(home)
                await e.waitForNoLabel(cold)
                #expect(m.costForecast?.thresholdUSD == 5 && m.costForecast?.thresholdSource == .globalFixed)

                e.focus(settings)
                await e.fill("Amount", "0.25")
                await e.submitField("Amount")
                e.focus(home)
                await e.waitForLabel(cold)
                #expect(help(e.element(cold)).hasSuffix("Warning level $0.25."))

                // Back to a share, high enough to clear $0.60: 20% of $4 is $0.80.
                e.focus(settings)
                await e.press("Share of input price")
                await e.waitForLabel("Share")
                await e.fill("Share", "1001")
                await e.submitField("Share")
                await e.waitForLabel(CostWarningSettingsGroup.shareError)
                await e.fill("Share", "20")
                await e.submitField("Share")
                await e.eventually("the share never reached the server") {
                    let p = try await e.app.client.preferences.get()
                    return p.costWarningMode == .share && p.costWarningSharePercent == 20
                }
                e.focus(home)
                await e.waitForNoLabel(cold)
                #expect(abs((m.costForecast?.thresholdUSD ?? 0) - 0.80) < 0.0001)
            }
        }
    }

    @Test func theInspectorsLinkOpensTheModelsPageWhereItsOwnLevelIsSetAndCleared() async throws {
        try await MacE2E.run { e in
            try await e.withCleanup({ await restorePreferences(e) }) {
                await restorePreferences(e)
                let pid = e.seed.provider.id
                func saved() async throws -> Double? {
                    try await e.app.client.modelProviders.get(id: pid).1.first { $0.modelID == "model-one" }?.costWarningUSD
                }
                let conv = try await e.makeConversation("Level")
                try await e.seedTurn(conv, "echo level")
                let home = await e.mountHome()
                await e.open(conv, minMessages: 2)
                let m = try #require(e.model)
                var opened = 0
                e.navigator.openSettingsWindow = { opened += 1 }
                e.navigator.inspectorTab = .settings
                e.navigator.inspectorShown = true
                // model-one costs $3 a million in: 10% is $0.30.
                await e.waitForLabel(containing: "10% of input price")
                #expect(e.hasLabel(containing: "$0.30"))

                await e.press("Model settings")
                #expect(opened == 1, "the link opens the Settings window")
                #expect(e.navigator.pendingModelSelection == Navigator.ModelRoute(providerID: pid, modelID: "model-one"))
                // The Settings window opening, on whatever provider it last showed.
                e.app.providers.selectedID = nil
                let settings = await e.mountSettings(e.navigator.settingsCategory)
                await e.waitForLabel("Warn above", timeout: 15)
                #expect(e.navigator.settingsCategory == .models)
                #expect(e.app.providers.detailMode == .editingModel("model-one"))
                #expect(e.hasLabel("$0.30 · 10% of input price"), "Use global shows the level in force: \(e.labels())")

                await e.press("Custom")
                await e.fill("Amount", "0")
                await e.waitForLabel(CostWarningSettingsGroup.amountError)
                #expect(!MacE2E.isEnabledNode(e.element("Save")), "a refused amount can't be saved")
                await e.fill("Amount", "0.05")
                await e.waitForLabel("Cost warning changed")
                await e.press("Save")
                await e.eventually("the model's own level never reached the server") { try await saved() == 0.05 }
                await e.waitForNoLabel("Cost warning changed")
                // Saving the level alone leaves the model's metadata as it was.
                #expect(try await e.app.client.modelProviders.get(id: pid).1.first { $0.modelID == "model-one" }?.pricing?.inputPerMillion == 3)

                e.focus(home)
                await e.waitForLabel(containing: "this model")
                await e.waitFor("the open conversation kept the old level") { m.costForecast?.thresholdUSD == 0.05 }
                #expect(m.costForecast?.thresholdSource == .model)

                e.focus(settings)
                await e.press("Use global")
                await e.waitForLabel("Cost warning changed")
                await e.press("Save")
                await e.eventually("the model's own level was never cleared") { try await saved() == nil }
                e.focus(home)
                await e.waitForLabel(containing: "10% of input price")
                await e.waitFor("the open conversation kept the model's level") { m.costForecast?.thresholdSource == .globalShare }

                await e.press("General settings")
                #expect(opened == 2)
                #expect(e.navigator.settingsCategory == .general)
            }
        }
    }
}
