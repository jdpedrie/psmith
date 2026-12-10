import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The Integrations pane on a fake server: each page loads what the
/// server holds, and what a click or a typed value sends back is read off
/// the requests the server received.
@Suite(.serialized)
@MainActor
struct IntegrationsPaneTests {
    static let size = CGSize(width: 1052, height: 720)

    private func mount(_ backend: FakeBackend, _ page: SettingsIntegration, height: CGFloat = 720) async -> (Bench, BenchWorld) {
        let world = BenchWorld(backend: backend)
        world.navigator.settingsIntegration = page
        let bench = await world.mount(IntegrationsPane(client: world.app.client), size: CGSize(width: Self.size.width, height: height))
        return (bench, world)
    }

    // MARK: Fixtures

    nonisolated private static func langfuse(enabled: Bool = true, host: String = "https://eu.cloud.langfuse.com") -> Psmith_V1_GetLangfuseConfigResponse {
        var r = Psmith_V1_GetLangfuseConfigResponse()
        r.config.host = host
        r.config.publicKey = "pk-lf-1234"
        r.config.secretKeySet = true
        r.config.enabled = enabled
        return r
    }

    nonisolated private static func embedder(enabled: Bool = true) -> Psmith_V1_EmbedderConfig {
        var c = Psmith_V1_EmbedderConfig()
        c.type = "openai"
        c.baseURL = "http://localhost:11434/v1"
        c.model = "nomic-embed-text"
        c.dimensions = 768
        c.apiKeySet = true
        c.enabled = enabled
        return c
    }

    private static func serveEmbedder(_ backend: FakeBackend, enabled: Bool = true, stored: Int32 = 1_204, waiting: Int32 = 37) {
        var get = Psmith_V1_GetEmbedderConfigResponse()
        get.config = embedder(enabled: enabled)
        backend.stub("EmbedderService/GetEmbedderConfig", get)
        var types = Psmith_V1_ListEmbedderTypesResponse()
        types.types = ["openai", "voyage"]
        backend.stub("EmbedderService/ListEmbedderTypes", types)
        var stats = Psmith_V1_GetEmbedderStatsResponse()
        stats.embeddedCount = stored
        stats.unembeddedCount = waiting
        stats.workerActive = true
        backend.stub("EmbedderService/GetEmbedderStats", stats)
        // The server answers a save with the row it now holds.
        backend.on("EmbedderService/UpdateEmbedderConfig") { (req: Psmith_V1_UpdateEmbedderConfigRequest) in
            var out = Psmith_V1_UpdateEmbedderConfigResponse()
            out.config = embedder(enabled: req.hasEnabled ? req.enabled : enabled)
            if req.hasModel { out.config.model = req.model }
            if req.hasDimensions { out.config.dimensions = req.dimensions }
            if req.hasBaseURL { out.config.baseURL = req.baseURL }
            return out
        }
    }

    private static func serveSpeech(_ backend: FakeBackend, kind: String = "openai-compatible") {
        var get = Psmith_V1_GetSpeechConfigResponse()
        get.config.kind = kind
        get.config.voice = kind == PsmithSpeechConfig.kindAppleLocal ? "" : "alloy"
        get.config.model = kind == PsmithSpeechConfig.kindAppleLocal ? "" : "gpt-4o-mini-tts"
        get.config.speed = 1.2
        get.config.apiKeySet = kind != PsmithSpeechConfig.kindAppleLocal
        get.config.enabled = true
        backend.stub("SpeechService/GetSpeechConfig", get)
        var kinds = Psmith_V1_ListSpeechKindsResponse()
        kinds.kinds = [PsmithSpeechConfig.kindAppleLocal, "grok", "openai-compatible"]
        backend.stub("SpeechService/ListSpeechKinds", kinds)
        var providers = Psmith_V1_ListUserModelProvidersResponse()
        var p = Psmith_V1_UserModelProvider()
        p.id = "provider-openai"
        p.label = "OpenAI"
        p.type = "openai"
        providers.providers = [p]
        backend.stub("ModelProvidersService/ListUserModelProviders", providers)
        let held = get.config
        backend.on("SpeechService/UpdateSpeechConfig") { (req: Psmith_V1_UpdateSpeechConfigRequest) in
            var out = Psmith_V1_UpdateSpeechConfigResponse()
            out.config = held
            if req.hasKind { out.config.kind = req.kind }
            if req.hasVoice { out.config.voice = req.voice }
            if req.hasApiKey { out.config.apiKeySet = !req.apiKey.isEmpty }
            return out
        }
    }

    nonisolated private static func call(_ id: String, _ tool: String, status: String = "ok", error: String = "", took: TimeInterval = 0.25,
                             at: Date = Date().addingTimeInterval(-2 * 3600 - 60)) -> Psmith_V1_DeviceToolCall {
        var c = Psmith_V1_DeviceToolCall()
        c.id = id
        c.conversationID = "conv-1"
        c.toolName = tool
        c.inputJson = Data(#"{"query":"standup","days":7}"#.utf8)
        c.outputJson = status == "ok" ? Data(#"{"events":[{"title":"Standup"}]}"#.utf8) : Data()
        c.status = status
        c.errorMessage = error
        c.invokedAt = Google_Protobuf_Timestamp(date: at)
        c.completedAt = Google_Protobuf_Timestamp(date: at.addingTimeInterval(took))
        return c
    }

    // MARK: Pure

    @Test
    func theSaveBarNamesTheFirstChangeAndCountsTheRest() {
        #expect(IntegrationsPane.summary([]) == "Unsaved changes")
        #expect(IntegrationsPane.summary(["Host"]) == "Host changed")
        #expect(IntegrationsPane.summary(["Host", "Public key", "Secret key"]) == "Host and 2 more changed")
    }

    @Test
    func activityJSONIsPrettyPrintedWithSortedKeysAndADashWhenEmptyOrBroken() {
        #expect(ActivityRow.pretty(Data(#"{"b":1,"a":"x"}"#.utf8)) == "{\n  \"a\" : \"x\",\n  \"b\" : 1\n}")
        #expect(ActivityRow.pretty(Data()) == "—")
        #expect(ActivityRow.pretty(Data("not json".utf8)) == "—")
    }

    // MARK: The list

    @Test
    func theListShowsEachServicesStateAndAClickSwitchesThePage() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.stub("LangfuseService/GetLangfuseConfig", Self.langfuse())
        Self.serveEmbedder(backend)
        Self.serveSpeech(backend)
        let (bench, world) = await mount(backend, .langfuse)
        defer { bench.close() }
        await bench.waitForLabel("Send Test Trace")
        // Langfuse and the embedder are on; speech is a cloud engine.
        #expect(bench.has("Langfuse, Tracing and cost, On"))
        #expect(bench.has("Embedder, Memory search, On"))
        #expect(bench.has("Speech, Read replies aloud, Cloud"))
        #expect(bench.has("Device tools, Calendar, reminders, notes"), "no folder, so no chip")
        bench.snapshot("langfuse")

        let speech = try #require(bench.control(containing: "Speech"))
        await bench.click(speech)
        #expect(world.navigator.settingsIntegration == .speech)
        await bench.waitForLabel("Test Synthesis")

        let embedder = try #require(bench.control(containing: "Embedder"))
        await bench.click(embedder)
        #expect(world.navigator.settingsIntegration == .embedder)
        await bench.waitForLabel("Test Connection")
    }

    // MARK: Langfuse

    @Test
    func langfuseSavesOnlyWhatChangedAndDiscardPutsTheFieldBack() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.stub("LangfuseService/GetLangfuseConfig", Self.langfuse())
        backend.on("LangfuseService/UpdateLangfuseConfig") { (req: Psmith_V1_UpdateLangfuseConfigRequest) in
            var out = Psmith_V1_UpdateLangfuseConfigResponse()
            out.config = Self.langfuse(host: req.host).config
            return out
        }
        let (bench, _) = await mount(backend, .langfuse)
        defer { bench.close() }
        await bench.waitForLabel("Send Test Trace")
        #expect(!bench.has("Save"), "nothing to save until something changes")
        #expect(bench.field("Host")?.stringValue == "https://eu.cloud.langfuse.com")

        await bench.fill("Public key", "pk-lf-typo")
        await bench.waitForLabel("Public key changed", timeout: 3)
        #expect(!bench.isEnabled("Send Test Trace"), "the test uses the saved keys, so it waits for a save")
        await bench.click("Discard")
        #expect(bench.field("Public key")?.stringValue == "pk-lf-1234")
        #expect(!bench.has("Save"))
        #expect(backend.count("LangfuseService/UpdateLangfuseConfig") == 0)

        await bench.fill("Host", "https://langfuse.example.test")
        await bench.fill("Secret", "sk-lf-new")
        await bench.waitForLabel("Host and 1 more changed", timeout: 3)
        bench.snapshot("langfuse-unsaved")
        await bench.click("Save")
        await bench.waitFor("the save never reached the server") { backend.count("LangfuseService/UpdateLangfuseConfig") == 1 }
        let sent = try #require(backend.requests("LangfuseService/UpdateLangfuseConfig", as: Psmith_V1_UpdateLangfuseConfigRequest.self).first)
        #expect(sent.host == "https://langfuse.example.test")
        #expect(sent.secretKey == "sk-lf-new")
        await bench.waitForNoLabel("Save")
        #expect(bench.field("Host")?.stringValue == "https://langfuse.example.test")
        #expect(bench.field("Secret")?.stringValue == "", "the typed secret is not kept once saved")
    }

    @Test
    func langfuseSwitchTurnsTracingOffOnTheServer() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.stub("LangfuseService/GetLangfuseConfig", Self.langfuse())
        backend.on("LangfuseService/UpdateLangfuseConfig") { (req: Psmith_V1_UpdateLangfuseConfigRequest) in
            var out = Psmith_V1_UpdateLangfuseConfigResponse()
            out.config = Self.langfuse(enabled: req.enabled).config
            return out
        }
        let (bench, _) = await mount(backend, .langfuse)
        defer { bench.close() }
        await bench.waitForLabel("Send Test Trace")
        #expect(bench.value("Send traces") == "1")
        await bench.click("Send traces")
        await bench.waitForLabel("Send traces changed", timeout: 3)
        await bench.click("Save")
        await bench.waitFor("the switch never saved") { backend.count("LangfuseService/UpdateLangfuseConfig") == 1 }
        let sent = try #require(backend.requests("LangfuseService/UpdateLangfuseConfig", as: Psmith_V1_UpdateLangfuseConfigRequest.self).first)
        #expect(sent.hasEnabled && !sent.enabled)
        await bench.waitForNoLabel("Save")
        #expect(bench.value("Send traces") == "0")
        #expect(bench.has("Langfuse, Tracing and cost"), "the list drops the On chip with it")
    }

    @Test
    func langfuseTestTraceShowsTheOutcomeUnderItsRow() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.stub("LangfuseService/GetLangfuseConfig", Self.langfuse())
        var ok = Psmith_V1_TestLangfuseConfigResponse()
        ok.ok = true
        ok.latencyMs = 42
        backend.stub("LangfuseService/TestLangfuseConfig", ok)
        let (bench, _) = await mount(backend, .langfuse)
        defer { bench.close() }
        await bench.click("Send Test Trace")
        await bench.waitForLabel("Sent in 42 ms. Look for it in your Langfuse Traces tab.")

        var bad = Psmith_V1_TestLangfuseConfigResponse()
        bad.ok = false
        bad.latencyMs = 9
        bad.errorMessage = "401 from Langfuse: invalid credentials"
        backend.stub("LangfuseService/TestLangfuseConfig", bad)
        await bench.click("Send Test Trace")
        await bench.waitForLabel("Test failed after 9 ms")
        #expect(bench.has("401 from Langfuse: invalid credentials"))
        #expect(backend.count("LangfuseService/TestLangfuseConfig") == 2)
        bench.snapshot("langfuse-test-failed")
    }

    @Test
    func langfuseDeleteAsksInItsRowAndCancelLeavesTheServerAlone() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.stub("LangfuseService/GetLangfuseConfig", Self.langfuse())
        let (bench, _) = await mount(backend, .langfuse)
        defer { bench.close() }
        await bench.click("Delete…")
        await bench.waitForLabel("Delete the Langfuse configuration?")
        bench.snapshot("langfuse-confirm-delete")
        await bench.click("Cancel")
        await bench.waitForLabel("Delete…")
        #expect(backend.count("LangfuseService/DeleteLangfuseConfig") == 0)

        // Once deleted the server has no row: its answer is the empty one.
        await bench.click("Delete…")
        backend.clear("LangfuseService/GetLangfuseConfig")
        await bench.click("Delete")
        await bench.waitFor("the delete never reached the server") { backend.count("LangfuseService/DeleteLangfuseConfig") == 1 }
        await bench.waitFor("the keys are still shown") { bench.field("Public key")?.stringValue == "" }
        #expect(bench.value("Send traces") == "0")
    }

    @Test
    func langfuseLoadFailureOffersRetryAndASaveFailureKeepsTheEdit() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.fail("LangfuseService/GetLangfuseConfig", code: "unavailable", "database is restarting")
        let (bench, _) = await mount(backend, .langfuse)
        defer { bench.close() }
        await bench.waitForLabel("Couldn't load these settings")
        #expect(bench.has(containing: "database is restarting"))
        bench.snapshot("langfuse-load-failed")

        backend.stub("LangfuseService/GetLangfuseConfig", Self.langfuse())
        await bench.click("Retry")
        await bench.waitForLabel("Send Test Trace")

        backend.fail("LangfuseService/UpdateLangfuseConfig", code: "invalid_argument", "host must be https")
        await bench.fill("Host", "http://plain.example.test")
        await bench.click("Save")
        await bench.waitForLabel("Couldn't save")
        #expect(bench.has(containing: "host must be https"))
        #expect(bench.field("Host")?.stringValue == "http://plain.example.test")
        #expect(bench.has("Save"), "still unsaved")
    }

    // MARK: Embedder

    @Test
    func embedderShowsTheBacklogAndRefusesASizeTheServerWould() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serveEmbedder(backend)
        let (bench, _) = await mount(backend, .embedder)
        defer { bench.close() }
        await bench.waitForLabel("Test Connection")
        #expect(bench.has("37 messages waiting"))
        #expect(bench.has("Worker active"))
        #expect(bench.has("1,204 messages"))
        bench.snapshot("embedder")

        await bench.fill("Dimensions", "9000")
        await bench.commit()
        await bench.waitForLabel("Dimensions run from 1 to 8,192.")
        #expect(!bench.isEnabled("Save"))

        await bench.fill("Dimensions", "1536")
        await bench.commit()
        await bench.waitForLabel(containing: "Saving deletes the 1,204 stored embeddings")
        bench.snapshot("embedder-reembed-note")
        #expect(bench.isEnabled("Save"))
        await bench.click("Save")
        await bench.waitFor("the save never reached the server") { backend.count("EmbedderService/UpdateEmbedderConfig") == 1 }
        let sent = try #require(backend.requests("EmbedderService/UpdateEmbedderConfig", as: Psmith_V1_UpdateEmbedderConfigRequest.self).first)
        #expect(sent.dimensions == 1536)
        #expect(!sent.hasApiKey, "an untouched key is left alone")
        await bench.waitForNoLabel("Save")
    }

    @Test
    func embedderTestConnectionReportsBothOutcomes() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serveEmbedder(backend)
        var ok = Psmith_V1_TestEmbedderConfigResponse()
        ok.ok = true
        ok.latencyMs = 1_250
        backend.stub("EmbedderService/TestEmbedderConfig", ok)
        let (bench, _) = await mount(backend, .embedder)
        defer { bench.close() }
        await bench.click("Test Connection")
        await bench.waitForLabel("Connected in 1,250 ms")

        var bad = Psmith_V1_TestEmbedderConfigResponse()
        bad.latencyMs = 30
        bad.errorMessage = "connection refused"
        backend.stub("EmbedderService/TestEmbedderConfig", bad)
        await bench.click("Test Connection")
        await bench.waitForLabel("Test failed after 30 ms")
        #expect(bench.has("connection refused"))
    }

    @Test
    func deletingStoredEmbeddingsAsksThenOffersToTurnTheEmbedderOff() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serveEmbedder(backend)
        var cleared = Psmith_V1_DeleteStoredEmbeddingsResponse()
        cleared.clearedCount = 1_204
        backend.stub("EmbedderService/DeleteStoredEmbeddings", cleared)
        let (bench, _) = await mount(backend, .embedder)
        defer { bench.close() }
        await bench.waitForLabel("Test Connection")
        #expect(bench.has("Clears all 1,204 vectors. The configuration stays."))

        // Two Delete… buttons in the danger zone; stored embeddings is first.
        await bench.click("Delete…", index: 0)
        await bench.waitForLabel("Delete 1,204 stored embeddings?")
        await bench.click("Cancel")
        #expect(backend.count("EmbedderService/DeleteStoredEmbeddings") == 0)

        await bench.click("Delete…", index: 0)
        await bench.click("Delete")
        await bench.waitForLabel("Embeddings deleted. What next?")
        #expect(backend.count("EmbedderService/DeleteStoredEmbeddings") == 1)
        #expect(bench.has(containing: "Re-embedding sends all 1,241 messages through nomic-embed-text again."))
        bench.snapshot("embedder-what-next")

        await bench.click("Turn Embedding Off")
        await bench.waitFor("turning it off never saved") { backend.count("EmbedderService/UpdateEmbedderConfig") == 1 }
        let sent = try #require(backend.requests("EmbedderService/UpdateEmbedderConfig", as: Psmith_V1_UpdateEmbedderConfigRequest.self).first)
        #expect(sent.hasEnabled && !sent.enabled)
        await bench.waitFor("the switch stayed on") { bench.value("Use this embedder") == "0" }
        #expect(!bench.has("Embeddings deleted. What next?"))
    }

    @Test
    func reEmbedLeavesTheEmbedderOnAndDeletingTheConfigurationCallsTheServer() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serveEmbedder(backend)
        let (bench, _) = await mount(backend, .embedder)
        defer { bench.close() }
        await bench.click("Delete…", index: 0)
        await bench.click("Delete")
        await bench.waitForLabel("Embeddings deleted. What next?")
        await bench.click("Re-embed")
        await bench.waitForNoLabel("Embeddings deleted. What next?")
        #expect(backend.count("EmbedderService/UpdateEmbedderConfig") == 0)
        #expect(bench.value("Use this embedder") == "1")

        await bench.click("Delete…", index: 1)
        await bench.waitForLabel("Delete the embedder configuration?")
        await bench.click("Delete")
        await bench.waitFor("the delete never reached the server") { backend.count("EmbedderService/DeleteEmbedderConfig") == 1 }
    }

    // MARK: Speech

    @Test
    func speechCloudEngineTestsRemovesItsKeyAndResets() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serveSpeech(backend)
        var ok = Psmith_V1_TestSpeechConfigResponse()
        ok.ok = true
        ok.latencyMs = 310
        ok.audioBytes = 48_200
        backend.stub("SpeechService/TestSpeechConfig", ok)
        // Tall enough for the Check and reset groups under the fold.
        let (bench, _) = await mount(backend, .speech, height: 1_000)
        defer { bench.close() }
        await bench.waitForLabel("Test Synthesis")
        #expect(bench.field("Voice")?.stringValue == "alloy")
        #expect(bench.has("1.2×"))
        #expect(bench.has("Reuse a provider's key"))
        bench.snapshot("speech-cloud")

        await bench.click("Test Synthesis")
        await bench.waitForLabel("48,200 bytes of audio in 310 ms")

        var bad = Psmith_V1_TestSpeechConfigResponse()
        bad.latencyMs = 12
        bad.errorMessage = "voice not found"
        backend.stub("SpeechService/TestSpeechConfig", bad)
        await bench.click("Test Synthesis")
        await bench.waitForLabel("Test failed after 12 ms")
        #expect(bench.has("voice not found"))

        await bench.click("Remove")
        await bench.waitFor("removing the key never reached the server") { backend.count("SpeechService/UpdateSpeechConfig") == 1 }
        let cleared = try #require(backend.requests("SpeechService/UpdateSpeechConfig", as: Psmith_V1_UpdateSpeechConfigRequest.self).first)
        #expect(cleared.hasApiKey && cleared.apiKey.isEmpty, "an explicit empty key clears it")
        await bench.waitForNoLabel("Remove")

        await bench.click("Reset…")
        await bench.waitForLabel("Reset speech to the on-device voice?")
        await bench.click("Reset")
        await bench.waitFor("the reset never reached the server") { backend.count("SpeechService/DeleteSpeechConfig") == 1 }
    }

    @Test
    func speechEngineSwitchShowsThatEnginesFieldsAndSavesTheKind() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serveSpeech(backend, kind: PsmithSpeechConfig.kindAppleLocal)
        let (bench, _) = await mount(backend, .speech)
        defer { bench.close() }
        await bench.waitForLabel("On this Mac")
        #expect(bench.field("Model") == nil, "the Mac's own voice has no model")
        #expect(!bench.has("Test Synthesis"))
        #expect(bench.has("Speech, Read replies aloud"), "no Cloud chip for the Mac's own voice")
        bench.snapshot("speech-on-device")

        await bench.click("OpenAI-compatible")
        await bench.waitFor("the cloud fields never showed") { bench.field("Base URL") != nil && bench.field("Model") != nil }
        await bench.fill("Voice", "verse")
        await bench.waitForLabel("Engine and 1 more changed", timeout: 3)
        await bench.click("Grok")
        #expect(bench.field("Base URL") == nil, "only the OpenAI-compatible engine takes a base URL")
        await bench.click("Save")
        await bench.waitFor("the save never reached the server") { backend.count("SpeechService/UpdateSpeechConfig") == 1 }
        let sent = try #require(backend.requests("SpeechService/UpdateSpeechConfig", as: Psmith_V1_UpdateSpeechConfigRequest.self).first)
        #expect(sent.kind == "grok")
        #expect(sent.voice == "verse")
    }

    @Test
    func speakRepliesSwitchIsKeptOnThisMac() async throws {
        let saved = UserDefaults.standard.object(forKey: SpeechPreferences.autoSpeakKey)
        defer { UserDefaults.standard.set(saved, forKey: SpeechPreferences.autoSpeakKey) }
        UserDefaults.standard.set(false, forKey: SpeechPreferences.autoSpeakKey)
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serveSpeech(backend, kind: PsmithSpeechConfig.kindAppleLocal)
        let (bench, _) = await mount(backend, .speech)
        defer { bench.close() }
        await bench.click("Speak replies as they arrive")
        #expect(UserDefaults.standard.bool(forKey: SpeechPreferences.autoSpeakKey))
        #expect(!bench.has("Save"), "a setting of this Mac has nothing to send")
        #expect(backend.count("SpeechService/UpdateSpeechConfig") == 0)
    }

    // MARK: Device tools

    @Test
    func deviceToolsListsCallsOpensOneAndRefreshes() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var list = Psmith_V1_ListDeviceToolCallsResponse()
        list.calls = [
            Self.call("c1", "calendar_search"),
            Self.call("c2", "reminders_add", status: "error", error: "Reminders access was denied", took: 2.4),
            Self.call("c3", "files_read", status: "timeout", took: 30),
        ]
        backend.stub("DeviceToolsService/ListDeviceToolCalls", list)
        let (bench, _) = await mount(backend, .deviceTools)
        defer { bench.close() }
        await bench.waitForLabel(containing: "calendar_search")
        let labels = bench.labels()
        #expect(labels.contains { $0.contains("250 ms") })
        #expect(labels.contains { $0.contains("2.4 s") })
        #expect(labels.contains { $0.contains("timed out") })
        #expect(!bench.has("Reminders access was denied"), "a row is folded until clicked")

        let failed = try #require(bench.control(containing: "reminders_add"))
        await bench.click(failed)
        await bench.waitForLabel("Reminders access was denied")
        #expect(bench.has(containing: "\"query\" : \"standup\""))
        bench.snapshot("device-tools-call-open")
        let row = try #require(bench.control(containing: "reminders_add"))
        await bench.click(row)
        await bench.waitForNoLabel("Reminders access was denied")

        list.calls = [Self.call("c4", "calendar_create")]
        backend.stub("DeviceToolsService/ListDeviceToolCalls", list)
        await bench.click("Refresh")
        await bench.waitForLabel(containing: "calendar_create")
        #expect(!bench.has(containing: "calendar_search"))
        #expect(backend.count("DeviceToolsService/ListDeviceToolCalls") == 2)
    }

    @Test
    func deviceToolsLoadsOlderCallsFromTheLastOneAndSaysWhenItCant() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let start = Date(timeIntervalSince1970: 1_750_000_000)
        let older = Self.call("older", "files_list", at: start.addingTimeInterval(-900))
        backend.on("DeviceToolsService/ListDeviceToolCalls") { (req: Psmith_V1_ListDeviceToolCallsRequest) in
            var out = Psmith_V1_ListDeviceToolCallsResponse()
            // A full first page, so there may be more behind it.
            out.calls = req.hasBefore ? [older] : (0..<50).map { Self.call("c\($0)", "calendar_search", at: start.addingTimeInterval(-Double($0))) }
            return out
        }
        // Tall enough that the fiftieth row appears, which asks for more.
        let world = BenchWorld(backend: backend)
        world.navigator.settingsIntegration = .deviceTools
        let bench = await world.mount(IntegrationsPane(client: world.app.client), size: CGSize(width: 1052, height: 2_600))
        defer { bench.close() }
        await bench.waitFor("the older page was never asked for") {
            backend.requests("DeviceToolsService/ListDeviceToolCalls", as: Psmith_V1_ListDeviceToolCallsRequest.self).contains { $0.hasBefore }
        }
        let asked = try #require(backend.requests("DeviceToolsService/ListDeviceToolCalls", as: Psmith_V1_ListDeviceToolCallsRequest.self).last)
        #expect(abs(asked.before.date.timeIntervalSince(start.addingTimeInterval(-49))) < 1, "the cursor is the last row's time")
        await bench.waitForLabel(containing: "files_list")

        backend.fail("DeviceToolsService/ListDeviceToolCalls", code: "unavailable", "server went away")
        await bench.press("Refresh")
        await bench.waitForLabel(containing: "Couldn't load activity")
        #expect(bench.has(containing: "server went away"))
    }

    @Test
    func deviceToolsWithNothingYetSaysSoAndForgettingTheFolderTellsTheServer() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-notes-\(UUID().uuidString.prefix(6))", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        #expect(!FilesFolderBookmark.isSet, "the test process starts with no notes folder")
        try FilesFolderBookmark.save(folderURL: dir)
        defer { FilesFolderBookmark.clear() }

        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, _) = await mount(backend, .deviceTools)
        defer { bench.close() }
        await bench.waitForLabel("No calls yet. Calls the model makes on your devices show up here.")
        #expect(bench.has(dir.lastPathComponent))
        #expect(bench.has("Device tools, Calendar, reminders, notes, Folder set"))
        #expect(bench.has("Change Folder…"))
        await bench.click("Forget Folder")
        await bench.waitForLabel("Forget the notes folder?")
        await bench.click("Cancel")
        #expect(FilesFolderBookmark.isSet)

        await bench.click("Forget Folder")
        await bench.click("Forget Folder")
        await bench.waitFor("the folder is still set") { !FilesFolderBookmark.isSet }
        #expect(bench.has("None yet."))
        #expect(bench.has("Choose Folder…"))
        #expect(bench.has("Device tools, Calendar, reminders, notes"), "the list drops its chip")
        // The server offers the files tools only while a folder is set.
        await bench.waitFor("the server was never told") { backend.count("DeviceToolsService/RegisterCapabilities") >= 1 }
    }
}
