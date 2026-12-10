import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The Models pane on a fake server: the providers list, a provider's
/// three tabs, a model's page, and adding a provider or a model. Each
/// click's request is read off the server, and the screen is checked
/// against what the server then holds.
@Suite(.serialized)
@MainActor
struct ModelsPaneTests {
    static let width: CGFloat = 1052
    private static let anthropic = ModelsFixtures.anthropicID
    private static let local = ModelsFixtures.localID

    private func mount(_ server: ModelsFakeServer, browser: SettingsRecordingBrowser = SettingsRecordingBrowser(),
                       tab: SettingsProviderTab = .models, height: CGFloat = 720) async -> (Bench, BenchWorld) {
        let world = BenchWorld(backend: server.backend)
        world.navigator.settingsProviderTab = tab
        let bench = await world.mount(ModelsPane(model: world.app.providers).environment(\.openURL, browser.action),
                                      size: CGSize(width: Self.width, height: height))
        await bench.waitFor("the providers never loaded") { world.app.providers.hasLoadedOnce && !world.app.providers.isLoadingDetail }
        return (bench, world)
    }

    private func row(_ bench: Bench, _ name: String, sourceLocation: SourceLocation = #_sourceLocation) throws -> NSObject {
        try #require(bench.control(containing: "\(name), "), "no row for \(name): \(bench.labels())", sourceLocation: sourceLocation)
    }

    /// Opens a model's own page the way a person does: its row, then Edit Model.
    private func openModel(_ bench: Bench, _ name: String, id: String) async throws {
        await bench.click(try row(bench, name))
        await bench.click("Edit Model")
        await bench.waitForLabel("\(id) · on")
    }

    // MARK: Pure

    @Test
    func aProviderIsFailingOnlyAfterATestThatFailed() {
        func result(ok: Bool) -> ProviderTestStatus {
            .success(PsmithProviderTestResult(ok: ok, errorMessage: ok ? "" : "bad key", modelCount: 3, latencyMs: 10))
        }
        #expect(!ModelsPane.failing(nil))
        #expect(!ModelsPane.failing(.idle))
        #expect(!ModelsPane.failing(.testing))
        #expect(!ModelsPane.failing(result(ok: true)))
        #expect(ModelsPane.failing(result(ok: false)))
        #expect(ModelsPane.failing(.failure("unavailable")))
    }

    @Test
    func driversAndLogosAreNamedFromTheProviderType() {
        #expect(ModelsPane.driverLabel("anthropic") == "Anthropic")
        #expect(ModelsPane.driverLabel("google") == "Google")
        #expect(ModelsPane.driverLabel("openai-compatible") == "OpenAI-compatible")
        #expect(ModelsPane.driverLabel("harness") == "harness")
        let ref = Date(timeIntervalSince1970: 0)
        func provider(_ type: String, preset: String? = nil) -> PsmithUserModelProvider {
            PsmithUserModelProvider(id: "p", type: type, label: "P", createdAt: ref, updatedAt: ref, presetID: preset)
        }
        #expect(ModelsPane.logoSlug(provider("anthropic")) == "anthropic")
        #expect(ModelsPane.logoSlug(provider("openai-compatible", preset: "groq")) == "groq")
        #expect(ModelsPane.logoSlug(provider("openai-compatible", preset: "chatgpt")) == "openai")
        #expect(ModelsPane.logoSlug(provider("openai-compatible")) == nil)
        #expect(ModelsPane.logoSlug(provider("openai-compatible", preset: "qwen")) == "qwen-color")
        #expect(ModelsPane.logoSlug(provider("claude-code-subprocess")) == "anthropic")
        #expect(ModelsPane.logoSlug(provider("codex-app-server")) == "openai")
        let presetless = PsmithUserModelProvider(id: "p", type: "openai-compatible", label: "P", createdAt: ref, updatedAt: ref,
                                                 baseURL: "https://api.openai.com/v1")
        #expect(ModelsPane.logoSlug(presetless) == "openai", "an OpenAI saved without a preset id is known by its endpoint")
    }

    @Test
    func theSaveBarNamesEachCallSettingThatDiffers() {
        let base = PsmithCallSettings()
        #expect(CallSettingsDiff.changed(from: base, to: base).isEmpty)
        var all = PsmithCallSettings()
        all.temperature = 0.4
        all.topP = 0.9
        all.maxOutputTokens = 2_000
        all.topK = 40
        all.stopSequences = ["END"]
        all.thinking = PsmithThinkingSettings(effort: .high)
        all.explicitCache = true
        #expect(CallSettingsDiff.changed(from: base, to: all)
                == ["Temperature", "Top P", "Max output tokens", "Top K", "Stop sequences", "Thinking effort", "Long cache"])
        var one = PsmithCallSettings()
        one.topK = 40
        #expect(CallSettingsDiff.changed(from: all, to: one)
                == ["Temperature", "Top P", "Max output tokens", "Stop sequences", "Thinking effort", "Long cache"])
    }

    @Test
    func aSignInShowsOnlyWhereItWasStarted() {
        let url = URL(string: "http://127.0.0.1:1/authorize")!
        let adding = ProviderSignInDisplay(state: .waiting(authorizeURL: url), kind: .chatGPT)
        #expect(adding.state(for: .chatGPT, providerID: nil) == .waiting(authorizeURL: url))
        #expect(adding.state(for: .openRouter, providerID: nil) == .idle, "another tile's sign-in")
        #expect(adding.state(for: .chatGPT, providerID: "p-1") == .idle, "a provider's page is not the add page")
        let again = ProviderSignInDisplay(state: .failed("refused"), kind: .chatGPT, providerID: "p-1")
        #expect(again.state(for: .chatGPT, providerID: "p-1") == .failed("refused"))
        #expect(again.state(for: .chatGPT, providerID: nil) == .idle)

        #expect(PsmithProviderSignInKind.openRouter.serviceName == "OpenRouter")
        #expect(PsmithProviderSignInKind.chatGPT.serviceName == "ChatGPT")
        #expect(PsmithProviderSignInKind.openRouter.signInButtonTitle == "Connect with OpenRouter")
        #expect(PsmithProviderSignInKind.chatGPT.signInButtonTitle == "Continue with ChatGPT")
        #expect(PsmithProviderSignInKind.openRouter.signInNote.contains("Creates a key"))
        #expect(PsmithProviderSignInKind.chatGPT.signInNote.contains("never sees your password"))
    }

    // MARK: The table

    @Test
    func theTableListsWhatIsOnAndAllAddsWhatTheProviderOffers() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server)
        defer { bench.close() }
        await bench.waitForLabel("Anthropic · 2 of 5 models on")
        #expect(Bench.isSelected(bench.control("Anthropic")))
        #expect(bench.has("Claude Haiku 4.5, claude-haiku-4-5"))
        #expect(bench.has("Claude Opus 4.7, claude-opus-4-7"))
        // Context in K and M, whole dollars without cents, what it can do.
        for text in ["200K", "$0.25 / $1.25", "tools", "1M", "$15 / $75", "tiered", "think · see · tools"] {
            #expect(bench.has(text), "missing “\(text)”")
        }
        #expect(bench.modelsSwitches().count == 2)
        #expect(!bench.has(containing: "Claude Sonnet 4.5"), "a model that is off shows only under All")
        bench.snapshot("on")

        await bench.click("All 5")
        await bench.waitForLabel("Claude Sonnet 4.5, claude-sonnet-4-5")
        #expect(bench.modelsSwitches().count == 5)
        #expect(bench.modelsSwitches().map(MacE2E.value) == ["1", "1", "0", "0", "0"], "what is on comes first")
        for text in ["$3 / $15", "think · see", "900", "draw"] {
            #expect(bench.has(text), "missing “\(text)”")
        }
        bench.snapshot("all")

        await bench.fill("Filter models", "SONNET")
        await bench.waitFor("the filter didn't narrow the table") { bench.modelsSwitches().count == 1 }
        #expect(bench.has("Claude Sonnet 4.5, claude-sonnet-4-5"))
        await bench.fill("Filter models", "instant")
        await bench.waitForLabel("Claude Instant, claude-instant")
        await bench.fill("Filter models", "no such model")
        await bench.waitForLabel("No models match.")
        #expect(bench.modelsSwitches().isEmpty)
        await bench.fill("Filter models", "")
        await bench.waitFor("clearing the filter didn't bring the rows back") { bench.modelsSwitches().count == 5 }

        // Another provider: its own models, its driver in the subtitle.
        await bench.click("Local")
        await bench.waitForLabel("OpenAI-compatible · 1 model on")
        #expect(world.app.providers.selectedID == Self.local)
        #expect(bench.has("Llama Fine-tune, llama-fine"))
        #expect(bench.has("32K"))
        #expect(bench.has("—"), "no price to show")
        let asked = server.backend.requests("ModelProvidersService/DiscoverModels", as: Psmith_V1_DiscoverModelsRequest.self)
        #expect(asked.map(\.userModelProviderID) == [Self.anthropic, Self.local])
    }

    @Test
    func aProviderWithNothingOnPointsAtAllAndAFailedListingSaysSo() async throws {
        var state = ModelsFixtures.standard()
        state.on[Self.anthropic] = []
        let server = try ModelsFakeServer(state)
        defer { server.stop() }
        server.backend.fail("ModelProvidersService/DiscoverModels", code: "unavailable", "the provider did not answer")
        let (bench, _) = await mount(server)
        defer { bench.close() }
        await bench.waitForLabel("Anthropic · 0 models on")
        #expect(bench.has("No models on. Choose All to see what this provider offers."))
        #expect(!bench.has("Couldn't list this provider's models"), "the listing only matters under All")
        await bench.click("All")
        await bench.waitForLabel("Couldn't list this provider's models")
        #expect(bench.has(containing: "the provider did not answer"))
        bench.snapshot("listing-failed")
    }

    @Test
    func allSaysItIsListingWhileTheProviderIsAsked() async throws {
        var state = ModelsFixtures.standard()
        state.on[Self.anthropic] = []
        let server = try ModelsFakeServer(state)
        defer { server.stop() }
        let listed = state.listed[Self.anthropic] ?? []
        // The provider's answer is held until the test has looked.
        let answered = Locked(false)
        server.backend.on("ModelProvidersService/DiscoverModels") { (_: Psmith_V1_DiscoverModelsRequest) in
            let giveUp = Date().addingTimeInterval(20)
            while !answered.value && Date() < giveUp { Thread.sleep(forTimeInterval: 0.05) }
            var out = Psmith_V1_DiscoverModelsResponse()
            out.models = listed
            return out
        }
        let (bench, _) = await mount(server)
        defer {
            answered.value = true
            bench.close()
        }
        await bench.click("All")
        await bench.waitForLabel("Listing models…")
        answered.value = true
        await bench.waitForLabel("Claude Sonnet 4.5, claude-sonnet-4-5", timeout: 8)
        #expect(!bench.has("Listing models…"))
        #expect(bench.has("Anthropic · 0 of 5 models on"))
    }

    @Test
    func turningAModelOnAndOffTellsTheServer() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server)
        defer { bench.close() }
        await bench.click("All 5")
        await bench.waitForLabel("Claude Sonnet 4.5, claude-sonnet-4-5")
        let sonnet = try #require(bench.modelsSwitch(after: "Claude Sonnet 4.5,"))
        #expect(MacE2E.value(sonnet) == "0")
        await bench.click(sonnet)
        await bench.waitFor("the model never came on") { server.on(Self.anthropic).contains { $0.modelID == "claude-sonnet-4-5" } }
        let enable = try #require(server.backend.requests("ModelProvidersService/EnableModels", as: Psmith_V1_EnableModelsRequest.self).first)
        #expect(enable.userModelProviderID == Self.anthropic)
        #expect(enable.modelIds == ["claude-sonnet-4-5"])
        await bench.waitForLabel("Anthropic · 3 of 5 models on")
        #expect(bench.modelsSwitch(after: "Claude Sonnet 4.5,").flatMap(MacE2E.value) == "1")
        #expect(world.app.providers.enabledModels.map(\.modelID).contains("claude-sonnet-4-5"))

        let haiku = try #require(bench.modelsSwitch(after: "Claude Haiku 4.5,"))
        await bench.click(haiku)
        await bench.waitFor("the model never went off") { !server.on(Self.anthropic).contains { $0.modelID == "claude-haiku-4-5" } }
        let disable = try #require(server.backend.requests("ModelProvidersService/DisableModels", as: Psmith_V1_DisableModelsRequest.self).first)
        #expect(disable.modelIds == ["claude-haiku-4-5"])
        #expect(!disable.deleteManual)
        await bench.waitFor("the row's switch didn't follow") { bench.modelsSwitch(after: "Claude Haiku 4.5,").flatMap(MacE2E.value) == "0" }
        #expect(bench.has("Anthropic · 2 of 5 models on"))
    }

    /// A hand-added model keeps its row when it's turned off: no listing
    /// would offer it again.
    @Test
    func aHandAddedModelTurnedOffStaysUnderAll() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, _) = await mount(server)
        defer { bench.close() }
        await bench.click("Local")
        await bench.waitForLabel("OpenAI-compatible · 1 model on")
        #expect(bench.has("All"), "nothing listed and nothing off, so no count")
        await bench.click(try #require(bench.modelsSwitch(after: "Llama Fine-tune,")))
        await bench.waitForLabel("No models on. Choose All to see what this provider offers.")
        #expect(server.off(Self.local).map(\.modelID) == ["llama-fine"])
        await bench.click("All 1")
        await bench.waitForLabel("Llama Fine-tune, llama-fine")
        let kept = try #require(bench.modelsSwitch(after: "Llama Fine-tune,"))
        #expect(MacE2E.value(kept) == "0")
        #expect(bench.has("32K"), "it kept its metadata")

        await bench.click(kept)
        await bench.waitFor("it never came back on") { server.on(Self.local).map(\.modelID) == ["llama-fine"] }
        await bench.waitFor("its switch didn't follow") { bench.modelsSwitch(after: "Llama Fine-tune,").flatMap(MacE2E.value) == "1" }
        #expect(server.off(Self.local).isEmpty)
    }

    @Test
    func theStarMarksAFavoriteOnTheServerAndComesBackWhenRefused() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server)
        defer { bench.close() }
        await bench.waitForLabel("Claude Haiku 4.5, claude-haiku-4-5")
        func haiku() -> PsmithUserModel? { world.app.providers.enabledModels.first { $0.modelID == "claude-haiku-4-5" } }
        #expect(haiku()?.favorite == false)
        // Rows sort by name: Haiku's star is the first.
        await bench.click("Favorite", index: 0)
        await bench.waitFor("the star never reached the server") { server.backend.count("ModelProvidersService/ToggleUserModelFavorite") == 1 }
        let sent = try #require(server.backend.requests("ModelProvidersService/ToggleUserModelFavorite", as: Psmith_V1_ToggleUserModelFavoriteRequest.self).first)
        #expect(sent.modelID == "claude-haiku-4-5")
        #expect(sent.userModelProviderID == Self.anthropic)
        #expect(sent.favorite)
        #expect(haiku()?.favorite == true)

        server.backend.fail("ModelProvidersService/ToggleUserModelFavorite", code: "unavailable", "try again")
        await bench.click("Favorite", index: 0)
        await bench.waitFor("the refused change never came back") {
            server.backend.count("ModelProvidersService/ToggleUserModelFavorite") == 2 && haiku()?.favorite == true
        }
        #expect(world.app.providers.error?.contains("try again") == true)
    }

    @Test
    func aRowOpensToItsFactsATestAndItsPage() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server)
        defer { bench.close() }
        await bench.click(try row(bench, "Claude Opus 4.7"))
        await bench.waitForLabel("Edit Model")
        for text in ["Max output", "64K", "Cache read / write", "$1.50 / $18.75", "Knowledge", "Aug 2025", "Takes", "Text, Image, PDF"] {
            #expect(bench.has(text), "missing “\(text)”")
        }
        bench.snapshot("row-open")

        var ok = Psmith_V1_TestUserModelResponse()
        ok.ok = true
        ok.latencyMs = 420
        ok.outputTokens = 12
        server.backend.stub("ModelProvidersService/TestUserModel", ok)
        await bench.click("Test Model")
        await bench.waitForLabel("Answered in 420 ms · 12 tokens")
        let sent = try #require(server.backend.requests("ModelProvidersService/TestUserModel", as: Psmith_V1_TestUserModelRequest.self).first)
        #expect(sent.userModelProviderID == Self.anthropic)
        #expect(sent.modelID == "claude-opus-4-7")

        var refused = Psmith_V1_TestUserModelResponse()
        refused.errorMessage = "model overloaded"
        server.backend.stub("ModelProvidersService/TestUserModel", refused)
        await bench.click("Test Model")
        await bench.waitForLabel("model overloaded")
        server.backend.stub("ModelProvidersService/TestUserModel", Psmith_V1_TestUserModelResponse())
        await bench.click("Test Model")
        await bench.waitForLabel("Test failed")
        server.backend.fail("ModelProvidersService/TestUserModel", code: "unavailable", "psmithd is restarting")
        await bench.click("Test Model")
        await bench.waitForLabel(containing: "psmithd is restarting")

        // A second click folds the row; another row has less to say.
        await bench.click(try row(bench, "Claude Opus 4.7"))
        await bench.waitForNoLabel("Edit Model")
        await bench.click(try row(bench, "Claude Haiku 4.5"))
        await bench.waitForLabel("Edit Model")
        #expect(bench.has("8K"))
        #expect(bench.has("Text"))
        #expect(bench.labels().filter { $0 == "—" }.count == 2, "no cache prices and no cutoff: \(bench.labels())")

        await bench.click("Edit Model")
        await bench.waitForLabel("claude-haiku-4-5 · on")
        #expect(world.app.providers.detailMode == .editingModel("claude-haiku-4-5"))
        #expect(bench.field("Name")?.stringValue == "Claude Haiku 4.5")
        // The breadcrumb goes back to the provider.
        await bench.click("Anthropic", index: 1)
        await bench.waitForLabel("Anthropic · 2 of 5 models on")
        #expect(world.app.providers.detailMode == .viewing)
    }

    // MARK: The provider test

    @Test
    func theTestChipReportsWhatTheProviderAnsweredAndConnectionExplainsAFailure() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server)
        defer { bench.close() }
        var ok = Psmith_V1_TestUserModelProviderResponse()
        ok.ok = true
        ok.modelCount = 5
        ok.latencyMs = 80
        server.backend.stub("ModelProvidersService/TestUserModelProvider", ok)
        await bench.click("Test")
        await bench.waitForLabel("5 models · 80 ms")
        let sent = try #require(server.backend.requests("ModelProvidersService/TestUserModelProvider", as: Psmith_V1_TestUserModelProviderRequest.self).first)
        #expect(sent.userModelProviderID == Self.anthropic)

        // Only the first line of an error fits the header, cut at 40.
        var bad = Psmith_V1_TestUserModelProviderResponse()
        bad.errorMessage = "401 from the provider: this key was revoked last Tuesday\nrequest id 123"
        server.backend.stub("ModelProvidersService/TestUserModelProvider", bad)
        await bench.click("5 models · 80 ms")
        await bench.waitForLabel("401 from the provider: this key was rev…")
        #expect(ModelsPane.failing(world.app.providers.providerTestStatus[Self.anthropic]))

        await bench.click("Connection")
        await bench.waitForLabel(containing: "The last test failed: 401 from the provider")
        #expect(bench.has("The key may have been revoked. Paste a new one and test again."))
        bench.snapshot("connection-test-failed")

        server.backend.stub("ModelProvidersService/TestUserModelProvider", Psmith_V1_TestUserModelProviderResponse())
        await bench.click("401 from the provider: this key was rev…")
        await bench.waitForLabel("Failed")

        server.backend.fail("ModelProvidersService/TestUserModelProvider", code: "unavailable", "psmithd is restarting")
        await bench.click("Failed")
        await bench.waitForLabel(containing: "The last test failed:")
        #expect(bench.has(containing: "psmithd is restarting"))
        #expect(server.backend.count("ModelProvidersService/TestUserModelProvider") == 4)
    }

    // MARK: Connection

    @Test
    func connectionSavesWhatChangedAndDiscardPutsItBack() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server)
        defer { bench.close() }
        await bench.click("Local")
        await bench.waitForLabel("OpenAI-compatible · 1 model on")
        await bench.click("Connection")
        await bench.waitFor("the form never filled in") { bench.field("Base URL")?.stringValue == "http://localhost:11434/v1" }
        #expect(bench.field("Name")?.stringValue == "Local")
        #expect(bench.has("Saved"), "the key is never sent back, only that there is one")
        #expect(!bench.has("Save"))

        await bench.fill("Name", "Workshop")
        await bench.waitForLabel("Name changed")
        await bench.click("Discard")
        await bench.waitForNoLabel("Name changed")
        #expect(bench.field("Name")?.stringValue == "Local")
        #expect(server.backend.count("ModelProvidersService/UpdateUserModelProvider") == 0)

        await bench.fill("Name", " Workshop ")
        await bench.fill("Secret", "sk-new")
        await bench.fill("Base URL", "http://workshop.test:8000/v1")
        await bench.waitForLabel("Name and 2 more changed")
        bench.snapshot("connection-unsaved")
        await bench.click("Save")
        await bench.waitFor("the save never reached the server") { server.backend.count("ModelProvidersService/UpdateUserModelProvider") == 1 }
        let sent = try #require(server.backend.requests("ModelProvidersService/UpdateUserModelProvider", as: Psmith_V1_UpdateUserModelProviderRequest.self).first)
        #expect(sent.id == Self.local)
        #expect(sent.label == "Workshop")
        let config = try #require(try JSONSerialization.jsonObject(with: sent.config) as? [String: String])
        #expect(config == ["api_key": "sk-new", "base_url": "http://workshop.test:8000/v1"])
        await bench.waitForNoLabel("Save")
        #expect(bench.field("Secret")?.stringValue == "", "the typed key is not kept once saved")
        #expect(Bench.isSelected(bench.control("Workshop")), "the list didn't take the new name")
        #expect(world.app.providers.providers.map(\.label) == ["Anthropic", "Workshop"])

        // A name alone sends no key and no address.
        await bench.fill("Name", "Shed")
        await bench.click("Save")
        await bench.waitFor("the rename never reached the server") { server.backend.count("ModelProvidersService/UpdateUserModelProvider") == 2 }
        let rename = try #require(server.backend.requests("ModelProvidersService/UpdateUserModelProvider", as: Psmith_V1_UpdateUserModelProviderRequest.self).last)
        #expect((try JSONSerialization.jsonObject(with: rename.config) as? [String: String]) == [:])

        server.backend.fail("ModelProvidersService/UpdateUserModelProvider", code: "invalid_argument", "that name is taken")
        await bench.fill("Name", "Anthropic")
        await bench.click("Save")
        await bench.waitForLabel("Couldn't save")
        #expect(bench.has(containing: "that name is taken"))
        #expect(bench.has("Name changed"), "a refused save keeps the draft")
    }

    @Test
    func anAnthropicProviderHasNoAddressToEdit() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, _) = await mount(server, tab: .connection)
        defer { bench.close() }
        await bench.waitForLabel("Delete provider")
        #expect(bench.field("Name")?.stringValue == "Anthropic")
        #expect(bench.field("Base URL") == nil)
        #expect(!bench.has("Model catalog"))
        await bench.fill("Secret", "sk-ant-new")
        await bench.waitForLabel("API key changed")
        await bench.click("Save")
        await bench.waitFor("the key never reached the server") { server.backend.count("ModelProvidersService/UpdateUserModelProvider") == 1 }
        let sent = try #require(server.backend.requests("ModelProvidersService/UpdateUserModelProvider", as: Psmith_V1_UpdateUserModelProviderRequest.self).first)
        #expect((try JSONSerialization.jsonObject(with: sent.config) as? [String: String]) == ["api_key": "sk-ant-new"])
        #expect(sent.label == "Anthropic")
    }

    @Test
    func deleteProviderAsksInItsRowAndTheLastOneLeavesAnEmptyPane() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server, tab: .connection)
        defer { bench.close() }
        await bench.click("Delete…")
        await bench.waitForLabel("Delete Anthropic?")
        #expect(bench.has("Its 2 enabled models go too. Past messages keep their text."))
        bench.snapshot("confirm-delete")
        await bench.click("Cancel")
        await bench.waitForNoLabel("Delete Anthropic?")
        #expect(server.backend.count("ModelProvidersService/DeleteUserModelProvider") == 0)

        await bench.click("Delete…")
        await bench.click("Delete Provider")
        await bench.waitFor("the provider is still on the server") { server.providers.map(\.id) == [Self.local] }
        let sent = try #require(server.backend.requests("ModelProvidersService/DeleteUserModelProvider", as: Psmith_V1_DeleteUserModelProviderRequest.self).first)
        #expect(sent.id == Self.anthropic)
        // The next provider takes the page.
        await bench.waitForLabel("OpenAI-compatible · 1 model on")
        #expect(world.app.providers.selectedID == Self.local)
        #expect(bench.control("Anthropic") == nil)

        await bench.click("Delete…")
        await bench.waitForLabel("Delete Local?")
        #expect(bench.has("Its 1 enabled model go too. Past messages keep their text."))
        await bench.click("Delete Provider")
        await bench.waitForLabel("No providers yet")
        #expect(bench.has("Add one from the list to start choosing models."))
        #expect(world.app.providers.providers.isEmpty)
    }

    // MARK: Defaults

    @Test
    func providerDefaultsSaveAndARefusedSaveKeepsTheDraft() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server, tab: .defaults, height: 900)
        defer { bench.close() }
        await bench.waitForLabel("Long cache")
        #expect(!bench.has("Save"))
        await bench.click("Long cache")
        await bench.waitForLabel("Long cache changed")
        await bench.click("Discard")
        await bench.waitForNoLabel("Long cache changed")
        #expect(bench.value("Long cache") == "0")

        await bench.click("Long cache")
        await bench.click("High")
        await bench.waitForLabel("Thinking effort and 1 more changed")
        await bench.click("Save")
        await bench.waitFor("the defaults never reached the server") { server.backend.count("ModelProvidersService/UpdateUserModelProvider") == 1 }
        let sent = try #require(server.backend.requests("ModelProvidersService/UpdateUserModelProvider", as: Psmith_V1_UpdateUserModelProviderRequest.self).first)
        #expect(sent.id == Self.anthropic)
        #expect(!sent.hasLabel && !sent.hasConfig, "a defaults save must not touch the connection")
        #expect(sent.defaultSettings.hasExplicitCache && sent.defaultSettings.explicitCache)
        #expect(sent.defaultSettings.hasThinking)
        await bench.waitForNoLabel("Save")
        #expect(world.app.providers.providers.first?.defaultSettings?.explicitCache == true)

        server.backend.fail("ModelProvidersService/UpdateUserModelProvider", code: "internal", "disk full")
        await bench.click("Long cache")
        await bench.waitForLabel("Long cache changed")
        await bench.click("Save")
        await bench.waitForLabel("Couldn't save")
        #expect(bench.has(containing: "disk full"))
        #expect(bench.has("Long cache changed"))
    }

    // MARK: A model's page

    @Test
    func aModelsPageSavesWhatChangedAndDiscardPutsItBack() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server, height: 1700)
        defer { bench.close() }
        try await openModel(bench, "Claude Opus 4.7", id: "claude-opus-4-7")
        #expect(bench.field("Context window")?.stringValue == Int32(1_000_000).formatted())
        #expect(bench.field("Input")?.stringValue == "$15.00")
        #expect(bench.field("Cache write")?.stringValue == "$18.75")
        #expect(bench.field("Knowledge cutoff")?.stringValue == "2025-08-01")
        #expect(bench.value("Thinking") == "1")
        #expect(bench.value("Makes images") == "0")
        #expect(bench.value("PDF") == "1")
        #expect(bench.value("Audio") == "0")
        #expect(!bench.has("Added by hand"), "a catalog model is turned off, not deleted")
        #expect(!bench.has("Save"))

        await bench.fill("Name", "Opus")
        await bench.waitForLabel("Name changed")
        await bench.click("Discard")
        await bench.waitForNoLabel("Name changed")
        #expect(bench.field("Name")?.stringValue == "Claude Opus 4.7")

        await bench.fill("Name", "Opus")
        await bench.fill("Context window", "500,000")
        await bench.fill("Max output", "")
        await bench.fill("Input", "$10.00")
        await bench.click("Makes images")
        await bench.click("Thinking")
        await bench.click("Audio")
        await bench.click("PDF")
        await bench.waitForLabel("Name and 5 more changed")
        await bench.click("Save")
        await bench.waitFor("the save never reached the server") { server.backend.count("ModelProvidersService/UpdateUserModel") == 1 }
        let sent = try #require(server.backend.requests("ModelProvidersService/UpdateUserModel", as: Psmith_V1_UpdateUserModelRequest.self).first)
        #expect(sent.userModelProviderID == Self.anthropic)
        #expect(sent.modelID == "claude-opus-4-7")
        #expect(sent.displayName == "Opus")
        #expect(sent.contextWindow == 500_000)
        #expect(sent.clearMaxOutputTokens_p && !sent.hasMaxOutputTokens)
        #expect(sent.pricing.inputPerMillionTokens == 10)
        #expect(sent.pricing.outputPerMillionTokens == 75)
        #expect(sent.pricing.tiers.count == 1, "the price tiers must ride along or the server drops them")
        #expect(sent.capabilities.generatesImages && !sent.capabilities.thinking && sent.capabilities.vision)
        #expect(sent.updateModalities)
        #expect(sent.modalities == ["audio", "image", "text"])
        #expect(sent.knowledgeCutoff == "2025-08-01" && !sent.clearKnowledgeCutoff_p)
        #expect(!sent.hasCostWarningUsd && !sent.clearCostWarningUsd_p, "the cost warning has its own save")
        await bench.waitForNoLabel("Save")
        await bench.waitForLabel("Opus")
        #expect(world.app.providers.enabledModels.first { $0.modelID == "claude-opus-4-7" }?.displayName == "Opus")

        // Clear empties the cutoff, and saving clears it on the server.
        await bench.click("Clear")
        await bench.waitForLabel("Knowledge cutoff changed")
        #expect(!bench.has("Clear"))
        await bench.click("Save")
        await bench.waitFor("the cleared cutoff never reached the server") { server.backend.count("ModelProvidersService/UpdateUserModel") == 2 }
        let cleared = try #require(server.backend.requests("ModelProvidersService/UpdateUserModel", as: Psmith_V1_UpdateUserModelRequest.self).last)
        #expect(cleared.clearKnowledgeCutoff_p && !cleared.hasKnowledgeCutoff)

        server.backend.fail("ModelProvidersService/UpdateUserModel", code: "invalid_argument", "a name is required")
        await bench.fill("Name", "")
        await bench.click("Save")
        await bench.waitForLabel("Couldn't save")
        #expect(bench.has(containing: "a name is required"))
        #expect(bench.has("Name changed"))
    }

    @Test
    func aModelsOwnCostWarningIsSavedByItselfAndUseGlobalClearsIt() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server, height: 1700)
        defer { bench.close() }
        try await openModel(bench, "Claude Opus 4.7", id: "claude-opus-4-7")
        await bench.click("Custom")
        await bench.fill("Amount", "2")
        await bench.waitForLabel("Cost warning changed")
        await bench.click("Save")
        await bench.waitFor("the level never reached the server") { server.backend.count("ModelProvidersService/UpdateUserModel") == 1 }
        let sent = try #require(server.backend.requests("ModelProvidersService/UpdateUserModel", as: Psmith_V1_UpdateUserModelRequest.self).first)
        #expect(sent.hasCostWarningUsd && sent.costWarningUsd == 2)
        #expect(!sent.hasDisplayName && !sent.hasPricing, "saving the level alone must not rewrite the model")
        await bench.waitForNoLabel("Save")
        #expect(world.app.providers.enabledModels.first { $0.modelID == "claude-opus-4-7" }?.costWarningUSD == 2)

        await bench.click("Use global")
        await bench.waitForLabel("Cost warning changed")
        await bench.click("Save")
        await bench.waitFor("clearing the level never reached the server") { server.backend.count("ModelProvidersService/UpdateUserModel") == 2 }
        let cleared = try #require(server.backend.requests("ModelProvidersService/UpdateUserModel", as: Psmith_V1_UpdateUserModelRequest.self).last)
        #expect(cleared.clearCostWarningUsd_p && !cleared.hasCostWarningUsd)

        // The link to the global level leaves for General.
        await bench.click("General")
        #expect(world.navigator.settingsCategory == .general)
    }

    @Test
    func refreshProbeAndTestReportUnderTheirControls() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server, height: 1700)
        defer { bench.close() }
        try await openModel(bench, "Claude Opus 4.7", id: "claude-opus-4-7")
        #expect(!bench.has(containing: "Answered in"), "a result showed before any test")

        var current = Psmith_V1_RefreshUserModelMetadataResponse()
        current.userModel = server.on(Self.anthropic)[0]
        server.backend.stub("ModelProvidersService/RefreshUserModelMetadata", current)
        await bench.click("Refresh from catalog")
        await bench.waitForLabel("Already current.")
        var fresh = current
        fresh.refreshed = true
        fresh.userModel.contextWindow = 2_000_000
        server.backend.stub("ModelProvidersService/RefreshUserModelMetadata", fresh)
        await bench.click("Refresh from catalog")
        await bench.waitForLabel("Updated.")
        await bench.waitFor("the page didn't take the refreshed numbers") { bench.field("Context window")?.stringValue == Int32(2_000_000).formatted() }
        #expect(!bench.has("Save"), "a refresh is not an unsaved edit")
        server.backend.fail("ModelProvidersService/RefreshUserModelMetadata", code: "unavailable", "models.dev is down")
        await bench.click("Refresh from catalog")
        await bench.waitForLabel(containing: "models.dev is down")

        var probe = Psmith_V1_ProbeUserModelResponse()
        server.backend.stub("ModelProvidersService/ProbeUserModel", probe)
        await bench.click("Probe")
        await bench.waitForLabel("Nothing new")
        let asked = try #require(server.backend.requests("ModelProvidersService/ProbeUserModel", as: Psmith_V1_ProbeUserModelRequest.self).first)
        #expect(asked.apply, "the page's probe turns on what it finds")
        #expect(asked.modelID == "claude-opus-4-7")
        server.backend.fail("ModelProvidersService/ProbeUserModel", code: "unavailable", "the model timed out")
        await bench.click("Probe")
        await bench.waitForLabel(containing: "the model timed out")

        var ok = Psmith_V1_TestUserModelResponse()
        ok.ok = true
        ok.latencyMs = 300
        ok.outputTokens = 4
        server.backend.stub("ModelProvidersService/TestUserModel", ok)
        await bench.click("Test Model")
        await bench.waitForLabel("Answered in 300 ms · 4 tokens")
        bench.snapshot("model-page-tested")

        // The head's switch turns the model off and goes back to the list.
        await bench.click(try #require(bench.modelsSwitches().first))
        await bench.waitFor("the model is still on") { !server.on(Self.anthropic).contains { $0.modelID == "claude-opus-4-7" } }
        await bench.waitForLabel("Anthropic · 1 of 5 models on")
        #expect(world.app.providers.detailMode == .viewing)
    }

    @Test
    func aHandAddedModelIsDeletedFromItsPageAfterAsking() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server, height: 2000)
        defer { bench.close() }
        await bench.click("Local")
        await bench.waitForLabel("OpenAI-compatible · 1 model on")
        try await openModel(bench, "Llama Fine-tune", id: "llama-fine")
        #expect(bench.has("Added by hand"))
        await bench.click("Delete…")
        await bench.waitForLabel("Delete Llama Fine-tune?")
        await bench.click("Cancel")
        await bench.waitForNoLabel("Delete Llama Fine-tune?")
        #expect(server.backend.count("ModelProvidersService/DisableModels") == 0)

        await bench.click("Delete…")
        await bench.click("Delete Model")
        await bench.waitFor("the model is still on the server") { server.on(Self.local).isEmpty }
        let sent = try #require(server.backend.requests("ModelProvidersService/DisableModels", as: Psmith_V1_DisableModelsRequest.self).first)
        #expect(sent.deleteManual, "delete must not leave the row behind as turned off")
        #expect(sent.modelIds == ["llama-fine"])
        #expect(server.off(Self.local).isEmpty)
        await bench.waitForLabel("OpenAI-compatible · 0 models on")
        #expect(world.app.providers.detailMode == .viewing)
        #expect(world.app.providers.disabledModels.isEmpty)
    }

    // MARK: Adding a model

    @Test
    func addingAModelByHandSendsWhatWasTyped() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server, height: 1100)
        defer { bench.close() }
        await bench.click("Local")
        await bench.waitForLabel("OpenAI-compatible · 1 model on")
        await bench.click("Add Custom Model…")
        await bench.waitForLabel("For a private fine-tune, or a model Local doesn't list.")
        #expect(!bench.isEnabled("Add Model"))
        #expect(!bench.has("Cost warning"), "a model has no level of its own before it exists")
        #expect(!bench.has("Probe"))
        await bench.fill("Name", "My Tune")
        #expect(!bench.isEnabled("Add Model"), "still needs an id")
        await bench.fill("Model ID", " my-tune ")
        #expect(bench.isEnabled("Add Model"))
        await bench.fill("Context window", "64,000")
        await bench.fill("Max output", "4096")
        await bench.fill("Knowledge cutoff", "2025-01-15")
        await bench.fill("Input", "2.50")
        await bench.fill("Output", "$10")
        await bench.click("Vision")
        await bench.click("Image")

        server.backend.fail("ModelProvidersService/AddManualModel", code: "already_exists", "my-tune is already there")
        await bench.click("Add Model")
        await bench.waitForLabel("Couldn't add the model")
        #expect(bench.has(containing: "my-tune is already there"))
        #expect(bench.field("Name")?.stringValue == "My Tune", "a refused add keeps the form")

        // Back to the fake's own handler.
        server.backend.clear("ModelProvidersService/AddManualModel")
        var made = Psmith_V1_AddManualModelResponse()
        made.userModel = ModelsFixtures.model(Self.local, "my-tune", "My Tune", context: 64_000, manual: true)
        server.backend.stub("ModelProvidersService/AddManualModel", made)
        await bench.click("Add Model")
        await bench.waitForLabel("my-tune · on")
        let sent = try #require(server.backend.requests("ModelProvidersService/AddManualModel", as: Psmith_V1_AddManualModelRequest.self).last)
        #expect(sent.userModelProviderID == Self.local)
        #expect(sent.modelID == "my-tune")
        #expect(sent.displayName == "My Tune")
        #expect(sent.contextWindow == 64_000)
        #expect(sent.maxOutputTokens == 4_096)
        #expect(sent.knowledgeCutoff == "2025-01-15")
        #expect(sent.pricing.inputPerMillionTokens == 2.5 && sent.pricing.outputPerMillionTokens == 10)
        #expect(!sent.pricing.hasCacheReadPerMillionTokens)
        #expect(sent.modalities == ["image", "text"])
        #expect(sent.capabilities.vision && sent.capabilities.streaming && !sent.capabilities.toolUse)
        #expect(world.app.providers.detailMode == .editingModel("my-tune"))
        #expect(bench.has("Added by hand"))
    }

    @Test
    func cancelLeavesTheAddModelPageWithoutAsking() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server, height: 1100)
        defer { bench.close() }
        await bench.click("Add Custom Model…")
        await bench.waitForLabel("Add a model")
        await bench.fill("Name", "Half typed")
        await bench.click("Cancel")
        await bench.waitForLabel("Anthropic · 2 of 5 models on")
        #expect(world.app.providers.detailMode == .viewing)
        #expect(server.backend.count("ModelProvidersService/AddManualModel") == 0)
    }

    // MARK: Adding a provider

    @Test
    func addingACustomProviderSendsItsDriverAndKey() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server)
        defer { bench.close() }
        await bench.click("Add provider…")
        await bench.waitForLabel("Add a provider")
        #expect(world.app.providers.detailMode == .adding)
        #expect(bench.field("Name")?.stringValue == "Custom provider")
        #expect(!bench.isEnabled("Add Provider"), "an OpenAI-compatible server needs its address")
        #expect(!Bench.isEnabled(bench.control("Anthropic, Added")), "a service that is already here can't be added twice")

        // The driver's Anthropic segment follows the list's row of that name.
        await bench.click("Anthropic", index: 1)
        await bench.waitFor("the address row is still there") { bench.field("Base URL") == nil }
        #expect(bench.isEnabled("Add Provider"), "a custom server may need no key")
        await bench.fill("Name", " Mine ")
        await bench.fill("API key", "sk-1")

        server.backend.clear("ModelProvidersService/CreateUserModelProvider")
        server.backend.fail("ModelProvidersService/CreateUserModelProvider", code: "invalid_argument", "that key was refused")
        await bench.click("Add Provider")
        await bench.waitForLabel("Couldn't add the provider")
        #expect(bench.has(containing: "that key was refused"))
        #expect(server.providers.count == 2)

        var made = Psmith_V1_CreateUserModelProviderResponse()
        made.provider = ModelsFixtures.provider("p-mine", "anthropic", "Mine")
        server.edit { $0.providers.append(made.provider) }
        server.backend.stub("ModelProvidersService/CreateUserModelProvider", made)
        await bench.click("Add Provider")
        await bench.waitFor("the new provider never took the page") { bench.has("Anthropic · 0 models on") && bench.control("Mine") != nil }
        let sent = try #require(server.backend.requests("ModelProvidersService/CreateUserModelProvider", as: Psmith_V1_CreateUserModelProviderRequest.self).last)
        #expect(sent.type == "anthropic")
        #expect(sent.label == "Mine")
        #expect((try JSONSerialization.jsonObject(with: sent.config) as? [String: String]) == ["api_key": "sk-1"])
        #expect(world.app.providers.selectedID == "p-mine")
        #expect(Bench.isSelected(bench.control("Mine")))
    }

    @Test
    func aServiceTileFillsInItsAddressAndNeedsAKey() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let (bench, world) = await mount(server)
        defer { bench.close() }
        await bench.click("Add provider…")
        await bench.click("OpenAI")
        await bench.waitFor("the tile didn't fill the form") { bench.field("Name")?.stringValue == "OpenAI" }
        #expect(bench.field("Base URL")?.stringValue == "https://api.openai.com/v1")
        #expect(bench.has("Usually in OPENAI_API_KEY."))
        #expect(bench.has("OpenAI-compatible. Pricing and limits come from models.dev."))
        #expect(!bench.has("Driver"), "a service knows its driver")
        #expect(!bench.isEnabled("Add Provider"), "a service needs its key")
        await bench.fill("API key", "sk-openai")
        #expect(bench.isEnabled("Add Provider"))
        await bench.click("Add Provider")
        await bench.waitFor("the provider never reached the server") { server.providers.count == 3 }
        let sent = try #require(server.backend.requests("ModelProvidersService/CreateUserModelProvider", as: Psmith_V1_CreateUserModelProviderRequest.self).first)
        #expect(sent.type == "openai-compatible")
        #expect(sent.label == "OpenAI")
        #expect((try JSONSerialization.jsonObject(with: sent.config) as? [String: String])
                == ["api_key": "sk-openai", "base_url": "https://api.openai.com/v1", "catalog_provider_id": "openai", "preset_id": "openai"])
        await bench.waitForLabel("OpenAI-compatible · 0 models on")
        #expect(world.app.providers.detailMode == .viewing)

        // Custom again, then Cancel: back to the provider that was showing.
        await bench.click("Add provider…")
        await bench.waitForLabel("Add a provider")
        #expect(!Bench.isEnabled(bench.control("OpenAI, Added")))
        await bench.click("Cancel")
        await bench.waitForLabel("OpenAI-compatible · 0 models on")
    }

    // MARK: Signing in

    /// Answers StartProviderSignIn with an address nothing listens on. The
    /// pane hands it to `openURL`, which the test's browser only records.
    private static func serveStart(_ backend: FakeBackend, flow: String = "flow-1") -> URL {
        let authorize = URL(string: "http://127.0.0.1:1/authorize?flow=\(flow)")!
        var out = Psmith_V1_StartProviderSignInResponse()
        out.flowID = flow
        out.authorizeURL = authorize.absoluteString
        backend.stub("ModelProvidersService/StartProviderSignIn", out)
        return authorize
    }

    /// What the browser does when the service sends the user back: one GET
    /// to the app's own loopback listener.
    private func comeBack(_ backend: FakeBackend, query: String) async throws {
        let start = try #require(backend.requests("ModelProvidersService/StartProviderSignIn", as: Psmith_V1_StartProviderSignInRequest.self).last)
        let url = try #require(URL(string: start.redirectUri + "?" + query))
        try #require(["127.0.0.1", "localhost"].contains(url.host ?? ""), "the redirect must stay on this machine: \(url)")
        let session = URLSession(configuration: .ephemeral)
        defer { session.finishTasksAndInvalidate() }
        _ = try await session.data(from: url)
    }

    @Test
    func connectWithOpenRouterWaitsForTheBrowserThenAddsTheProvider() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let browser = SettingsRecordingBrowser()
        let (bench, world) = await mount(server, browser: browser)
        defer {
            world.app.providers.providerSignIn.cancel()
            bench.close()
        }
        await bench.click("Add provider…")
        await bench.click("OpenRouter, Sign in")
        await bench.waitForLabel("Connect with OpenRouter")
        #expect(bench.has("Creates a key in your OpenRouter account and saves it here."))
        #expect(bench.has("or paste a key"))
        #expect(bench.field("API key") != nil, "OpenRouter keeps its key form under the sign-in")
        #expect(bench.field("Name")?.stringValue == "OpenRouter")

        let authorize = Self.serveStart(server.backend)
        let made = ModelsFixtures.provider("p-openrouter", "openai-compatible", "OpenRouter", config: ["preset_id": "openrouter"])
        server.backend.on("ModelProvidersService/CompleteProviderSignIn") { [server] (_: Psmith_V1_CompleteProviderSignInRequest) in
            server.edit { $0.providers.append(made) }
            var out = Psmith_V1_CompleteProviderSignInResponse()
            out.provider = made
            return out
        }
        await bench.click("Connect with OpenRouter")
        await bench.waitForLabel("Waiting for OpenRouter in your browser…")
        #expect(browser.opened == [authorize])
        #expect(!bench.has("Connect with OpenRouter"), "the waiting row takes the button's place")
        let start = try #require(server.backend.requests("ModelProvidersService/StartProviderSignIn", as: Psmith_V1_StartProviderSignInRequest.self).first)
        #expect(start.kind == "openrouter")
        #expect(!start.hasProviderID)
        #expect(start.redirectUri.hasPrefix("http://localhost:"))
        bench.snapshot("openrouter-waiting")

        await bench.click("Open it again")
        #expect(browser.opened == [authorize, authorize])

        try await comeBack(server.backend, query: "code=abc123")
        await bench.waitForLabel("OpenAI-compatible · 0 models on")
        let done = try #require(server.backend.requests("ModelProvidersService/CompleteProviderSignIn", as: Psmith_V1_CompleteProviderSignInRequest.self).first)
        #expect(done.flowID == "flow-1")
        #expect(done.callback.hasPrefix(start.redirectUri) && done.callback.hasSuffix("?code=abc123"))
        #expect(world.app.providers.selectedID == "p-openrouter")
        #expect(world.app.providers.providerSignIn.state == .idle)
        #expect(Bench.isSelected(bench.control("OpenRouter")))
    }

    @Test
    func cancellingASignInPutsTheButtonBackAndARefusalIsShownInItsWords() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let browser = SettingsRecordingBrowser()
        let (bench, world) = await mount(server, browser: browser)
        defer {
            world.app.providers.providerSignIn.cancel()
            bench.close()
        }
        let coordinator = world.app.providers.providerSignIn
        await bench.click("Add provider…")
        await bench.click("OpenRouter, Sign in")
        _ = Self.serveStart(server.backend)
        await bench.click("Connect with OpenRouter")
        await bench.waitForLabel("Waiting for OpenRouter in your browser…")
        // The waiting row's Cancel comes before the form's.
        await bench.click("Cancel", index: 0)
        await bench.waitForLabel("Connect with OpenRouter")
        #expect(coordinator.state == .idle)
        #expect(world.app.providers.detailMode == .adding, "cancelling the sign-in is not cancelling the page")
        #expect(server.backend.count("ModelProvidersService/CompleteProviderSignIn") == 0)

        // The user said no at OpenRouter: the server words the refusal.
        server.backend.fail("ModelProvidersService/CompleteProviderSignIn", code: "permission_denied", "OpenRouter says the sign-in was denied.")
        await bench.click("Connect with OpenRouter")
        await bench.waitForLabel("Waiting for OpenRouter in your browser…")
        try await comeBack(server.backend, query: "error=access_denied")
        await bench.waitForLabel("OpenRouter says the sign-in was denied.")
        #expect(bench.has("Connect with OpenRouter"), "the button is back under the failure, to try again")
        #expect(coordinator.state == .failed("OpenRouter says the sign-in was denied."))
        bench.snapshot("openrouter-refused")

        // Another tile clears a failure that has nowhere else to land.
        await bench.click("Custom")
        await bench.waitFor("the failure outlived its tile") { coordinator.state == .idle }
        #expect(!bench.has("OpenRouter says the sign-in was denied."))

        // The server can refuse to start one at all.
        await bench.click("OpenRouter, Sign in")
        server.backend.fail("ModelProvidersService/StartProviderSignIn", code: "failed_precondition", "Sign-in with OpenRouter is turned off on this server.")
        await bench.click("Connect with OpenRouter")
        await bench.waitForLabel("Sign-in with OpenRouter is turned off on this server.")
        #expect(browser.opened.count == 2, "a refused start opens nothing")
    }

    @Test
    func chatGPTIsAddedBySignInAloneAndItsLimitsAreSpelledOut() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let browser = SettingsRecordingBrowser()
        let (bench, world) = await mount(server, browser: browser)
        defer {
            world.app.providers.providerSignIn.cancel()
            bench.close()
        }
        await bench.click("Add provider…")
        await bench.click("ChatGPT, Sign in")
        await bench.waitForLabel("Continue with ChatGPT")
        #expect(bench.has("Use the usage in your ChatGPT Plus or Pro plan. There is no API key."))
        #expect(bench.has("What plan usage can't do"))
        #expect(bench.field("API key") == nil, "a plan has no key to paste")
        #expect(!bench.has("Add Provider"))
        #expect(!bench.has("or paste a key"))

        await bench.click("Manage usage at chatgpt.com/settings/usage")
        #expect(browser.opened == [ProviderSignInLinks.chatGPTUsage])

        let authorize = Self.serveStart(server.backend, flow: "flow-gpt")
        await bench.click("Continue with ChatGPT")
        await bench.waitForLabel("Waiting for ChatGPT in your browser…")
        #expect(browser.opened.last == authorize)
        let start = try #require(server.backend.requests("ModelProvidersService/StartProviderSignIn", as: Psmith_V1_StartProviderSignInRequest.self).first)
        #expect(start.kind == "chatgpt")
        #expect(start.redirectUri.hasPrefix("http://127.0.0.1:"), "ChatGPT takes only the literal loopback address")

        // Leaving the page ends a sign-in that has nowhere to land.
        await bench.click("Cancel", index: 1)
        await bench.waitForLabel("Anthropic · 2 of 5 models on")
        #expect(world.app.providers.providerSignIn.state == .idle)
    }

    private static func planState(needsSignIn: Bool) -> ModelsFakeServer.State {
        var s = ModelsFixtures.standard()
        let plan = ModelsFixtures.provider("p-chatgpt", "openai-compatible", "ChatGPT",
                                           config: ["base_url": "https://api.openai.com/v1", "preset_id": "chatgpt"],
                                           signIn: ("chatgpt", "pat@example.com", needsSignIn))
        s.providers = [plan] + s.providers
        s.on["p-chatgpt"] = [ModelsFixtures.model("p-chatgpt", "gpt-5", "GPT-5", context: 400_000)]
        s.listed["p-chatgpt"] = [ModelsFixtures.listed("gpt-5", "GPT-5", context: 400_000)]
        return s
    }

    @Test
    func aChatGPTPlanProviderShowsItsSignInAndDisconnectAsksFirst() async throws {
        let server = try ModelsFakeServer(Self.planState(needsSignIn: false))
        defer { server.stop() }
        let browser = SettingsRecordingBrowser()
        let (bench, world) = await mount(server, browser: browser)
        defer {
            world.app.providers.providerSignIn.cancel()
            bench.close()
        }
        await bench.waitForLabel("ChatGPT plan · 1 of 1 models on")
        #expect(bench.has("Turn a model on to use it in conversations and profiles. These models spend your ChatGPT plan, not a per-token price."))
        #expect(bench.has("Test"), "a signed-in plan can be tested")
        #expect(!bench.has("Sign in needed"))

        await bench.click("Connection")
        await bench.waitForLabel("Sign-in")
        #expect(bench.has("pat@example.com"))
        #expect(bench.has("Your ChatGPT plan"))
        #expect(bench.has("Signed in. Psmith renews it automatically."))
        #expect(bench.field("Secret") == nil, "a plan has no key")
        #expect(bench.field("Base URL") == nil, "its address is the preset's")
        #expect(!bench.has("Delete provider"), "a plan is removed by Disconnect")
        bench.snapshot("plan-connection")

        await bench.click("Manage usage")
        #expect(browser.opened == [ProviderSignInLinks.chatGPTUsage])

        await bench.click("Disconnect")
        await bench.waitForLabel("Disconnect ChatGPT?")
        #expect(bench.has("Psmith forgets the sign-in and asks ChatGPT to revoke it."))
        await bench.click("Cancel")
        await bench.waitForNoLabel("Disconnect ChatGPT?")
        #expect(server.backend.count("ModelProvidersService/DeleteUserModelProvider") == 0)

        await bench.click("Disconnect")
        await bench.click("Disconnect", index: 0)
        await bench.waitFor("the provider is still on the server") { !server.providers.contains { $0.id == "p-chatgpt" } }
        let sent = try #require(server.backend.requests("ModelProvidersService/DeleteUserModelProvider", as: Psmith_V1_DeleteUserModelProviderRequest.self).first)
        #expect(sent.id == "p-chatgpt")
        await bench.waitFor("the list still shows it") { bench.control("ChatGPT") == nil }
    }

    @Test
    func aSignedOutPlanSaysSoOnEveryTabAndSignsInAgainInPlace() async throws {
        let server = try ModelsFakeServer(Self.planState(needsSignIn: true))
        defer { server.stop() }
        let browser = SettingsRecordingBrowser()
        let (bench, world) = await mount(server, browser: browser)
        defer {
            world.app.providers.providerSignIn.cancel()
            bench.close()
        }
        await bench.waitForLabel("ChatGPT signed this provider out. Sign in again to keep using it.")
        #expect(bench.has("Sign in needed"))
        #expect(!bench.has("Test"), "the chip stands where the test would be")
        bench.snapshot("plan-signed-out")
        await bench.click("Defaults")
        #expect(bench.has("ChatGPT signed this provider out. Sign in again to keep using it."))
        await bench.click("Connection")
        await bench.waitForLabel("Sign-in")
        #expect(bench.has("ChatGPT signed this provider out. Sign in again to keep using it."))

        // A sign-in the server won't start: its reason, with the way to try again still there.
        server.backend.fail("ModelProvidersService/StartProviderSignIn", code: "failed_precondition", "ChatGPT sign-in is turned off on this server.")
        await bench.click("Continue with ChatGPT")
        await bench.waitForLabel("ChatGPT sign-in is turned off on this server.")
        #expect(bench.has("Continue with ChatGPT"))
        #expect(browser.opened.isEmpty)

        let authorize = Self.serveStart(server.backend, flow: "flow-again")
        server.backend.on("ModelProvidersService/CompleteProviderSignIn") { [server] (_: Psmith_V1_CompleteProviderSignInRequest) in
            server.edit { $0.providers[0].signIn.needsSignIn = false }
            var out = Psmith_V1_CompleteProviderSignInResponse()
            out.provider = server.providers[0]
            return out
        }
        await bench.click("Continue with ChatGPT")
        await bench.waitForLabel("Waiting for ChatGPT in your browser…")
        #expect(browser.opened == [authorize])
        let start = try #require(server.backend.requests("ModelProvidersService/StartProviderSignIn", as: Psmith_V1_StartProviderSignInRequest.self).last)
        #expect(start.providerID == "p-chatgpt", "signing in again must name the provider, or it makes a second one")
        #expect(!bench.isEnabled("Sign in again"), "one sign-in at a time")

        try await comeBack(server.backend, query: "code=xyz")
        await bench.waitForNoLabel("ChatGPT signed this provider out. Sign in again to keep using it.")
        await bench.waitForLabel("Signed in. Psmith renews it automatically.")
        #expect(world.app.providers.providers.first?.needsSignIn == false)
        #expect(world.app.providers.providers.count == 3)

        // The group's own button starts one too, and Cancel ends it.
        await bench.click("Sign in again")
        await bench.waitForLabel("Waiting for ChatGPT in your browser…")
        #expect(server.backend.count("ModelProvidersService/StartProviderSignIn") == 3)
        await bench.click("Cancel")
        await bench.waitForNoLabel("Waiting for ChatGPT in your browser…")
        #expect(world.app.providers.providerSignIn.state == .idle)
    }

    /// A refused refresh is how the server learns a plan's sign-in died,
    /// and listing the models may be the call that found out.
    @Test
    func aPlanWhoseListingFailsIsFetchedAgain() async throws {
        let server = try ModelsFakeServer(Self.planState(needsSignIn: false))
        defer { server.stop() }
        let lists = Locked(0)
        server.backend.on("ModelProvidersService/DiscoverModels") { [server] (_: Psmith_V1_DiscoverModelsRequest) -> Psmith_V1_DiscoverModelsResponse in
            lists.value += 1
            server.edit { $0.providers[0].signIn.needsSignIn = true }
            throw FakeBackend.Failure("unauthenticated", "ChatGPT rejected the saved sign-in")
        }
        let (bench, world) = await mount(server)
        defer { bench.close() }
        await bench.waitForLabel("ChatGPT signed this provider out. Sign in again to keep using it.")
        #expect(world.app.providers.providers.first?.needsSignIn == true)
        #expect(server.backend.count("ModelProvidersService/ListUserModelProviders") >= 2)
        #expect(lists.value == 1, "the reload must not ask the provider again in a loop")
    }
}
