import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The first-run gate over a fake psmithd: pick a provider, give it a
/// key, turn on what discovery found.
@MainActor
final class OnboardingFakeTests: FakeServerCase {
    private func serveTemplates() {
        fake.on("ModelProvidersService/ListProviderTemplates", .message(Psmith_V1_ListProviderTemplatesResponse.with {
            $0.templates = [
                .with { $0.catalogProviderID = "anthropic"; $0.name = "Anthropic"; $0.driverType = "anthropic"; $0.envKey = "ANTHROPIC_API_KEY" },
                .with {
                    $0.catalogProviderID = "groq"; $0.name = "Groq"; $0.driverType = "openai-compatible"
                    $0.apiBase = "https://api.groq.com/openai/v1"; $0.presetID = "groq"
                },
                .with { $0.catalogProviderID = "chatgpt"; $0.name = "ChatGPT"; $0.driverType = "openai-compatible"; $0.signIn = "chatgpt"; $0.signInOnly = true },
            ]
        }))
    }

    private func discovered(_ id: String, _ name: String, streaming: Bool = true, on: Bool = false) -> Psmith_V1_DiscoveredModel {
        .with {
            $0.modelID = id
            $0.displayName = name
            $0.contextWindow = 200_000
            $0.pricing = .with { $0.inputPerMillionTokens = 15; $0.outputPerMillionTokens = 75 }
            $0.capabilities = .with { $0.streaming = streaming; $0.thinking = true }
            $0.alreadyEnabled = on
        }
    }

    private func serveCreate() {
        fake.on("ModelProvidersService/CreateUserModelProvider") { body in
            let req = (try? Psmith_V1_CreateUserModelProviderRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_CreateUserModelProviderResponse.with {
                $0.provider = .with { $0.id = "prov-new"; $0.label = req.label; $0.type = req.type }
            })
        }
    }

    func testPickingAProviderAddingItsKeyAndTurningOnWhatWasFound() async throws {
        serveTemplates()
        serveCreate()
        fake.on("ModelProvidersService/DiscoverModels", .message(Psmith_V1_DiscoverModelsResponse.with {
            $0.models = [discovered("opus", "Claude Opus"), discovered("embed", "Embedder", streaming: false)]
        }))
        fake.on("ModelProvidersService/EnableModels") { body in
            let req = (try? Psmith_V1_EnableModelsRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_EnableModelsResponse.with {
                $0.enabled = req.modelIds.map { id in .with { $0.userModelProviderID = req.userModelProviderID; $0.modelID = id } }
            })
        }
        mount(OnboardingScreen(), app: app, convos: convos)
        await waitForLabel("Anthropic")
        await waitForLabel("Native driver")
        await waitForLabel("OpenAI-compatible")
        XCTAssertFalse(hasText("ChatGPT"), "a sign-in-only provider can't end in a key, so it isn't offered here")

        await press(containing: "Anthropic")
        await waitForLabel("Step 2 of 3")
        await waitForLabel("ANTHROPIC_API_KEY")
        XCTAssertNil(field("https://api.example.com/v1"), "a native driver has no base URL to give")
        await press("Add Provider")
        await spin(0.3)
        XCTAssertEqual(fake.count("ModelProvidersService/CreateUserModelProvider"), 0, "a provider was created without a key")

        await type("sk-ant-1", into: try XCTUnwrap(field("sk-…")))
        await press("Add Provider")
        await waitForCall("ModelProvidersService/CreateUserModelProvider")
        let create: Psmith_V1_CreateUserModelProviderRequest = try XCTUnwrap(fake.last("ModelProvidersService/CreateUserModelProvider"))
        XCTAssertEqual(create.type, "anthropic")
        XCTAssertEqual(create.label, "Anthropic")
        XCTAssertEqual(try JSONSerialization.jsonObject(with: create.config) as? [String: String], ["api_key": "sk-ant-1"])

        await waitForLabel("Anthropic found 2 models")
        let asked: Psmith_V1_DiscoverModelsRequest = try XCTUnwrap(fake.last("ModelProvidersService/DiscoverModels"))
        XCTAssertEqual(asked.userModelProviderID, "prov-new")
        await waitForLabel("1 new model on")
        await waitForLabel("200k · $15 / $75 · thinks")
        await press("Embedder")
        await waitForLabel("2 new models on")
        await press("Embedder")
        await waitForLabel("1 new model on")
        await press("Finish Setup")
        await waitForCall("ModelProvidersService/EnableModels")
        let enable: Psmith_V1_EnableModelsRequest = try XCTUnwrap(fake.last("ModelProvidersService/EnableModels"))
        XCTAssertEqual(enable.userModelProviderID, "prov-new")
        XCTAssertEqual(enable.modelIds, ["opus"])
    }

    func testAnOpenAICompatiblePresetCarriesItsBaseURLAndPreset() async throws {
        serveTemplates()
        serveCreate()
        mount(OnboardingScreen(), app: app, convos: convos)
        await press(containing: "Groq")
        await waitForLabel("Step 2 of 3")
        await waitForLabel("OpenAI-compatible · api.groq.com")
        XCTAssertNotNil(field(holding: "https://api.groq.com/openai/v1"))
        await type("gsk-1", into: try XCTUnwrap(field("sk-…")))
        await press("Add Provider")
        await waitForCall("ModelProvidersService/CreateUserModelProvider")
        let create: Psmith_V1_CreateUserModelProviderRequest = try XCTUnwrap(fake.last("ModelProvidersService/CreateUserModelProvider"))
        XCTAssertEqual(try JSONSerialization.jsonObject(with: create.config) as? [String: String],
                       ["api_key": "gsk-1", "base_url": "https://api.groq.com/openai/v1", "preset_id": "groq"])
        await waitForLabel("Groq found 0 models")
        await waitForLabel("0 new models on")
    }

    func testBackReturnsToTheProviderList() async throws {
        serveTemplates()
        mount(OnboardingScreen(), app: app, convos: convos)
        await press(containing: "Anthropic")
        await waitForLabel("Step 2 of 3")
        await press("Back")
        await waitFor("Back didn't return to the list") { self.hasText("Choose a provider") && self.hasText("Groq") }
    }

    func testARefusedKeyStaysOnTheKeyStep() async throws {
        serveTemplates()
        fake.on("ModelProvidersService/CreateUserModelProvider", .failure(code: "invalid_argument", message: "key rejected upstream"))
        mount(OnboardingScreen(), app: app, convos: convos)
        await press(containing: "Anthropic")
        await type("sk-bad", into: try XCTUnwrap(field("sk-…")))
        await press("Add Provider")
        await waitForLabel("Couldn't add provider: ")
        await waitForLabel("key rejected upstream")
        await waitForLabel("Step 2 of 3")
    }

    func testDiscoveryThatFailsCanBeRetriedFromTheModelsStep() async throws {
        serveTemplates()
        serveCreate()
        fake.on("ModelProvidersService/DiscoverModels", .unavailable("upstream timed out"))
        mount(OnboardingScreen(), app: app, convos: convos)
        await press(containing: "Anthropic")
        await type("sk-ant-1", into: try XCTUnwrap(field("sk-…")))
        await press("Add Provider")
        await waitForLabel("Provider added, but model discovery failed")
        await waitForLabel("Anthropic found 0 models")
        await press("Retry discovery")
        await waitForLabel("Discovery failed")
        fake.on("ModelProvidersService/DiscoverModels", .message(Psmith_V1_DiscoverModelsResponse.with {
            $0.models = [discovered("opus", "Claude Opus"), discovered("haiku", "Claude Haiku", on: true)]
        }))
        await press("Retry discovery")
        await waitForLabel("Anthropic found 2 models")
        XCTAssertFalse(hasText("Discovery failed"), "a good retry leaves the old error up")
        await waitForLabel("Already enabled")
        XCTAssertEqual(fake.count("ModelProvidersService/CreateUserModelProvider"), 1, "a retry must not create the provider again")
    }

    func testAFailedEnableSaysSoAndStays() async throws {
        fake.on("ModelProvidersService/EnableModels", .failure(code: "failed_precondition", message: "quota exceeded"))
        let model = PsmithDiscoveredModel(from: discovered("opus", "Claude Opus"))
        mount(OnboardingScreen(step: .models, createdProviderID: "prov-new", discovered: [model]), app: app, convos: convos)
        await waitForLabel("1 new model on")
        await press("Finish Setup")
        await waitForLabel("Couldn't enable models: ")
        await waitForLabel("quota exceeded")
    }

    func testModelDetailAndDefaults() {
        func model(_ id: String, window: Int32? = nil, input: Double? = nil, output: Double? = nil,
                   thinks: Bool = false, streaming: Bool = true, on: Bool = false) -> PsmithDiscoveredModel {
            PsmithDiscoveredModel(from: .with {
                $0.modelID = id
                $0.displayName = id
                if let window { $0.contextWindow = window }
                if let input, let output { $0.pricing = .with { $0.inputPerMillionTokens = input; $0.outputPerMillionTokens = output } }
                $0.capabilities = .with { $0.streaming = streaming; $0.thinking = thinks }
                $0.alreadyEnabled = on
            })
        }
        XCTAssertEqual(OnboardingScreen.modelDetail(model("a", window: 200_000, input: 15, output: 75, thinks: true)),
                       "200k · $15 / $75 · thinks")
        XCTAssertEqual(OnboardingScreen.modelDetail(model("b", window: 2_000_000, input: 0.3, output: 2.5)), "2M · $0.30 / $2.50")
        XCTAssertEqual(OnboardingScreen.modelDetail(model("c", window: 1_048_576)), "1049k")
        XCTAssertEqual(OnboardingScreen.modelDetail(model("bare")), "bare", "with nothing known the ID stands in")
        XCTAssertEqual(OnboardingScreen.defaultSelection([model("x"), model("img", streaming: false), model("old", on: true)]), ["x"])

        let native = PsmithProviderTemplate(from: .with { $0.driverType = "google" })
        let compatible = PsmithProviderTemplate(from: .with { $0.driverType = "openai-compatible" })
        XCTAssertEqual(OnboardingScreen.driverName(native), "Native driver")
        XCTAssertEqual(OnboardingScreen.driverName(compatible), "OpenAI-compatible")
    }
}
