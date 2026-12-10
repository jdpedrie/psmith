import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// Screens mounted over a fake psmithd: the same window, environment and
/// controls the end-to-end suites use, with the server's answers set by
/// the test and every request it receives on record. No server needed.
@MainActor
class FakeServerCase: E2ETestCase {
    var fake: FakePsmithd!
    var app: AppModel!
    var convos: ConversationsModel!

    override func setUp() async throws {
        try await super.setUp()
        fake = try FakePsmithd()
        app = fakeApp(fake)
        convos = ConversationsModel(client: app.client, profiles: app.profiles, hub: app.streamHub)
    }

    override func tearDown() async throws {
        try await super.tearDown()
        app = nil
        convos = nil
        fake = nil
        FakeAppCaches.removeAll()
    }

    @discardableResult
    func page<V: View>(accounts: AccountManager? = nil, navigator: iOSNavigator? = nil, themes: ThemeStore? = nil,
                       @ViewBuilder _ v: () -> V) -> UIWindow {
        mount(E2EPushed(v), app: app, convos: convos, accounts: accounts, navigator: navigator, themes: themes)
    }

    func has(_ label: String) -> Bool { element(label) != nil }

    func hasText(_ part: String) -> Bool { labels().contains { $0.contains(part) } }

    @discardableResult
    func waitForLabel(_ part: String, timeout: TimeInterval = 6, file: StaticString = #filePath, line: UInt = #line) async -> Bool {
        let end = Date().addingTimeInterval(timeout)
        while !hasText(part) && Date() < end { await spin(0.05) }
        let ok = hasText(part)
        XCTAssertTrue(ok, "“\(part)” never showed. Have: \(labels())", file: file, line: line)
        return ok
    }

    @discardableResult
    func waitForElement(_ label: String, timeout: TimeInterval = 6, file: StaticString = #filePath, line: UInt = #line) async -> Bool {
        let end = Date().addingTimeInterval(timeout)
        while !has(label) && Date() < end { await spin(0.05) }
        let ok = has(label)
        XCTAssertTrue(ok, "Nothing labelled “\(label)”. Have: \(labels())", file: file, line: line)
        return ok
    }

    /// The text views on screen, top to bottom. A SwiftUI text field that
    /// grows down the page is one of these, not a UITextField.
    func textViews() -> [UITextView] {
        guard let window else { return [] }
        var out: [UITextView] = []
        func walk(_ v: UIView) {
            if v.isHidden || v.alpha == 0 { return }
            if let t = v as? UITextView, t.isEditable { out.append(t) }
            v.subviews.forEach(walk)
        }
        walk(window)
        return out.sorted { $0.convert($0.bounds, to: nil).minY < $1.convert($1.bounds, to: nil).minY }
    }

    /// Replaces a text view's contents the way typing does.
    func typeText(_ text: String, into view: UITextView) async {
        view.becomeFirstResponder()
        await spin(0.1)
        view.selectAll(nil)
        if let range = view.selectedTextRange { view.replace(range, withText: text) }
        if view.text != text {
            view.text = text
            view.delegate?.textViewDidChange?(view)
        }
        await spin(0.3)
    }

    @discardableResult
    func waitForCall(_ method: String, count: Int = 1, timeout: TimeInterval = 6,
                     file: StaticString = #filePath, line: UInt = #line) async -> Bool {
        let end = Date().addingTimeInterval(timeout)
        while fake.count(method) < count && Date() < end { await spin(0.05) }
        let ok = fake.count(method) >= count
        XCTAssertTrue(ok, "\(method) was called \(fake.count(method)) times, wanted \(count). Calls: \(fake.methods)",
                      file: file, line: line)
        return ok
    }

    func field(holding text: String) -> UITextField? { textFields().first { $0.text == text } }

    /// Presses the button with this label, for a page whose title reads
    /// the same as its button.
    @discardableResult
    func pressButton(_ label: String, timeout: TimeInterval = 6, file: StaticString = #filePath, line: UInt = #line) async -> Bool {
        func find() -> NSObject? {
            elements().last { $0.isAccessibilityElement && $0.accessibilityLabel == label && $0.accessibilityTraits.contains(.button) }
        }
        let end = Date().addingTimeInterval(timeout)
        while find() == nil && Date() < end { await spin(0.1) }
        guard let match = find() else {
            XCTFail("No button labelled “\(label)”. Have: \(labels())", file: file, line: line)
            return false
        }
        let ok = match.accessibilityActivate()
        await spin(0.3)
        return ok
    }
}

@MainActor
final class SettingsServicesFakeTests: FakeServerCase {

    // MARK: Langfuse

    private func langfuse(host: String = "https://lf.example.com", key: String = "pk-lf-1", secret: Bool = true,
                          enabled: Bool = true) -> Psmith_V1_LangfuseConfig {
        .with {
            $0.host = host
            $0.publicKey = key
            $0.secretKeySet = secret
            $0.enabled = enabled
        }
    }

    func testLangfuseLoadsEditsAndSavesOnlyWhatChanged() async throws {
        fake.on("LangfuseService/GetLangfuseConfig", .message(Psmith_V1_GetLangfuseConfigResponse.with { $0.config = langfuse() }))
        fake.on("LangfuseService/UpdateLangfuseConfig") { body in
            let req = (try? Psmith_V1_UpdateLangfuseConfigRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_UpdateLangfuseConfigResponse.with {
                $0.config = .with { $0.host = req.host; $0.publicKey = req.publicKey; $0.secretKeySet = true; $0.enabled = req.enabled }
            })
        }
        page { SettingsLangfuse() }
        await waitFor("the saved key never showed") { self.field(holding: "pk-lf-1") != nil }
        await waitForLabel("Secret saved.")
        XCTAssertFalse(has("Save"), "a freshly loaded page has nothing to save")

        await type("https://lf.internal", into: try XCTUnwrap(field(holding: "https://lf.example.com")))
        await waitForLabel("1 unsaved change")
        XCTAssertFalse(has("Send Test"), "a test would use the saved keys, not the draft")
        await press("Save")
        await waitForCall("LangfuseService/UpdateLangfuseConfig")

        let req: Psmith_V1_UpdateLangfuseConfigRequest = try XCTUnwrap(fake.last("LangfuseService/UpdateLangfuseConfig"))
        XCTAssertEqual(req.host, "https://lf.internal")
        XCTAssertEqual(req.publicKey, "pk-lf-1")
        XCTAssertTrue(req.enabled)
        XCTAssertFalse(req.hasSecretKey, "an untouched secret must be left alone, not cleared")
        await waitFor("the save bar stayed after a save") { !self.has("Save") }
    }

    func testLangfuseRevertRestoresTheSavedValues() async throws {
        fake.on("LangfuseService/GetLangfuseConfig", .message(Psmith_V1_GetLangfuseConfigResponse.with { $0.config = langfuse() }))
        page { SettingsLangfuse() }
        await waitFor("the saved key never showed") { self.field(holding: "pk-lf-1") != nil }
        await type("pk-lf-typo", into: try XCTUnwrap(field(holding: "pk-lf-1")))
        await type("sk-new", into: try XCTUnwrap(field("Replace existing secret")))
        await waitForLabel("2 unsaved changes")
        await press("Revert")
        await waitFor("revert didn't restore the key") { self.field(holding: "pk-lf-1") != nil }
        XCTAssertFalse(has("Save"))
        XCTAssertEqual(fake.count("LangfuseService/UpdateLangfuseConfig"), 0)
    }

    func testLangfuseTestTraceShowsTheOutcome() async throws {
        fake.on("LangfuseService/GetLangfuseConfig", .message(Psmith_V1_GetLangfuseConfigResponse.with { $0.config = langfuse() }))
        fake.on("LangfuseService/TestLangfuseConfig", .message(Psmith_V1_TestLangfuseConfigResponse.with { $0.ok = true; $0.latencyMs = 212 }))
        page { SettingsLangfuse() }
        await press("Send Test")
        await waitForLabel("Test trace sent")
        await waitForElement("212 ms")
        fake.on("LangfuseService/TestLangfuseConfig", .message(Psmith_V1_TestLangfuseConfigResponse.with {
            $0.ok = false; $0.errorMessage = "401 from Langfuse"
        }))
        await press("Send Test")
        await waitForLabel("Test failed")
        await waitForLabel("401 from Langfuse")
        fake.on("LangfuseService/TestLangfuseConfig", .unavailable("psmithd is restarting"))
        await press("Send Test")
        await waitForLabel("psmithd is restarting")
    }

    func testLangfuseDeleteAsksThenResetsThePage() async throws {
        fake.on("LangfuseService/GetLangfuseConfig", .message(Psmith_V1_GetLangfuseConfigResponse.with { $0.config = langfuse() }))
        page { SettingsLangfuse() }
        await press("Delete configuration")
        await waitForLabel("Delete the Langfuse configuration?")
        XCTAssertEqual(fake.count("LangfuseService/DeleteLangfuseConfig"), 0, "the first tap only asks")
        await press("Cancel")
        XCTAssertEqual(fake.count("LangfuseService/DeleteLangfuseConfig"), 0)
        await press("Delete configuration")
        await press("Delete")
        await waitForCall("LangfuseService/DeleteLangfuseConfig")
        await waitFor("the page kept the deleted host") { self.field(holding: "https://us.cloud.langfuse.com") != nil }
        XCTAssertFalse(has("Delete configuration"), "nothing is left to delete")
        await waitForLabel("Save a public key and secret first.")
    }

    func testLangfuseWithNothingSavedCountsATypedKeyAndBlocksTracing() async throws {
        fake.on("LangfuseService/GetLangfuseConfig", .notFound("no langfuse config"))
        page { SettingsLangfuse() }
        await waitFor("the page never loaded") { self.field("pk-lf-…") != nil }
        await waitForLabel("Save a public key and secret first.")
        XCTAssertFalse(has("Delete configuration"))
        await type("pk-lf-new", into: try XCTUnwrap(field("pk-lf-…")))
        await waitForLabel("1 unsaved change")
        await type("sk-lf-new", into: try XCTUnwrap(field("sk-lf-…")))
        await waitForLabel("2 unsaved changes")
        await waitFor("tracing stayed blocked with both keys typed") { !self.hasText("Save a public key and secret first.") }

        fake.on("LangfuseService/UpdateLangfuseConfig", .failure(code: "invalid_argument", message: "host must be https"))
        await press("Save")
        await waitForLabel("host must be https")
        let req: Psmith_V1_UpdateLangfuseConfigRequest = try XCTUnwrap(fake.last("LangfuseService/UpdateLangfuseConfig"))
        XCTAssertEqual(req.secretKey, "sk-lf-new")
        XCTAssertEqual(req.publicKey, "pk-lf-new")
        await waitForElement("Save")
    }

    // MARK: Usage

    private func costs(_ rows: [(String, Double, Int64)]) -> Psmith_V1_ListProviderCostsResponse {
        .with {
            $0.providers = rows.map { row in
                .with { $0.providerID = row.0; $0.providerLabel = row.0; $0.providerType = "anthropic"; $0.totalCostUsd = row.1; $0.eventCount = row.2 }
            }
            $0.grandTotalUsd = rows.reduce(0) { $0 + $1.1 }
        }
    }

    func testUsageAsksForTheTrailingWindowAndShowsTheTotals() async throws {
        fake.on("ModelProvidersService/ListProviderCosts", .message(costs([("Anthropic", 28.64, 312), ("OpenAI", 9.85, 96)])))
        let before = Date()
        page { SettingsUsage() }
        await waitForLabel("$38.49")
        await waitForLabel("Anthropic")
        await waitForLabel("408")
        let month: Psmith_V1_ListProviderCostsRequest = try XCTUnwrap(fake.last("ModelProvidersService/ListProviderCosts"))
        XCTAssertTrue(month.hasSince)
        XCTAssertFalse(month.hasUntil, "a trailing window has no end")
        XCTAssertEqual(month.since.instant.timeIntervalSince(before), -30 * 86_400, accuracy: 30)

        await press("Week")
        await waitForCall("ModelProvidersService/ListProviderCosts", count: 2)
        let week: Psmith_V1_ListProviderCostsRequest = try XCTUnwrap(fake.last("ModelProvidersService/ListProviderCosts"))
        XCTAssertEqual(week.since.instant.timeIntervalSince(before), -7 * 86_400, accuracy: 30)

        await press("Day")
        await waitForCall("ModelProvidersService/ListProviderCosts", count: 3)
        await press("Year")
        await waitForCall("ModelProvidersService/ListProviderCosts", count: 4)
        let year: Psmith_V1_ListProviderCostsRequest = try XCTUnwrap(fake.last("ModelProvidersService/ListProviderCosts"))
        XCTAssertEqual(year.since.instant.timeIntervalSince(before), -365 * 86_400, accuracy: 30)
    }

    /// Custom covers whole days: from the start of the first to the end
    /// of the last.
    func testUsageCustomRangeCoversWholeDays() async throws {
        page { SettingsUsage() }
        await waitForCall("ModelProvidersService/ListProviderCosts")
        await press("Custom")
        await waitForCall("ModelProvidersService/ListProviderCosts", count: 2)
        let req: Psmith_V1_ListProviderCostsRequest = try XCTUnwrap(fake.last("ModelProvidersService/ListProviderCosts"))
        let cal = Calendar.current
        XCTAssertTrue(req.hasUntil)
        XCTAssertEqual(req.since.instant, cal.startOfDay(for: req.since.instant), "the range starts mid-day")
        XCTAssertEqual(req.until.instant, cal.date(byAdding: .day, value: 1, to: cal.startOfDay(for: Date())),
                       "the range must run through the end of today")
        await waitForElement("From")
        await waitForElement("To")
    }

    func testUsageFailureClearsTheOldFigures() async throws {
        fake.on("ModelProvidersService/ListProviderCosts", .message(costs([("Anthropic", 28.64, 312)])))
        page { SettingsUsage() }
        await waitForLabel("$28.64")
        fake.on("ModelProvidersService/ListProviderCosts", .unavailable("costs are offline"))
        await press("Week")
        await waitForLabel("costs are offline")
        XCTAssertFalse(hasText("$28.64"), "last month's total stayed under this week's title")
        await waitForLabel("$0.00")
        await waitForLabel("No cost events in this window yet.")
    }

    // MARK: General

    private func prefs(tokens: Int32 = 100_000, mode: Psmith_V1_CostWarningMode = .share, share: Double = 50,
                       fixed: Double = 0.25) -> Psmith_V1_UserPreferences {
        .with { $0.contextWarningTokens = tokens; $0.costWarningMode = mode; $0.costWarningSharePercent = share; $0.costWarningFixedUsd = fixed }
    }

    private func echoPreferenceWrites() {
        let start = prefs()
        fake.on("PreferencesService/UpdatePreferences") { body in
            let req = (try? Psmith_V1_UpdatePreferencesRequest(serializedBytes: body)) ?? .init()
            var p = start
            if req.hasContextWarningTokens { p.contextWarningTokens = req.contextWarningTokens }
            if req.hasCostWarningMode { p.costWarningMode = req.costWarningMode }
            if req.hasCostWarningSharePercent { p.costWarningSharePercent = req.costWarningSharePercent }
            if req.hasCostWarningFixedUsd { p.costWarningFixedUsd = req.costWarningFixedUsd }
            return .message(Psmith_V1_UpdatePreferencesResponse.with { $0.preferences = p })
        }
    }

    func testGeneralCostModeAndAmountSaveAndTellOpenConversations() async throws {
        fake.on("PreferencesService/GetPreferences", .message(Psmith_V1_GetPreferencesResponse.with { $0.preferences = prefs() }))
        echoPreferenceWrites()
        await app.preferences.load()
        let told = expectation(forNotification: .psmithCostThresholdChanged, object: nil)
        told.assertForOverFulfill = false
        page { SettingsGeneral() }

        await press("Fixed amount")
        await waitForCall("PreferencesService/UpdatePreferences")
        let mode: Psmith_V1_UpdatePreferencesRequest = try XCTUnwrap(fake.last("PreferencesService/UpdatePreferences"))
        XCTAssertEqual(mode.costWarningMode, .fixed)
        XCTAssertFalse(mode.hasContextWarningTokens, "a cost write must not touch the context warning")
        await fulfillment(of: [told], timeout: 4)
        await waitFor("the model never took the new mode") { self.app.preferences.preferences.costWarningMode == .fixed }
    }

    func testGeneralAFailedCostWriteShowsUnderTheCostGroupAndRollsBack() async throws {
        fake.on("PreferencesService/GetPreferences", .message(Psmith_V1_GetPreferencesResponse.with { $0.preferences = prefs() }))
        fake.on("PreferencesService/UpdatePreferences", .failure(code: "invalid_argument", message: "mode not allowed"))
        await app.preferences.load()
        page { SettingsGeneral() }
        await press("Fixed amount")
        await waitForLabel("mode not allowed")
        XCTAssertEqual(app.preferences.preferences.costWarningMode, .share, "a refused write must roll back")
        XCTAssertEqual(labels().filter { $0.contains("mode not allowed") }.count, 1,
                       "the error belongs under the control that caused it, once")
    }

    /// The amount has no Save button: a rest after typing commits it.
    func testGeneralATypedCostShareSavesAfterAPause() async throws {
        fake.on("PreferencesService/GetPreferences", .message(Psmith_V1_GetPreferencesResponse.with { $0.preferences = prefs() }))
        echoPreferenceWrites()
        await app.preferences.load()
        page { SettingsGeneral() }
        await waitFor("no amount field") { self.field("10") != nil }
        await type("0", into: try XCTUnwrap(field("10")))
        await waitForLabel("Enter a share above 0%")
        await spin(1.0)
        XCTAssertEqual(fake.count("PreferencesService/UpdatePreferences"), 0, "an invalid share reached the server")

        await type("20", into: try XCTUnwrap(field("10")))
        await waitForCall("PreferencesService/UpdatePreferences")
        let req: Psmith_V1_UpdatePreferencesRequest = try XCTUnwrap(fake.last("PreferencesService/UpdatePreferences"))
        XCTAssertEqual(req.costWarningSharePercent, 20)
        XCTAssertFalse(req.hasCostWarningMode)
        await waitFor("the model never took the share") { self.app.preferences.preferences.costWarningSharePercent == 20 }
    }

    func testGeneralCacheCapStepsAndClearAsksThenEmptiesTheCache() async throws {
        let original = CachePreferences.capBytes
        defer { CachePreferences.capBytes = original }
        CachePreferences.capBytes = 100 * 1024 * 1024
        let cache = try XCTUnwrap(app.client.cache)
        try await cache.set(String(repeating: "x", count: 4_096), kind: "s3-test", id: "blob", capBytes: CachePreferences.capBytes)
        page { SettingsGeneral() }
        await waitForLabel("100 MB")

        await press("Raise cap by 25 MB")
        await waitForLabel("125 MB")
        XCTAssertEqual(CachePreferences.capBytes, 125 * 1024 * 1024)
        await press("Lower cap by 25 MB")
        await press("Lower cap by 25 MB")
        await waitForLabel("75 MB")
        XCTAssertEqual(CachePreferences.capBytes, 75 * 1024 * 1024)

        await press("Clear cache")
        await waitForLabel("from this iPhone?")
        let before = await cache.totalBytes()
        XCTAssertGreaterThan(before, 0, "the cache was cleared before the confirm")
        await press("Cancel")
        await press("Clear cache")
        await press("Clear")
        var after = await cache.totalBytes()
        for _ in 0..<40 where after != 0 {
            await spin(0.05)
            after = await cache.totalBytes()
        }
        XCTAssertEqual(after, 0)
        let gone: String? = await cache.get(String.self, kind: "s3-test", id: "blob")
        XCTAssertNil(gone)
    }

    // MARK: Embedder

    private func embedder(model: String = "nomic-embed-text", enabled: Bool = true) -> Psmith_V1_EmbedderConfig {
        .with { $0.type = "openai"; $0.baseURL = "http://nas.local:11434/v1"; $0.model = model; $0.dimensions = 768; $0.enabled = enabled }
    }

    private func stubEmbedder(embedded: Int32 = 40) {
        fake.on("EmbedderService/GetEmbedderConfig", .message(Psmith_V1_GetEmbedderConfigResponse.with { $0.config = embedder() }))
        fake.on("EmbedderService/ListEmbedderTypes", .message(Psmith_V1_ListEmbedderTypesResponse.with { $0.types = ["voyage", "openai"] }))
        fake.on("EmbedderService/GetEmbedderStats", .message(Psmith_V1_GetEmbedderStatsResponse.with {
            $0.unembeddedCount = 12; $0.workerActive = true; $0.embeddedCount = embedded
        }))
        fake.on("EmbedderService/UpdateEmbedderConfig") { body in
            let req = (try? Psmith_V1_UpdateEmbedderConfigRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_UpdateEmbedderConfigResponse.with {
                $0.config = .with {
                    $0.type = req.type; $0.baseURL = req.baseURL; $0.model = req.model
                    $0.dimensions = req.dimensions; $0.enabled = req.enabled
                }
            })
        }
    }

    func testEmbedderSavesTheDraftAndLeavesTheKeyAlone() async throws {
        stubEmbedder()
        page { SettingsEmbedder() }
        await waitFor("the page never loaded") { self.field(holding: "nomic-embed-text") != nil }
        await type("bge-m3", into: try XCTUnwrap(field(holding: "nomic-embed-text")))
        await press("Save")
        await waitForCall("EmbedderService/UpdateEmbedderConfig")
        let req: Psmith_V1_UpdateEmbedderConfigRequest = try XCTUnwrap(fake.last("EmbedderService/UpdateEmbedderConfig"))
        XCTAssertEqual(req.model, "bge-m3")
        XCTAssertEqual(req.type, "openai")
        XCTAssertEqual(req.baseURL, "http://nas.local:11434/v1")
        XCTAssertEqual(req.dimensions, 768)
        XCTAssertTrue(req.enabled)
        XCTAssertFalse(req.hasApiKey, "an untyped key must be left alone")
        await waitFor("the save bar stayed after a save") { !self.has("Save") }
    }

    func testEmbedderDeleteStoredThenTurnOffSavesDisabled() async throws {
        stubEmbedder()
        fake.on("EmbedderService/DeleteStoredEmbeddings", .message(Psmith_V1_DeleteStoredEmbeddingsResponse.with { $0.clearedCount = 40 }))
        page { SettingsEmbedder() }
        await press("Delete stored embeddings")
        await press("Delete")
        await waitForCall("EmbedderService/DeleteStoredEmbeddings")
        await press("Turn Embedding Off")
        await waitForCall("EmbedderService/UpdateEmbedderConfig")
        let req: Psmith_V1_UpdateEmbedderConfigRequest = try XCTUnwrap(fake.last("EmbedderService/UpdateEmbedderConfig"))
        XCTAssertFalse(req.enabled)
        XCTAssertEqual(req.model, "nomic-embed-text", "turning off must not change the connection")
    }

    func testEmbedderAFailedStoredDeleteGoesBackToTheRow() async throws {
        stubEmbedder()
        fake.on("EmbedderService/DeleteStoredEmbeddings", .unavailable("vectors are locked"))
        page { SettingsEmbedder() }
        await press("Delete stored embeddings")
        await press("Delete")
        await waitForLabel("vectors are locked")
        await waitForElement("Delete stored embeddings")
        XCTAssertFalse(has("Turn Embedding Off"), "nothing was deleted, so there is no next step to ask about")
    }

    func testEmbedderDeleteConfigurationResetsToDefaults() async throws {
        stubEmbedder()
        page { SettingsEmbedder() }
        await press("Delete configuration")
        await press("Delete")
        await waitForCall("EmbedderService/DeleteEmbedderConfig")
        await waitFor("the page kept the deleted endpoint") { self.field(holding: "http://localhost:11434/v1") != nil }
    }

    func testEmbedderTestShowsTheOutcome() async throws {
        stubEmbedder()
        fake.on("EmbedderService/TestEmbedderConfig", .message(Psmith_V1_TestEmbedderConfigResponse.with { $0.ok = false; $0.errorMessage = "connection refused" }))
        page { SettingsEmbedder() }
        await press("Test")
        await waitForLabel("connection refused")
        XCTAssertEqual(fake.count("EmbedderService/TestEmbedderConfig"), 1)
    }

    // MARK: Speech

    private func speech(kind: String = "openai", voice: String = "alloy", keySet: Bool = true) -> Psmith_V1_SpeechConfig {
        .with {
            $0.kind = kind; $0.voice = voice; $0.model = "gpt-4o-mini-tts"; $0.speed = 1
            $0.baseURL = "https://api.openai.com/v1"; $0.apiKeySet = keySet; $0.enabled = true
        }
    }

    private func stubSpeech(_ config: Psmith_V1_SpeechConfig? = nil) {
        let config = config ?? speech()
        fake.on("SpeechService/GetSpeechConfig", .message(Psmith_V1_GetSpeechConfigResponse.with { $0.config = config }))
        fake.on("SpeechService/ListSpeechKinds", .message(Psmith_V1_ListSpeechKindsResponse.with { $0.kinds = ["apple", "openai", "elevenlabs"] }))
        fake.on("SpeechService/UpdateSpeechConfig") { body in
            let req = (try? Psmith_V1_UpdateSpeechConfigRequest(serializedBytes: body)) ?? .init()
            var c = config
            if req.hasVoice { c.voice = req.voice }
            if req.hasKind { c.kind = req.kind }
            if req.hasApiKey { c.apiKeySet = !req.apiKey.isEmpty }
            return .message(Psmith_V1_UpdateSpeechConfigResponse.with { $0.config = c })
        }
    }

    func testSpeechVoiceSavesAndRevertRestores() async throws {
        stubSpeech()
        page { SettingsSpeech() }
        await waitFor("the page never loaded") { self.field(holding: "alloy") != nil }
        await type("verse", into: try XCTUnwrap(field(holding: "alloy")))
        await press("Revert")
        await waitFor("revert didn't restore the voice") { self.field(holding: "alloy") != nil }
        XCTAssertEqual(fake.count("SpeechService/UpdateSpeechConfig"), 0)

        await type("verse", into: try XCTUnwrap(field(holding: "alloy")))
        await press("Save")
        await waitForCall("SpeechService/UpdateSpeechConfig")
        let req: Psmith_V1_UpdateSpeechConfigRequest = try XCTUnwrap(fake.last("SpeechService/UpdateSpeechConfig"))
        XCTAssertEqual(req.voice, "verse")
        XCTAssertEqual(req.kind, "openai")
        XCTAssertFalse(req.hasApiKey && !req.apiKey.isEmpty, "an untyped key must not be replaced")
    }

    func testSpeechRemoveKeyAndResetToOnDevice() async throws {
        stubSpeech()
        page { SettingsSpeech() }
        await waitForLabel("Key saved")
        await press("Remove")
        await waitForCall("SpeechService/UpdateSpeechConfig")
        let req: Psmith_V1_UpdateSpeechConfigRequest = try XCTUnwrap(fake.last("SpeechService/UpdateSpeechConfig"))
        XCTAssertTrue(req.hasApiKey)
        XCTAssertEqual(req.apiKey, "", "removing the key sends an empty one, which clears it")
        await waitFor("the saved-key row stayed") { !self.hasText("Key saved") }

        await press("Reset to on-device")
        XCTAssertEqual(fake.count("SpeechService/DeleteSpeechConfig"), 0, "the first tap only asks")
        await press("Reset")
        await waitForCall("SpeechService/DeleteSpeechConfig")
    }

    func testSpeechTestShowsLatencyOrTheError() async throws {
        stubSpeech()
        fake.on("SpeechService/TestSpeechConfig", .message(Psmith_V1_TestSpeechConfigResponse.with { $0.ok = true; $0.latencyMs = 640; $0.audioBytes = 48_000 }))
        page { SettingsSpeech() }
        await waitFor("the page never loaded") { self.field(holding: "alloy") != nil }
        await press("Test")
        await waitForCall("SpeechService/TestSpeechConfig")
        await waitForLabel("640 ms")

        fake.on("SpeechService/TestSpeechConfig", .unavailable("speech is down"))
        await press("Test")
        await waitForLabel("speech is down")
    }
}
