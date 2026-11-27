import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
import PsmithKit
import PsmithUI

/// The sign-in boards' content: AddProviderSignIn, ConnectChatGPT,
/// ConnectChatGPTWaiting, ConnectOpenRouter, ProviderChatGPT and
/// ProviderChatGPTSignedOut.
@MainActor
enum SignInBoard {
    static let chatGPTTemplate = PsmithProviderTemplate(
        catalogProviderID: "chatgpt", name: "ChatGPT", driverType: "openai-compatible",
        presetID: "chatgpt", signIn: "chatgpt", signInOnly: true)

    static let openRouterTemplate = PsmithProviderTemplate(
        catalogProviderID: "openrouter", name: "OpenRouter", driverType: "openai-compatible",
        apiBase: "https://openrouter.ai/api/v1", envKey: "OPENROUTER_API_KEY", presetID: "openrouter",
        signIn: "openrouter")

    static var templates: [PsmithProviderTemplate] {
        [chatGPTTemplate, openRouterTemplate] + ModelsBoard.templates.filter { $0.catalogProviderID != "openrouter" }
    }

    static let deniedMessage = "ChatGPT signed you in but didn’t grant plan usage. This account or plan may not be eligible."

    static func chatGPT(needsSignIn: Bool = false) -> PsmithUserModelProvider {
        PsmithUserModelProvider(
            id: "provider-chatgpt", type: "openai-compatible", label: "ChatGPT", createdAt: Board.now,
            updatedAt: Board.now, presetID: "chatgpt",
            signIn: PsmithProviderSignIn(kind: "chatgpt", accountEmail: "john@example.com", needsSignIn: needsSignIn,
                                         expiresAt: Board.now.addingTimeInterval(3600)))
    }

    /// Plan models as discovery lists them: a name and nothing to price.
    static var models: [PsmithUserModel] {
        [("gpt-5.5", "gpt-5.5"), ("gpt-5.5-mini", "gpt-5.5-mini")].map {
            PsmithUserModel(providerID: "provider-chatgpt", modelID: $0.0, displayName: $0.1, contextWindow: nil,
                            maxOutputTokens: nil, pricing: nil, knowledgeCutoff: nil, modalities: ["text"],
                            capabilities: nil, favorite: false)
        }
    }

    static var discovered: [PsmithDiscoveredModel] {
        models.map {
            PsmithDiscoveredModel(modelID: $0.modelID, displayName: $0.displayName, contextWindow: nil, pricing: nil,
                                  capabilities: nil, alreadyEnabled: true)
        }
    }

    /// The Models boards' account with a ChatGPT provider selected.
    static func app(needsSignIn: Bool = false) -> AppModel {
        let app = ModelsBoard.app()
        app.providers.templates = templates
        app.providers.providers.append(chatGPT(needsSignIn: needsSignIn))
        app.providers.selectedID = "provider-chatgpt"
        app.providers.enabledModels = models
        return app
    }

    /// An account that hasn't connected ChatGPT or OpenRouter yet.
    static func addingApp() -> AppModel {
        let app = ModelsBoard.app()
        app.providers.templates = templates
        return app
    }
}

@MainActor
final class ProviderSignInProbeTests: XCTestCase {
    private func host<V: View>(_ app: AppModel, _ page: @escaping () -> V) -> some View {
        PushedHost(page: page).environment(app)
    }

    func testAddProviderSignIn() {
        IKRender.shoot("AddProviderSignIn") { host(SignInBoard.addingApp()) { ModelsAddProviderScreen() } }
    }

    func testConnectChatGPT() {
        IKRender.shoot("ConnectChatGPT") { host(SignInBoard.addingApp()) { ConnectChatGPTScreen() } }
    }

    func testConnectChatGPTWaiting() {
        IKRender.shoot("ConnectChatGPTWaiting") {
            host(SignInBoard.addingApp()) { ConnectChatGPTScreen(preview: .working) }
        }
    }

    func testConnectChatGPTFailed() {
        IKRender.shoot("ConnectChatGPTFailed") {
            host(SignInBoard.addingApp()) { ConnectChatGPTScreen(preview: .failed(SignInBoard.deniedMessage)) }
        }
    }

    func testConnectOpenRouter() {
        IKRender.shoot("ConnectOpenRouter") {
            host(SignInBoard.addingApp()) { ModelsProviderKeyScreen(mode: .add(SignInBoard.openRouterTemplate)) }
        }
    }

    func testProviderChatGPT() {
        IKRender.shoot("ProviderChatGPT") {
            host(SignInBoard.app()) {
                ModelsProviderScreen(provider: SignInBoard.chatGPT(), discovered: SignInBoard.discovered, autoload: false)
            }
        }
    }

    func testProviderChatGPTSignedOut() {
        IKRender.shoot("ProviderChatGPTSignedOut") {
            host(SignInBoard.app(needsSignIn: true)) {
                ModelsProviderScreen(provider: SignInBoard.chatGPT(needsSignIn: true), discovered: SignInBoard.discovered,
                                     confirmingRemove: true, autoload: false)
            }
        }
    }

    func testModelsListSignInNeeded() {
        IKRender.shoot("SettingsModelsListSignInNeeded") {
            host(SignInBoard.app(needsSignIn: true)) {
                ModelsSettingsScreen(counts: ModelsBoard.counts.merging(["provider-chatgpt": 2]) { a, _ in a },
                                     autoload: false)
            }
        }
    }
}

/// What each sign-in board state shows and what its controls do, read and
/// pressed through the accessibility tree. No server: the screens are
/// given their state.
@MainActor
final class ProviderSignInEventTests: XCTestCase {
    private func host<V: View>(_ app: AppModel, browser: (any ProviderSignInBrowser)? = nil,
                               opened: URLBox? = nil, @ViewBuilder _ page: () -> V) -> IKEventHost {
        let page = page()
        return IKEventHost(SettingsPushed { page }
            .environment(\.providerSignInBrowser, browser)
            .environment(\.openURL, OpenURLAction { url in
                opened?.urls.append(url)
                return .handled
            })
            .settingsEnvironment(app))
    }

    func testAddProviderListsSignInProvidersFirstAndOnce() {
        let host = host(SignInBoard.addingApp()) { ModelsAddProviderScreen() }
        let labels = host.labels()
        XCTAssertTrue(labels.contains { $0.contains("ChatGPT") && $0.contains("Uses your Plus or Pro plan") },
                      "no ChatGPT sign-in row. Have: \(labels)")
        XCTAssertTrue(labels.contains { $0.contains("OpenRouter") && $0.contains("Sign in or paste a key") },
                      "no OpenRouter sign-in row. Have: \(labels)")
        XCTAssertTrue(host.has("Sign in"), "no Sign in section head")
        XCTAssertEqual(labels.filter { $0.contains("OpenRouter") }.count, 1, "OpenRouter is also listed with the key presets")
        XCTAssertTrue(labels.contains { $0.contains("Groq") }, "the key presets are gone")
    }

    func testAddProviderDropsASignedInProvider() {
        let host = host(SignInBoard.app()) { ModelsAddProviderScreen() }
        XCTAssertFalse(host.labels().contains { $0.contains("ChatGPT") }, "a connected ChatGPT is still offered")
    }

    func testOnboardingOffersOnlyProvidersWithAKey() {
        let app = SignInBoard.addingApp()
        let host = IKEventHost(OnboardingScreen().settingsEnvironment(app))
        let labels = host.labels()
        XCTAssertTrue(labels.contains { $0.contains("OpenRouter") }, "Have: \(labels)")
        XCTAssertFalse(labels.contains { $0.contains("ChatGPT") }, "onboarding's key step can't add a sign-in-only provider")
    }

    func testConnectChatGPTIdle() {
        let host = host(SignInBoard.addingApp()) { ConnectChatGPTScreen() }
        XCTAssertTrue(host.has("Continue with ChatGPT"))
        XCTAssertTrue(host.has("Use the usage in your ChatGPT Plus or Pro plan. There is no API key."))
        XCTAssertTrue(host.has("Opens chatgpt.com. Psmith never sees your password."))
        XCTAssertTrue(host.has("No temperature or output-length settings"))
        XCTAssertTrue(host.has("No image generation or file uploads"))
        XCTAssertFalse(host.has("Try again"))
        XCTAssertFalse(host.has("Finishing sign-in"))
    }

    func testConnectChatGPTWaitingReplacesTheButton() {
        let host = host(SignInBoard.addingApp()) { ConnectChatGPTScreen(preview: .working) }
        XCTAssertTrue(host.has("Finishing sign-in"))
        XCTAssertFalse(host.has("Continue with ChatGPT"), "the button stays up while a sign-in runs")
        XCTAssertFalse(host.has("Try again"))
    }

    func testConnectChatGPTFailedShowsTheMessageAndTryAgain() {
        let host = host(SignInBoard.addingApp()) { ConnectChatGPTScreen(preview: .failed(SignInBoard.deniedMessage)) }
        XCTAssertTrue(host.has(SignInBoard.deniedMessage))
        XCTAssertTrue(host.has("Try again"))
        XCTAssertFalse(host.has("Continue with ChatGPT"))
        XCTAssertFalse(host.has("Finishing sign-in"))
    }

    func testManageUsageOpensTheUsagePage() {
        let opened = URLBox()
        let connect = host(SignInBoard.addingApp(), opened: opened) { ConnectChatGPTScreen() }
        connect.press("Manage usage at chatgpt.com/settings/usage")
        XCTAssertEqual(opened.urls.map(\.absoluteString), ["https://chatgpt.com/settings/usage"])

        let provider = host(SignInBoard.app(), opened: opened) {
            ModelsProviderScreen(provider: SignInBoard.chatGPT(), autoload: false)
        }
        provider.press("Manage usage")
        XCTAssertEqual(opened.urls.map(\.absoluteString),
                       ["https://chatgpt.com/settings/usage", "https://chatgpt.com/settings/usage"])
    }

    func testConnectOpenRouterLeadsWithSignInAndKeepsTheKeyFields() {
        let host = host(SignInBoard.addingApp()) { ModelsProviderKeyScreen(mode: .add(SignInBoard.openRouterTemplate)) }
        let labels = host.labels()
        XCTAssertTrue(host.has("Connect with OpenRouter"), "Have: \(labels)")
        XCTAssertTrue(host.has("Creates a key in your OpenRouter account and saves it here."))
        XCTAssertTrue(host.has("Or paste a key"))
        XCTAssertFalse(host.has("Credentials"))
        XCTAssertFalse(host.has("Base URL"), "the preset's base URL isn't asked for")
        XCTAssertTrue(host.has("No key yet"))
        XCTAssertTrue(host.has("Add Provider"))
    }

    func testAKeyOnlyPresetHasNoSignIn() {
        let host = host(SignInBoard.addingApp()) { ModelsProviderKeyScreen(mode: .add(ModelsBoard.templates[0])) }
        XCTAssertFalse(host.labels().contains { $0.hasPrefix("Connect with") })
        XCTAssertTrue(host.has("Credentials"))
        XCTAssertTrue(host.has("Base URL"))
    }

    func testSignedInProviderShowsItsAccount() {
        let host = host(SignInBoard.app()) {
            ModelsProviderScreen(provider: SignInBoard.chatGPT(), discovered: SignInBoard.discovered, autoload: false)
        }
        let labels = host.labels()
        XCTAssertTrue(host.has("Account") && host.has("john@example.com"), "Have: \(labels)")
        XCTAssertTrue(host.has("Paid by") && host.has("Your ChatGPT plan"))
        XCTAssertTrue(labels.contains { $0.contains("Status") && $0.contains("Signed in") })
        XCTAssertTrue(host.has("Sign in again"))
        XCTAssertTrue(host.has("Disconnect"))
        XCTAssertTrue(host.has("2 of 2 models on"))
        XCTAssertFalse(host.has("Continue with ChatGPT"), "a signed-in provider asks for a sign-in")
        XCTAssertFalse(host.has("Remove ChatGPT"), "Disconnect is how a signed-in provider goes")
        XCTAssertFalse(host.has("Edit"), "there is no key to edit")
        XCTAssertFalse(labels.contains { $0.contains("Plan usage") }, "board placeholder text is on the page")
    }

    func testSignedOutProviderAsksForSignIn() {
        let host = host(SignInBoard.app(needsSignIn: true)) {
            ModelsProviderScreen(provider: SignInBoard.chatGPT(needsSignIn: true), autoload: false)
        }
        XCTAssertTrue(host.has("ChatGPT signed this provider out. Sign in again to keep using it."))
        XCTAssertTrue(host.has("Continue with ChatGPT"))
        XCTAssertTrue(host.labels().contains { $0.contains("Status") && $0.contains("Sign in needed") })
    }

    func testDisconnectConfirmsInPlace() {
        let host = host(SignInBoard.app()) {
            ModelsProviderScreen(provider: SignInBoard.chatGPT(), autoload: false)
        }
        host.press("Disconnect")
        XCTAssertTrue(host.has("Disconnect ChatGPT?"))
        XCTAssertTrue(host.has("Psmith forgets the sign-in and asks ChatGPT to revoke it."))
        XCTAssertTrue(host.has("Sign in again"), "the other row leaves with Disconnect")
        host.press("Cancel")
        XCTAssertFalse(host.has("Disconnect ChatGPT?"))
        XCTAssertTrue(host.has("Disconnect"), "cancel puts the row back")
    }

    func testModelsListRowShowsSignInNeeded() {
        let signedOut = host(SignInBoard.app(needsSignIn: true)) { ModelsSettingsScreen(autoload: false) }
        XCTAssertTrue(signedOut.labels().contains { $0.contains("ChatGPT") && $0.contains("Sign in needed") },
                      "Have: \(signedOut.labels())")

        let signedIn = host(SignInBoard.app()) { ModelsSettingsScreen(autoload: false) }
        XCTAssertTrue(signedIn.labels().contains { $0.contains("ChatGPT") && $0.contains("Signed in") })
        XCTAssertFalse(signedIn.labels().contains { $0.contains("Sign in needed") })
    }

    func testStatusReadsSignInNeededInOrange() {
        let needed = ModelsProviderStatus(SignInBoard.chatGPT(needsSignIn: true), nil)
        XCTAssertEqual(needed.text, "Sign in needed")
        XCTAssertEqual(needed.color, IK.orange)
        let ok = PsmithProviderTestResult(ok: true, errorMessage: "", modelCount: 2, latencyMs: 10)
        XCTAssertEqual(ModelsProviderStatus(SignInBoard.chatGPT(needsSignIn: true), .success(ok)).text, "Sign in needed",
                       "an old passing test hides that the sign-in was rejected")
        XCTAssertEqual(ModelsProviderStatus(SignInBoard.chatGPT(), nil).text, "Signed in")
        XCTAssertEqual(ModelsProviderStatus(ModelsBoard.anthropic, nil).text, "Key saved")
    }
}

/// PsmithKit's loopback listener inside the iOS app. Its own tests run on
/// macOS, and a listener option that is harmless there (`acceptLocalOnly`)
/// makes iOS reset every loopback connection before the listener sees it.
final class ProviderSignInListenerTests: XCTestCase {
    func testTheListenerAcceptsALoopbackConnectionOnIOS() async throws {
        let listener = LoopbackCallbackListener(timeout: 10)
        let port = try await listener.start()
        let url = try XCTUnwrap(URL(string: "http://127.0.0.1:\(port)/auth/callback?code=abc&state=xyz"))
        let (body, response) = try await URLSession(configuration: .ephemeral).data(from: url)
        XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 200)
        XCTAssertTrue(String(decoding: body, as: UTF8.self).contains("return to Psmith"))
        let target = try await listener.waitForCallback()
        XCTAssertEqual(target, "/auth/callback?code=abc&state=xyz")
    }
}

@MainActor
final class URLBox {
    var urls: [URL] = []
}
