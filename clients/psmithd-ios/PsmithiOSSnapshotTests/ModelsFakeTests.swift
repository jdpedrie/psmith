import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// Settings › Models over a fake psmithd: the provider list, adding and
/// editing a provider, a provider's models, and finding new ones.
@MainActor
final class ModelsFakeTests: FakeServerCase {
    private func provider(_ id: String = "prov-1", label: String = "Anthropic", type: String = "anthropic",
                          config: String = "{}") -> Psmith_V1_UserModelProvider {
        .with { $0.id = id; $0.label = label; $0.type = type; $0.config = Data(config.utf8) }
    }

    private func userModel(_ id: String, _ name: String, provider: String = "prov-1", manual: Bool = false,
                           favorite: Bool = false) -> Psmith_V1_UserModel {
        .with {
            $0.userModelProviderID = provider
            $0.modelID = id
            $0.displayName = name
            $0.contextWindow = 200_000
            $0.pricing = .with { $0.inputPerMillionTokens = 3; $0.outputPerMillionTokens = 15 }
            $0.capabilities = .with { $0.streaming = true; $0.thinking = true }
            $0.metadataSource = manual ? .manual : .catalog
            $0.favorite = favorite
        }
    }

    private func discoveredModel(_ id: String, _ name: String, on: Bool = false) -> Psmith_V1_DiscoveredModel {
        .with {
            $0.modelID = id
            $0.displayName = name
            $0.contextWindow = 128_000
            $0.capabilities = .with { $0.vision = true; $0.toolUse = true; $0.promptCaching = true }
            $0.alreadyEnabled = on
        }
    }

    /// One provider with its models, served and mutated the way the
    /// server would.
    private final class Catalog: @unchecked Sendable {
        private let lock = NSLock()
        private var _providers: [Psmith_V1_UserModelProvider]
        private var _enabled: [Psmith_V1_UserModel]
        private var _disabled: [Psmith_V1_UserModel] = []
        init(providers: [Psmith_V1_UserModelProvider], enabled: [Psmith_V1_UserModel]) {
            _providers = providers
            _enabled = enabled
        }
        var providers: [Psmith_V1_UserModelProvider] { lock.withLock { _providers } }
        var enabled: [Psmith_V1_UserModel] { lock.withLock { _enabled } }
        var disabled: [Psmith_V1_UserModel] { lock.withLock { _disabled } }
        func add(_ p: Psmith_V1_UserModelProvider) { lock.withLock { _providers.append(p) } }
        func removeProvider(_ id: String) { lock.withLock { _providers.removeAll { $0.id == id } } }
        func update(_ id: String, _ change: (inout Psmith_V1_UserModelProvider) -> Void) {
            lock.withLock { if let i = _providers.firstIndex(where: { $0.id == id }) { change(&_providers[i]) } }
        }
        func enable(_ m: Psmith_V1_UserModel) { lock.withLock { _enabled.append(m); _disabled.removeAll { $0.modelID == m.modelID } } }
        func disable(_ ids: [String], delete: Bool) {
            lock.withLock {
                for id in ids {
                    guard let i = _enabled.firstIndex(where: { $0.modelID == id }) else {
                        if delete { _disabled.removeAll { $0.modelID == id } }
                        continue
                    }
                    let m = _enabled.remove(at: i)
                    if m.metadataSource == .manual && !delete { _disabled.append(m) }
                }
            }
        }
        func toggleFavorite(_ id: String, _ on: Bool) -> Psmith_V1_UserModel? {
            lock.withLock {
                guard let i = _enabled.firstIndex(where: { $0.modelID == id }) else { return nil }
                _enabled[i].favorite = on
                return _enabled[i]
            }
        }
    }

    @discardableResult
    private func serve(providers: [Psmith_V1_UserModelProvider], enabled: [Psmith_V1_UserModel] = [],
                       discovered: [Psmith_V1_DiscoveredModel] = []) -> Catalog {
        let catalog = Catalog(providers: providers, enabled: enabled)
        fake.on("ModelProvidersService/ListUserModelProviders") { _ in
            .message(Psmith_V1_ListUserModelProvidersResponse.with { $0.providers = catalog.providers })
        }
        fake.on("ModelProvidersService/GetUserModelProvider") { body in
            let id = (try? Psmith_V1_GetUserModelProviderRequest(serializedBytes: body).id) ?? ""
            guard let p = catalog.providers.first(where: { $0.id == id }) else { return .notFound("no such provider") }
            return .message(Psmith_V1_GetUserModelProviderResponse.with {
                $0.provider = p
                $0.enabledModels = catalog.enabled.filter { $0.userModelProviderID == id }
                $0.disabledModels = catalog.disabled.filter { $0.userModelProviderID == id }
            })
        }
        fake.on("ModelProvidersService/ListUserModels") { body in
            let id = (try? Psmith_V1_ListUserModelsRequest(serializedBytes: body).userModelProviderID) ?? ""
            return .message(Psmith_V1_ListUserModelsResponse.with { $0.models = catalog.enabled.filter { $0.userModelProviderID == id } })
        }
        fake.on("ModelProvidersService/DiscoverModels", .message(Psmith_V1_DiscoverModelsResponse.with { $0.models = discovered }))
        fake.on("ModelProvidersService/EnableModels") { body in
            let req = (try? Psmith_V1_EnableModelsRequest(serializedBytes: body)) ?? .init()
            let made = req.modelIds.map { id in
                Psmith_V1_UserModel.with {
                    $0.userModelProviderID = req.userModelProviderID
                    $0.modelID = id
                    $0.displayName = discovered.first { $0.modelID == id }?.displayName ?? id
                }
            }
            made.forEach(catalog.enable)
            return .message(Psmith_V1_EnableModelsResponse.with { $0.enabled = made })
        }
        fake.on("ModelProvidersService/DisableModels") { body in
            let req = (try? Psmith_V1_DisableModelsRequest(serializedBytes: body)) ?? .init()
            catalog.disable(req.modelIds, delete: req.deleteManual)
            return .empty
        }
        fake.on("ModelProvidersService/DeleteUserModelProvider") { body in
            catalog.removeProvider((try? Psmith_V1_DeleteUserModelProviderRequest(serializedBytes: body).id) ?? "")
            return .empty
        }
        fake.on("ModelProvidersService/CreateUserModelProvider") { body in
            let req = (try? Psmith_V1_CreateUserModelProviderRequest(serializedBytes: body)) ?? .init()
            let made = Psmith_V1_UserModelProvider.with { $0.id = "prov-new"; $0.label = req.label; $0.type = req.type; $0.config = req.config }
            catalog.add(made)
            return .message(Psmith_V1_CreateUserModelProviderResponse.with { $0.provider = made })
        }
        fake.on("ModelProvidersService/UpdateUserModelProvider") { body in
            let req = (try? Psmith_V1_UpdateUserModelProviderRequest(serializedBytes: body)) ?? .init()
            catalog.update(req.id) { p in
                if req.hasLabel { p.label = req.label }
                if req.hasDefaultSettings { p.defaultSettings = req.defaultSettings }
            }
            return .message(Psmith_V1_UpdateUserModelProviderResponse.with {
                $0.provider = catalog.providers.first { $0.id == req.id } ?? .init()
            })
        }
        fake.on("ModelProvidersService/ToggleUserModelFavorite") { body in
            let req = (try? Psmith_V1_ToggleUserModelFavoriteRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_ToggleUserModelFavoriteResponse.with {
                $0.model = catalog.toggleFavorite(req.modelID, req.favorite) ?? .init()
            })
        }
        return catalog
    }

    private func templates() {
        fake.on("ModelProvidersService/ListProviderTemplates", .message(Psmith_V1_ListProviderTemplatesResponse.with {
            $0.templates = [
                .with { $0.catalogProviderID = "anthropic"; $0.name = "Anthropic"; $0.driverType = "anthropic"; $0.envKey = "ANTHROPIC_API_KEY" },
                .with { $0.catalogProviderID = "google"; $0.name = "Google AI"; $0.driverType = "google" },
                .with {
                    $0.catalogProviderID = "groq"; $0.name = "Groq"; $0.driverType = "openai-compatible"
                    $0.apiBase = "https://api.groq.com/openai/v1"; $0.presetID = "groq"
                },
            ]
        }))
    }

    // MARK: Provider list

    func testProviderListLoadsProvidersAndTheirModelCounts() async throws {
        serve(providers: [provider(), provider("prov-2", label: "LM Studio", type: "openai-compatible")],
              enabled: [userModel("opus", "Claude Opus"), userModel("haiku", "Claude Haiku")])
        templates()
        page { ModelsSettingsScreen() }
        await waitForLabel("2 models on")
        await waitForLabel("LM Studio")
        await waitForLabel("0 models on")
        await waitForLabel("Key saved")
        XCTAssertEqual(fake.count("ModelProvidersService/ListProviderTemplates"), 1)
        let read = Set(fake.calls("ModelProvidersService/GetUserModelProvider").compactMap { try? Psmith_V1_GetUserModelProviderRequest(serializedBytes: $0).id })
        XCTAssertEqual(read, ["prov-1", "prov-2"], "each provider's detail is read for its count")
    }

    func testProviderListEmptyAndFailed() async throws {
        page { ModelsSettingsScreen() }
        await waitForLabel("No providers yet")

        fake.on("ModelProvidersService/ListUserModelProviders", .unavailable("providers are offline"))
        page { ModelsSettingsScreen() }
        await waitForLabel("providers are offline")
        await press("Dismiss")
        await waitFor("the banner stayed") { self.app.providers.error == nil }
    }

    func testProviderStatusReadsTheLastTestAndSignIn() {
        let key = PsmithUserModelProvider(from: provider())
        XCTAssertEqual(ModelsProviderStatus(key, nil).text, "Key saved")
        XCTAssertEqual(ModelsProviderStatus(key, .testing).text, "Testing…")
        XCTAssertEqual(ModelsProviderStatus(key, .failure("boom")).text, "Last test failed")
        XCTAssertEqual(ModelsProviderStatus(key, .idle).text, "Key saved")

        var signedOut = provider()
        signedOut.signIn = .with { $0.kind = "chatgpt"; $0.needsSignIn = true }
        XCTAssertEqual(ModelsProviderStatus(PsmithUserModelProvider(from: signedOut), nil).text, "Sign in needed")
        var plan = provider()
        plan.signIn = .with { $0.kind = "chatgpt"; $0.accountEmail = "me@example.com" }
        XCTAssertEqual(ModelsProviderStatus(PsmithUserModelProvider(from: plan), nil).text, "Signed in")
    }

    // MARK: Add and edit a provider

    func testAddProviderListsWhatIsNotConfiguredYet() async throws {
        serve(providers: [provider()])
        templates()
        await app.providers.load()
        page { ModelsAddProviderScreen() }
        await waitForLabel("Groq")
        await waitForLabel("api.groq.com/openai/v1")
        await waitForLabel("Google AI")
        await waitForLabel("Custom provider")
        XCTAssertEqual(ModelsAddProviderScreen.bare("https://api.groq.com/openai/v1"), "api.groq.com/openai/v1")
        XCTAssertEqual(ModelsAddProviderScreen.bare("http://nas.local:1234/v1"), "nas.local:1234/v1")
    }

    func testAddingAPresetSendsItsKeyBaseURLAndPreset() async throws {
        let catalog = serve(providers: [])
        let groq = PsmithProviderTemplate(from: .with {
            $0.catalogProviderID = "groq"; $0.name = "Groq"; $0.driverType = "openai-compatible"
            $0.apiBase = "https://api.groq.com/openai/v1"; $0.presetID = "groq"; $0.envKey = "GROQ_API_KEY"
        })
        page { ModelsProviderKeyScreen(mode: .add(groq)) }
        await waitForLabel("Paste a key to continue")
        await waitForLabel("env: GROQ_API_KEY")
        XCTAssertNotNil(field(holding: "https://api.groq.com/openai/v1"))
        await type("gsk-123", into: try XCTUnwrap(field("Paste key here")))
        await waitForLabel("Groq, key pasted")
        await press("Add Provider")
        await waitForCall("ModelProvidersService/CreateUserModelProvider")
        let req: Psmith_V1_CreateUserModelProviderRequest = try XCTUnwrap(fake.last("ModelProvidersService/CreateUserModelProvider"))
        XCTAssertEqual(req.type, "openai-compatible")
        XCTAssertEqual(req.label, "Groq")
        XCTAssertEqual(try JSONSerialization.jsonObject(with: req.config) as? [String: String],
                       ["api_key": "gsk-123", "base_url": "https://api.groq.com/openai/v1", "preset_id": "groq"])
        await waitFor("the new provider never reached the model") { self.app.providers.providers.map(\.label) == ["Groq"] }
        _ = catalog
    }

    func testACustomProviderNeedsALabelAKeyAndForOpenAIABaseURL() async throws {
        serve(providers: [])
        page { ModelsProviderKeyScreen(mode: .add(nil)) }
        await waitForLabel("Driver")
        await type("Home lab", into: try XCTUnwrap(field("Display name")))
        await type("sk-local", into: try XCTUnwrap(field("Paste key here")))
        await pressButton("Add Provider")
        await spin(0.3)
        XCTAssertEqual(fake.count("ModelProvidersService/CreateUserModelProvider"), 0,
                       "an OpenAI-compatible provider was sent without a base URL")

        await press("Anthropic")
        await waitFor("the base URL field stayed for a driver that has none") { self.field("https://api.example.com/v1") == nil }
        await pressButton("Add Provider")
        await waitForCall("ModelProvidersService/CreateUserModelProvider")
        let req: Psmith_V1_CreateUserModelProviderRequest = try XCTUnwrap(fake.last("ModelProvidersService/CreateUserModelProvider"))
        XCTAssertEqual(req.type, "anthropic")
        XCTAssertEqual(req.label, "Home lab")
        XCTAssertEqual(try JSONSerialization.jsonObject(with: req.config) as? [String: String], ["api_key": "sk-local"])
    }

    func testAFailedAddShowsTheErrorAndKeepsTheForm() async throws {
        fake.on("ModelProvidersService/CreateUserModelProvider", .failure(code: "invalid_argument", message: "key rejected upstream"))
        let anthropic = PsmithProviderTemplate(from: .with { $0.catalogProviderID = "anthropic"; $0.name = "Anthropic"; $0.driverType = "anthropic" })
        page { ModelsProviderKeyScreen(mode: .add(anthropic)) }
        await waitFor("the key field never showed") { self.field("Paste key here") != nil }
        await type("sk-bad", into: try XCTUnwrap(field("Paste key here")))
        await press("Add Provider")
        await waitForLabel("key rejected upstream")
        XCTAssertNotNil(field("Paste key here"))
    }

    func testEditingAProviderSendsOnlyWhatChanged() async throws {
        serve(providers: [provider("prov-2", label: "LM Studio", type: "openai-compatible",
                                   config: #"{"base_url":"http://nas.local:1234/v1"}"#)])
        await app.providers.load()
        let existing = try XCTUnwrap(app.providers.providers.first)
        page { ModelsProviderKeyScreen(mode: .edit(existing)) }
        await waitFor("the form wasn't seeded") { self.field(holding: "LM Studio") != nil }
        XCTAssertFalse(has("Save"), "an untouched provider has nothing to save")

        await type("LM Studio (desk)", into: try XCTUnwrap(field(holding: "LM Studio")))
        await waitForLabel("Unsaved changes")
        await press("Save")
        await waitForCall("ModelProvidersService/UpdateUserModelProvider")
        let req: Psmith_V1_UpdateUserModelProviderRequest = try XCTUnwrap(fake.last("ModelProvidersService/UpdateUserModelProvider"))
        XCTAssertEqual(req.id, "prov-2")
        XCTAssertEqual(req.label, "LM Studio (desk)")
        XCTAssertFalse(req.hasConfig, "an untouched key and URL must not rewrite the config")
    }

    func testEditingAProvidersKeyKeepsItsBaseURL() async throws {
        serve(providers: [provider("prov-2", label: "LM Studio", type: "openai-compatible",
                                   config: #"{"base_url":"http://nas.local:1234/v1"}"#)])
        await app.providers.load()
        let existing = try XCTUnwrap(app.providers.providers.first)
        page { ModelsProviderKeyScreen(mode: .edit(existing)) }
        await waitFor("the key field never showed") { self.field("Leave blank to keep the saved key") != nil }
        await type("sk-rotated", into: try XCTUnwrap(field("Leave blank to keep the saved key")))
        await waitForLabel("New key pasted")
        await press("Save")
        await waitForCall("ModelProvidersService/UpdateUserModelProvider")
        let req: Psmith_V1_UpdateUserModelProviderRequest = try XCTUnwrap(fake.last("ModelProvidersService/UpdateUserModelProvider"))
        XCTAssertFalse(req.hasLabel)
        XCTAssertEqual(try JSONSerialization.jsonObject(with: req.config) as? [String: String],
                       ["api_key": "sk-rotated", "base_url": "http://nas.local:1234/v1"])
    }

    func testTestConnectionFromTheEditPage() async throws {
        serve(providers: [provider()])
        fake.on("ModelProvidersService/TestUserModelProvider", .message(Psmith_V1_TestUserModelProviderResponse.with {
            $0.ok = true; $0.modelCount = 12; $0.latencyMs = 340
        }))
        await app.providers.load()
        let existing = try XCTUnwrap(app.providers.providers.first)
        page { ModelsProviderKeyScreen(mode: .edit(existing)) }
        await press("Test Connection")
        await waitForLabel("Connected. Found 12 models in 340 ms.")

        fake.on("ModelProvidersService/TestUserModelProvider", .message(Psmith_V1_TestUserModelProviderResponse.with {
            $0.ok = false; $0.errorMessage = "401 unauthorized"
        }))
        await press("Test Connection")
        await waitForLabel("Failed: 401 unauthorized")
    }

    // MARK: One provider's models

    func testProviderPageListsModelsAndTurnsOneOffAndBackOn() async throws {
        let catalog = serve(providers: [provider()],
                            enabled: [userModel("opus", "Claude Opus"), userModel("haiku", "Claude Haiku", favorite: true)],
                            discovered: [discoveredModel("opus", "Claude Opus", on: true), discoveredModel("sonnet", "Claude Sonnet")])
        await app.providers.load()
        let p = try XCTUnwrap(app.providers.providers.first)
        page { ModelsProviderScreen(provider: p) }
        await waitForLabel("2 of 3 models on")
        await waitForLabel("1 more, off")
        await waitForLabel("200k · $3 / $15 · thinks")
        await press("Claude Opus")
        await waitForCall("ModelProvidersService/DisableModels")
        let off: Psmith_V1_DisableModelsRequest = try XCTUnwrap(fake.last("ModelProvidersService/DisableModels"))
        XCTAssertEqual(off.userModelProviderID, "prov-1")
        XCTAssertEqual(off.modelIds, ["opus"])
        XCTAssertFalse(off.deleteManual)
        await waitForLabel("1 of 3 models on")
        XCTAssertEqual(catalog.enabled.map(\.modelID), ["haiku"])
        await waitForElement("Claude Opus")
        await press("Claude Opus")
        await waitForCall("ModelProvidersService/EnableModels")
        let on: Psmith_V1_EnableModelsRequest = try XCTUnwrap(fake.last("ModelProvidersService/EnableModels"))
        XCTAssertEqual(on.modelIds, ["opus"])
        await waitForLabel("2 of 3 models on")
    }

    func testProviderPageShowsModelsThatAreOffAndTurnsOneOn() async throws {
        serve(providers: [provider()], enabled: [userModel("opus", "Claude Opus")],
              discovered: [discoveredModel("opus", "Claude Opus", on: true), discoveredModel("sonnet", "Claude Sonnet"),
                           discoveredModel("haiku", "Claude Haiku")])
        await app.providers.load()
        let p = try XCTUnwrap(app.providers.providers.first)
        page { ModelsProviderScreen(provider: p) }
        await press("2 more, off")
        await waitForLabel("Claude Sonnet")
        await press("Claude Sonnet")
        await waitForCall("ModelProvidersService/EnableModels")
        let req: Psmith_V1_EnableModelsRequest = try XCTUnwrap(fake.last("ModelProvidersService/EnableModels"))
        XCTAssertEqual(req.modelIds, ["sonnet"])
        await waitFor("the model never turned on in the model") { self.app.providers.enabledModels.map(\.modelID).contains("sonnet") }
    }

    func testAFailedEnableShowsABanner() async throws {
        serve(providers: [provider()], discovered: [discoveredModel("sonnet", "Claude Sonnet")])
        fake.on("ModelProvidersService/EnableModels", .failure(code: "failed_precondition", message: "model needs a paid tier"))
        await app.providers.load()
        let p = try XCTUnwrap(app.providers.providers.first)
        page { ModelsProviderScreen(provider: p) }
        await press("1 more, off")
        await press("Claude Sonnet")
        await waitForLabel("model needs a paid tier")
        await press("Dismiss")
        await waitFor("the banner stayed") { !self.hasText("model needs a paid tier") }
    }

    func testRemovingAProviderAsksThenDeletes() async throws {
        let catalog = serve(providers: [provider()], enabled: [userModel("opus", "Claude Opus")])
        await app.providers.load()
        let p = try XCTUnwrap(app.providers.providers.first)
        page { ModelsProviderScreen(provider: p) }
        await waitForLabel("1 models on")
        await press("Remove Anthropic")
        await waitForLabel("Remove Anthropic?")
        await waitForLabel("Its 1 model go.")
        XCTAssertEqual(fake.count("ModelProvidersService/DeleteUserModelProvider"), 0)
        await press("Cancel")
        await press("Remove Anthropic")
        await press("Remove")
        await waitForCall("ModelProvidersService/DeleteUserModelProvider")
        let req: Psmith_V1_DeleteUserModelProviderRequest = try XCTUnwrap(fake.last("ModelProvidersService/DeleteUserModelProvider"))
        XCTAssertEqual(req.id, "prov-1")
        XCTAssertTrue(catalog.providers.isEmpty)
    }

    func testProviderDefaultsSummaryListsWhatIsSet() async throws {
        var p = provider()
        p.defaultSettings = PsmithCallSettings(temperature: 0.3, topP: 0.9, maxOutputTokens: 8_192,
                                               thinking: PsmithThinkingSettings(effort: .high),
                                               anthropic: PsmithAnthropicExtras(cacheEnabled: true, cacheTTL: .oneHour),
                                               explicitCache: false).proto
        serve(providers: [p])
        await app.providers.load()
        let stored = try XCTUnwrap(app.providers.providers.first)
        page { ModelsProviderScreen(provider: stored) }
        await waitForLabel("Temperature")
        for expected in ["0.30", "8,192", "High", "1 hour", "1 set"] {
            XCTAssertTrue(hasText(expected), "no “\(expected)” in the defaults summary. \(labels())")
        }
        await waitForLabel("Other fields")
    }

    // MARK: Find new

    func testFindNewSearchesSelectsAndEnablesTogether() async throws {
        let catalog = serve(providers: [provider()], enabled: [userModel("opus", "Claude Opus")],
                            discovered: [discoveredModel("opus", "Claude Opus", on: true),
                                         discoveredModel("sonnet", "Claude Sonnet"), discoveredModel("haiku", "Claude Haiku")])
        await app.providers.load()
        await app.providers.selectProvider("prov-1")
        let p = try XCTUnwrap(app.providers.providers.first)
        page { ModelsDiscoverScreen(provider: p) }
        await waitForLabel("Anthropic lists 3")
        await waitForElement("1 on")
        await waitForLabel("128K")
        await waitForLabel("Sees")
        await waitForLabel("Tools")
        await waitForLabel("Caches")
        await press(containing: "Claude Opus")
        XCTAssertFalse(hasText("selected"), "a model that is already on can't be picked again")
        await press(containing: "Claude Sonnet")
        await waitForLabel("1 new of 3 selected")
        await press(containing: "Claude Haiku")
        await waitForLabel("2 new of 3 selected")
        await press(containing: "Claude Haiku")
        await waitForLabel("1 new of 3 selected")
        await press(containing: "Claude Haiku")

        await type("son", into: try XCTUnwrap(field("Search models")))
        await waitFor("search didn't narrow the list") { !self.hasText("Claude Haiku") && self.hasText("Claude Sonnet") }
        await waitForLabel("2 new of 3 selected")
        await press("Enable Selected")
        await waitForCall("ModelProvidersService/EnableModels")
        let req: Psmith_V1_EnableModelsRequest = try XCTUnwrap(fake.last("ModelProvidersService/EnableModels"))
        XCTAssertEqual(req.modelIds, ["haiku", "sonnet"], "sent in a stable order")
        XCTAssertEqual(req.userModelProviderID, "prov-1")
        await waitFor("the models never reached the model") { Set(self.app.providers.enabledModels.map(\.modelID)) == ["opus", "sonnet", "haiku"] }
        _ = catalog
    }

    func testFindNewFailureAndEmptyStates() async throws {
        serve(providers: [provider()])
        await app.providers.load()
        let p = try XCTUnwrap(app.providers.providers.first)
        page { ModelsDiscoverScreen(provider: p) }
        await waitForLabel("Nothing listed")

        fake.on("ModelProvidersService/DiscoverModels", .unavailable("upstream timed out"))
        page { ModelsDiscoverScreen(provider: p) }
        await waitForLabel("upstream timed out")
    }

    func testAFailedEnableSelectedKeepsThePicks() async throws {
        serve(providers: [provider()], discovered: [discoveredModel("sonnet", "Claude Sonnet")])
        fake.on("ModelProvidersService/EnableModels", .failure(code: "failed_precondition", message: "quota exceeded"))
        await app.providers.load()
        let p = try XCTUnwrap(app.providers.providers.first)
        page { ModelsDiscoverScreen(provider: p) }
        await press(containing: "Claude Sonnet")
        await press("Enable Selected")
        await waitForLabel("quota exceeded")
        await waitForLabel("1 new of 1 selected")
    }
}
