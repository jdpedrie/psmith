import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// First run on a fake server: pick a provider, give it a key, enable
/// models. What each step sends is read off the requests the server got,
/// and the gate lifting is read off the providers model.
@Suite(.serialized)
@MainActor
struct OnboardingTests {
    static let size = CGSize(width: 900, height: 640)

    // MARK: Fixtures

    nonisolated static func template(_ id: String, _ name: String, driver: String, base: String? = nil,
                                     env: String? = nil, preset: String? = nil) -> Psmith_V1_ProviderTemplate {
        var t = Psmith_V1_ProviderTemplate()
        t.catalogProviderID = id
        t.name = name
        t.driverType = driver
        if let base { t.apiBase = base }
        if let env { t.envKey = env }
        if let preset { t.presetID = preset }
        t.logoSlug = id
        return t
    }

    nonisolated static func discovered(_ id: String, _ name: String, streaming: Bool = true, enabled: Bool = false) -> Psmith_V1_DiscoveredModel {
        var m = Psmith_V1_DiscoveredModel()
        m.modelID = id
        m.displayName = name
        m.capabilities.streaming = streaming
        m.alreadyEnabled = enabled
        return m
    }

    nonisolated static func provider(_ req: Psmith_V1_CreateUserModelProviderRequest) -> Psmith_V1_UserModelProvider {
        var p = Psmith_V1_UserModelProvider()
        p.id = "provider-new"
        p.type = req.type
        p.label = req.label
        return p
    }

    /// A server with three templates and nothing configured. Creating a
    /// provider makes it show in the list; enabling models makes its
    /// detail carry them, which is what lifts the onboarding gate.
    static func serve(_ backend: FakeBackend, models: [Psmith_V1_DiscoveredModel]) {
        var templates = Psmith_V1_ListProviderTemplatesResponse()
        templates.templates = [
            template("anthropic", "Anthropic", driver: "anthropic", env: "ANTHROPIC_API_KEY"),
            template("groq", "Groq", driver: "openai-compatible", base: "https://api.groq.com/openai/v1", env: "GROQ_API_KEY", preset: "groq"),
            template("custom", "Custom endpoint", driver: "openai-compatible"),
        ]
        backend.stub("ModelProvidersService/ListProviderTemplates", templates)
        let created = Locked<Psmith_V1_UserModelProvider?>(nil)
        let enabled = Locked<[Psmith_V1_UserModel]>([])
        backend.on("ModelProvidersService/CreateUserModelProvider") { (req: Psmith_V1_CreateUserModelProviderRequest) in
            var out = Psmith_V1_CreateUserModelProviderResponse()
            out.provider = provider(req)
            created.value = out.provider
            return out
        }
        backend.on("ModelProvidersService/ListUserModelProviders") { (_: Psmith_V1_ListUserModelProvidersRequest) in
            var out = Psmith_V1_ListUserModelProvidersResponse()
            out.providers = created.value.map { [$0] } ?? []
            return out
        }
        backend.on("ModelProvidersService/GetUserModelProvider") { (_: Psmith_V1_GetUserModelProviderRequest) in
            var out = Psmith_V1_GetUserModelProviderResponse()
            if let p = created.value { out.provider = p }
            out.enabledModels = enabled.value
            return out
        }
        var found = Psmith_V1_DiscoverModelsResponse()
        found.models = models
        backend.stub("ModelProvidersService/DiscoverModels", found)
        backend.on("ModelProvidersService/EnableModels") { (req: Psmith_V1_EnableModelsRequest) in
            var out = Psmith_V1_EnableModelsResponse()
            out.enabled = req.modelIds.map { id in
                var m = Psmith_V1_UserModel()
                m.userModelProviderID = req.userModelProviderID
                m.modelID = id
                m.displayName = id
                return m
            }
            enabled.value = out.enabled
            return out
        }
    }

    static let models = [
        discovered("llama-3.3-70b", "Llama 3.3 70B"),
        discovered("whisper-large", "Whisper Large", streaming: false),
        discovered("gemma-2", "Gemma 2", enabled: true),
    ]

    private func mount(_ backend: FakeBackend) async -> (Bench, BenchWorld) {
        let world = BenchWorld(backend: backend)
        let bench = await world.mount(MacOnboarding(), size: Self.size)
        return (bench, world)
    }

    private func checkboxes(_ bench: Bench) -> [NSObject] {
        bench.elements().filter { MacE2E.role($0) == "AXCheckBox" }
    }

    private func config(_ req: Psmith_V1_CreateUserModelProviderRequest) -> [String: String] {
        (try? JSONSerialization.jsonObject(with: req.config) as? [String: String]) ?? [:]
    }

    // MARK: The whole run

    @Test
    func aPresetProviderIsAddedWithItsKeyAndTheStreamingModelIsEnabled() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, models: Self.models)
        let (bench, world) = await mount(backend)
        defer { bench.close() }
        await world.app.providers.load()
        #expect(world.app.providers.needsOnboarding, "no provider yet, so the gate is down")

        await bench.waitForLabel(containing: "Groq")
        #expect(bench.has("Welcome to Psmith"))
        #expect(bench.has("Choose a provider"))
        #expect(bench.has(containing: "Anthropic"))
        #expect(bench.has(containing: "Custom endpoint"))
        bench.snapshot("provider")

        await bench.click(try #require(bench.control(containing: "Groq")))
        await bench.waitForLabel("Add Provider")
        #expect(bench.field("Label")?.stringValue == "Groq", "the label starts as the template's name")
        #expect(bench.field("API base URL")?.stringValue == "https://api.groq.com/openai/v1")
        #expect(bench.has(containing: "set GROQ_API_KEY on the server"))
        #expect(!bench.isEnabled("Add Provider"), "no key yet")

        await bench.fill("Label", "  Groq work  ")
        await bench.fill("API key", "gsk-test")
        #expect(bench.isEnabled("Add Provider"))
        bench.snapshot("key")

        await bench.click("Add Provider")
        await bench.waitForLabel("Finish Setup")
        let sent = try #require(backend.requests("ModelProvidersService/CreateUserModelProvider", as: Psmith_V1_CreateUserModelProviderRequest.self).first)
        #expect(sent.type == "openai-compatible")
        #expect(sent.label == "Groq work", "the label is trimmed")
        #expect(config(sent) == ["api_key": "gsk-test", "base_url": "https://api.groq.com/openai/v1", "preset_id": "groq"])
        #expect(backend.requests("ModelProvidersService/DiscoverModels", as: Psmith_V1_DiscoverModelsRequest.self).first?.userModelProviderID == "provider-new")

        await bench.waitForLabel("llama-3.3-70b")
        #expect(bench.has("whisper-large"))
        #expect(bench.has("gemma-2 · already enabled"))
        let boxes = checkboxes(bench)
        #expect(boxes.map { MacE2E.value($0) } == ["1", "0", "1"], "streaming models start ticked; one already on shows ticked")
        #expect(!Bench.isEnabled(boxes[2]), "a model already on can't be unticked here")
        #expect(bench.isEnabled("Finish Setup"))
        bench.snapshot("models")

        await bench.click(boxes[1])
        #expect(MacE2E.value(checkboxes(bench)[1]) == "1")
        await bench.click("Finish Setup")
        await bench.waitFor("the models were never enabled") { backend.count("ModelProvidersService/EnableModels") == 1 }
        let enable = try #require(backend.requests("ModelProvidersService/EnableModels", as: Psmith_V1_EnableModelsRequest.self).first)
        #expect(enable.userModelProviderID == "provider-new")
        #expect(Set(enable.modelIds) == ["llama-3.3-70b", "whisper-large"])
        await bench.waitFor("the gate never lifted") { !world.app.providers.needsOnboarding }
    }

    @Test
    func untickingTheOnlyModelDisablesFinishAndTickingItBackEnablesIt() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, models: [Self.discovered("llama-3.3-70b", "Llama 3.3 70B")])
        let (bench, _) = await mount(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Groq")
        await bench.click(try #require(bench.control(containing: "Groq")))
        await bench.fill("API key", "gsk-test")
        await bench.click("Add Provider")
        await bench.waitForLabel("llama-3.3-70b")

        await bench.click(try #require(checkboxes(bench).first))
        #expect(MacE2E.value(try #require(checkboxes(bench).first)) == "0")
        #expect(!bench.isEnabled("Finish Setup"), "nothing ticked, nothing to enable")
        await bench.click(try #require(checkboxes(bench).first))
        #expect(bench.isEnabled("Finish Setup"))
        #expect(backend.count("ModelProvidersService/EnableModels") == 0)
    }

    // MARK: The key step

    @Test
    func aNativeProviderSendsOnlyItsKeyAndBackReturnsToTheList() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, models: Self.models)
        let (bench, _) = await mount(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Anthropic")
        await bench.click(try #require(bench.control(containing: "Anthropic")))
        await bench.waitForLabel("Add Provider")
        #expect(bench.field("API base URL") == nil, "a native driver has no base URL to give")
        #expect(bench.has(containing: "set ANTHROPIC_API_KEY on the server"))

        await bench.click("Back")
        await bench.waitForLabel("Choose a provider")
        #expect(!bench.has("Add Provider"))

        await bench.click(try #require(bench.control(containing: "Anthropic")))
        await bench.fill("API key", "sk-ant-test")
        await bench.click("Add Provider")
        await bench.waitForLabel("Finish Setup")
        let sent = try #require(backend.requests("ModelProvidersService/CreateUserModelProvider", as: Psmith_V1_CreateUserModelProviderRequest.self).first)
        #expect(sent.type == "anthropic")
        #expect(config(sent) == ["api_key": "sk-ant-test"])
    }

    @Test
    func aCustomEndpointNeedsItsBaseURLAndABlankLabelIsRefused() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, models: Self.models)
        let (bench, _) = await mount(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Custom endpoint")
        await bench.click(try #require(bench.control(containing: "Custom endpoint")))
        await bench.waitForLabel("Add Provider")
        #expect(bench.field("API base URL")?.stringValue == "")
        #expect(!bench.has(containing: "on the server"), "no conventional variable to name")

        await bench.fill("API key", "key")
        #expect(!bench.isEnabled("Add Provider"), "an OpenAI-compatible endpoint needs its address")
        await bench.fill("API base URL", "http://localhost:11434/v1")
        #expect(bench.isEnabled("Add Provider"))
        await bench.fill("Label", "   ")
        #expect(!bench.isEnabled("Add Provider"), "a provider needs a name")
        await bench.fill("Label", "Ollama")

        await bench.click("Add Provider")
        await bench.waitForLabel("Finish Setup")
        let sent = try #require(backend.requests("ModelProvidersService/CreateUserModelProvider", as: Psmith_V1_CreateUserModelProviderRequest.self).first)
        #expect(sent.label == "Ollama")
        #expect(config(sent) == ["api_key": "key", "base_url": "http://localhost:11434/v1"], "no preset for a custom endpoint")
    }

    @Test
    func aRefusedKeyStaysOnTheKeyStepWithTheServersReason() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, models: Self.models)
        backend.fail("ModelProvidersService/CreateUserModelProvider", code: "invalid_argument", "the key was rejected")
        let (bench, world) = await mount(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Groq")
        await bench.click(try #require(bench.control(containing: "Groq")))
        await bench.fill("API key", "bad")
        await bench.click("Add Provider")
        await bench.waitForLabel(containing: "Couldn’t add the provider")
        #expect(bench.has(containing: "the key was rejected"))
        #expect(bench.has("Add Provider"), "still on the key step")
        #expect(world.app.providers.providers.isEmpty)
        bench.snapshot("key-refused")

        // Back clears the error with the step.
        await bench.click("Back")
        await bench.waitForLabel("Choose a provider")
        #expect(!bench.has(containing: "Couldn’t add the provider"))
    }

    // MARK: The models step

    @Test
    func aFailedListingStillAddsTheProviderAndTryAgainLoadsTheModels() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, models: Self.models)
        backend.fail("ModelProvidersService/DiscoverModels", code: "unavailable", "the provider timed out")
        let (bench, world) = await mount(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Groq")
        await bench.click(try #require(bench.control(containing: "Groq")))
        await bench.fill("API key", "gsk-test")
        await bench.click("Add Provider")
        await bench.waitForLabel("No models found.")
        #expect(bench.has(containing: "The provider was added, but listing its models failed"))
        #expect(bench.has(containing: "the provider timed out"))
        #expect(world.app.providers.providers.map(\.id) == ["provider-new"])
        #expect(!bench.isEnabled("Finish Setup"))
        bench.snapshot("no-models")

        // Still failing: the reason is replaced, the row stays.
        await bench.clickAboveMiddle("Try Again")
        await bench.waitForLabel(containing: "Listing models failed")
        #expect(bench.has("No models found."))

        var found = Psmith_V1_DiscoverModelsResponse()
        found.models = Self.models
        backend.stub("ModelProvidersService/DiscoverModels", found)
        await bench.clickAboveMiddle("Try Again")
        await bench.waitForLabel("llama-3.3-70b")
        #expect(!bench.has("No models found."))
        #expect(backend.count("ModelProvidersService/DiscoverModels") == 3)
        #expect(backend.count("ModelProvidersService/CreateUserModelProvider") == 1, "trying again doesn't add the provider twice")
    }

    @Test
    func aFailedEnableSaysWhyAndBackReturnsToTheKeyStep() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, models: Self.models)
        backend.fail("ModelProvidersService/EnableModels", code: "internal", "the catalog is locked")
        let (bench, world) = await mount(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Groq")
        await bench.click(try #require(bench.control(containing: "Groq")))
        await bench.fill("API key", "gsk-test")
        await bench.click("Add Provider")
        await bench.waitForLabel("Finish Setup")
        await bench.click("Finish Setup")
        await bench.waitForLabel(containing: "Couldn’t enable the models")
        #expect(bench.has(containing: "the catalog is locked"))
        #expect(world.app.providers.needsOnboarding || !world.app.providers.hasLoadedOnce, "nothing was enabled, so the gate stays")

        await bench.click("Back")
        await bench.waitForLabel("Add Provider")
        #expect(!bench.has(containing: "Couldn’t enable the models"))
        #expect(bench.field("Label")?.stringValue == "Groq", "the key step keeps what was typed")
    }

    @Test
    func aSpinnerStandsInUntilTheTemplatesArrive() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        // No templates from the server: the list never fills.
        let (bench, _) = await mount(backend)
        defer { bench.close() }
        #expect(bench.has("Welcome to Psmith"))
        #expect(bench.has("In progress"))
        #expect(!bench.has("Choose a provider"))
        #expect(backend.count("ModelProvidersService/ListProviderTemplates") == 1)
    }
}
