import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The stand-in for OpenRouter's and ChatGPT's sign-in pages that
/// `scripts/mac-e2e.sh` starts (cmd/fake-provider-auth) and points psmithd at.
enum FakeProviderAuthE2E {
    static let base = ProcessInfo.processInfo.environment["PSMITH_E2E_PROVIDER_AUTH"].flatMap(URL.init(string:))
    static let enabled = MacE2E.enabled && base != nil

    /// What a freshly started fake does.
    static var defaults: [String: Any] { [
        "sub": "user-1", "email": "pat@example.com", "grant_plan_scope": true,
        "deny_authorize": false, "refresh_error": "", "expires_in": 3600,
    ] }

    static func control(_ behavior: [String: Any]) async throws {
        var request = URLRequest(url: base!.appendingPathComponent("control"))
        request.httpMethod = "POST"
        request.httpBody = try JSONSerialization.data(withJSONObject: behavior)
        let (_, response) = try await URLSession.shared.data(for: request)
        try #require((response as? HTTPURLResponse)?.statusCode == 200, "the fake refused \(behavior)")
    }

    static func status() async throws -> [String: Any] {
        let (data, _) = try await URLSession.shared.data(from: base!.appendingPathComponent("control"))
        return (try JSONSerialization.jsonObject(with: data) as? [String: Any]) ?? [:]
    }
}

/// Plays the user's browser for a sign-in: loads the address the app
/// opens and follows the redirect onto the app's loopback listener. Only
/// the fake's own addresses are loaded; anything else is just recorded.
@MainActor
final class FakeBrowser {
    /// False for a user who never finishes in the browser.
    var follows = true
    private(set) var opened: [URL] = []

    func open(_ url: URL) {
        opened.append(url)
        guard follows, let base = FakeProviderAuthE2E.base, url.host == base.host, url.port == base.port else { return }
        Task.detached {
            let session = URLSession(configuration: .ephemeral)
            defer { session.finishTasksAndInvalidate() }
            _ = try? await session.data(from: url)
        }
    }
}

extension MacE2E {
    /// Settings on the Models pane, with `browser` standing in for the
    /// system's: nothing here may reach the real one.
    func mountModels(browser: FakeBrowser) async {
        navigator.settingsCategory = .models
        navigator.settingsProviderTab = .models
        await mountWindow(
            SettingsView(providersModel: app.providers, profilesModel: app.profiles, mcpServersModel: app.mcpServers)
                .environment(\.fontScale, sharedAppPreferences.fontScale)
                .environment(\.openURL, OpenURLAction { url in
                    MainActor.assumeIsolated { browser.open(url) }
                    return .handled
                }),
            size: CGSize(width: 1052, height: 720))
    }

    /// Providers a sign-in made, on the server.
    func signedInProviders() async throws -> [PsmithUserModelProvider] {
        try await app.client.modelProviders.listFromServer().filter { $0.presetID == "chatgpt" || $0.presetID == "openrouter" }
    }

    func chatGPTProvider() async throws -> PsmithUserModelProvider? {
        try await signedInProviders().first { $0.presetID == "chatgpt" }
    }

    func removeSignedInProviders() async {
        for p in (try? await signedInProviders()) ?? [] { try? await app.client.modelProviders.delete(id: p.id) }
        await app.providers.load()
    }

    /// A ChatGPT provider, signed in the way the app does it but without
    /// the window: the coordinator, the fake's pages, the server.
    func seedChatGPT(_ browser: FakeBrowser) async throws -> PsmithUserModelProvider {
        try await app.providers.providerSignIn.signIn(kind: .chatGPT, openURL: { browser.open($0) })
    }

    /// Runs `body` against a fake in its default state and an account
    /// with no signed-in providers, and leaves both that way.
    static func runSignIn(_ body: (MacE2E, FakeBrowser) async throws -> Void) async throws {
        try await run { e in
            try await FakeProviderAuthE2E.control(FakeProviderAuthE2E.defaults)
            await e.removeSignedInProviders()
            try await e.withCleanup({
                e.app.providers.providerSignIn.cancel()
                await e.removeSignedInProviders()
                try? await FakeProviderAuthE2E.control(FakeProviderAuthE2E.defaults)
            }) {
                try await body(e, FakeBrowser())
            }
        }
    }

    func openAddProvider(tile: String) async {
        await press("Add provider…")
        await waitForLabel("Add a provider")
        await pressFirst(tile)
    }
}

/// Connecting a provider by signing in, clicked through in the real
/// Settings window against a real psmithd and the stand-in providers.
@Suite(.serialized, .enabled(if: FakeProviderAuthE2E.enabled))
@MainActor
struct ProviderSignInE2ETests {
    private var coordinator: (MacE2E) -> ProviderSignInCoordinator { { $0.app.providers.providerSignIn } }

    @Test func connectWithOpenRouterAddsAKeyProvider() async throws {
        try await MacE2E.runSignIn { e, browser in
            await e.mountModels(browser: browser)
            await e.openAddProvider(tile: "OpenRouter")
            await e.waitForLabel("Connect with OpenRouter")
            #expect(e.labeledField("API key") != nil, "OpenRouter keeps its key form under the sign-in")

            await e.press("Connect with OpenRouter")
            await e.eventually("no OpenRouter provider reached the server") {
                try await e.signedInProviders().contains { $0.presetID == "openrouter" }
            }
            #expect(browser.opened.count == 1)
            await e.waitFor("the new provider isn't in the list and selected") {
                MacE2E.isSelectedNode(e.firstElement("OpenRouter")) && e.hasLabel("Connection") && !e.hasLabel("Add a provider")
            }

            // It is an ordinary key provider from here on.
            await e.press("Connection")
            await e.waitForLabel("Delete provider")
            #expect(e.labeledField("Name")?.stringValue == "OpenRouter")
            #expect(!e.hasLabel("Sign in again"))
        }
    }

    @Test func continueWithChatGPTLandsOnTheSignedInProvider() async throws {
        try await MacE2E.runSignIn { e, browser in
            await e.mountModels(browser: browser)
            await e.openAddProvider(tile: "ChatGPT")
            await e.waitForLabel("Continue with ChatGPT")
            #expect(e.labeledField("API key") == nil, "ChatGPT has no key to paste")
            #expect(!e.hasLabel("Add Provider"))

            await e.press("Continue with ChatGPT")
            await e.eventually("no ChatGPT provider reached the server") {
                try await e.chatGPTProvider()?.signIn?.accountEmail == "pat@example.com"
            }
            await e.waitFor("the signed-in provider isn't the one showing") {
                MacE2E.isSelectedNode(e.firstElement("ChatGPT")) && e.hasLabel("Connection") && !e.hasLabel("Add a provider")
            }
            #expect(e.window?.sheets.isEmpty == true)

            await e.press("Connection")
            await e.waitForLabel("pat@example.com")
            await e.waitForLabel("Signed in. Psmith renews it automatically.")
            #expect(e.hasLabel("Sign in again"))
            #expect(e.labeledField("API key") == nil)
            #expect(!e.hasLabel("Delete provider"))
        }
    }

    @Test func cancelWhileWaitingBringsTheButtonBack() async throws {
        try await MacE2E.runSignIn { e, browser in
            browser.follows = false
            await e.mountModels(browser: browser)
            await e.openAddProvider(tile: "ChatGPT")
            await e.press("Continue with ChatGPT")
            await e.waitForLabel("Waiting for ChatGPT in your browser…")
            #expect(!e.hasLabel("Continue with ChatGPT"))
            await e.waitFor("the browser was never opened") { browser.opened.count == 1 }

            await e.press("Open it again")
            await e.waitFor("Open it again didn't reopen the same page") {
                browser.opened.count == 2 && browser.opened[0] == browser.opened[1]
            }
            #expect(browser.opened[0].path.hasSuffix("/chatgpt/authorize"))

            await e.pressNext("Cancel", after: "Open it again")
            await e.waitForLabel("Continue with ChatGPT")
            #expect(coordinator(e).state == .idle)
            #expect(!e.hasLabel("Waiting for ChatGPT in your browser…"))
            #expect(e.hasLabel("Add a provider"), "cancelling the sign-in is not leaving the page")
            let left = try await e.chatGPTProvider()
            #expect(left == nil)
        }
    }

    @Test func aDeniedSignInShowsTheMessageInline() async throws {
        try await MacE2E.runSignIn { e, browser in
            try await FakeProviderAuthE2E.control(["deny_authorize": true])
            await e.mountModels(browser: browser)
            await e.openAddProvider(tile: "ChatGPT")
            await e.press("Continue with ChatGPT")
            await e.waitFor("the sign-in never failed") {
                if case .failed = coordinator(e).state { return true }
                return false
            }
            guard case .failed(let message) = coordinator(e).state else { return }
            #expect(!message.isEmpty)
            await e.waitForLabel(message)
            #expect(e.hasLabel("Add a provider"))
            #expect(e.hasLabel("Continue with ChatGPT"), "the button is back to try again")
            #expect(e.window?.sheets.isEmpty == true)
            let left = try await e.chatGPTProvider()
            #expect(left == nil)

            // Picking another service drops the failure.
            await e.pressFirst("OpenRouter")
            await e.waitForLabel("Connect with OpenRouter")
            #expect(!e.hasLabel(message))
            #expect(coordinator(e).state == .idle)
        }
    }

    @Test func signInAgainOnASignedOutProvider() async throws {
        try await MacE2E.runSignIn { e, browser in
            // Signed out the way it happens: a token about to expire, and
            // a refresh the provider rejects for good when it is next used.
            try await FakeProviderAuthE2E.control(["expires_in": 60, "refresh_error": "invalid_grant"])
            let seeded = try await e.seedChatGPT(browser)
            _ = try? await e.app.client.modelProviders.discoverModels(providerID: seeded.id)
            await e.app.providers.load()
            try #require(e.app.providers.providers.first { $0.id == seeded.id }?.signIn?.needsSignIn == true,
                         "the server never marked the provider signed out")
            try await FakeProviderAuthE2E.control(FakeProviderAuthE2E.defaults)
            let opensBefore = browser.opened.count

            await e.mountModels(browser: browser)
            await e.waitFor("the list row doesn't say sign in is needed") {
                e.firstElement("ChatGPT").map(MacE2E.name)?.contains("Sign in needed") == true
            }
            await e.pressFirst("ChatGPT")
            await e.waitForLabel(containing: "signed this provider out")
            #expect(e.hasLabel("Sign in needed"))
            #expect(!e.hasLabel("Test"))

            await e.press("Continue with ChatGPT")
            await e.eventually("the provider is still signed out on the server") {
                let p = try await e.chatGPTProvider()
                return p?.id == seeded.id && p?.signIn?.needsSignIn == false
            }
            #expect(browser.opened.count == opensBefore + 1)
            await e.waitFor("the notice is still up") { !e.hasLabel(containing: "signed this provider out") }
            await e.waitFor("the list row still says sign in is needed") {
                e.firstElement("ChatGPT").map(MacE2E.name)?.contains("Sign in needed") == false
            }
            let count = try await e.signedInProviders().count
            #expect(count == 1, "signing in again must not add a provider")
            await e.press("Connection")
            await e.waitForLabel("Signed in. Psmith renews it automatically.")
        }
    }

    @Test func signInAgainFromTheConnectionTabKeepsTheProvider() async throws {
        try await MacE2E.runSignIn { e, browser in
            let seeded = try await e.seedChatGPT(browser)
            let firstExpiry = try #require(seeded.signIn?.expiresAt)
            try await FakeProviderAuthE2E.control(["expires_in": 3 * 3600])

            await e.mountModels(browser: browser)
            await e.pressFirst("ChatGPT")
            await e.press("Connection")
            await e.press("Sign in again")
            await e.eventually("the saved sign-in was never replaced") {
                let p = try await e.chatGPTProvider()
                guard p?.id == seeded.id, let expiry = p?.signIn?.expiresAt else { return false }
                return expiry.timeIntervalSince(firstExpiry) > 3600
            }
            let count = try await e.signedInProviders().count
            #expect(count == 1)
            await e.waitFor("the sign-in never settled") { coordinator(e).state == .idle }
            #expect(e.hasLabel("Signed in. Psmith renews it automatically."))
        }
    }

    @Test func disconnectConfirmsInPlaceThenRemovesTheProvider() async throws {
        try await MacE2E.runSignIn { e, browser in
            let seeded = try await e.seedChatGPT(browser)
            await e.mountModels(browser: browser)
            await e.pressFirst("ChatGPT")
            await e.press("Connection")

            await e.press("Disconnect")
            await e.waitForLabel("Disconnect ChatGPT?")
            #expect(e.window?.sheets.isEmpty == true)
            #expect(!e.hasLabel("Sign in again"), "the confirmation takes the buttons' row")
            await e.press("Cancel")
            await e.waitForNoLabel("Disconnect ChatGPT?")
            let kept = try await e.chatGPTProvider()
            #expect(kept?.id == seeded.id)

            await e.press("Disconnect")
            await e.waitForLabel("Disconnect ChatGPT?")
            await e.press("Disconnect")
            await e.eventually("the provider is still on the server") { try await e.chatGPTProvider() == nil }
            await e.waitFor("the list still shows the disconnected provider") { e.firstElement("ChatGPT") == nil }
            let revoked = try await FakeProviderAuthE2E.status()["revoked"] as? [String] ?? []
            #expect(!revoked.isEmpty, "the server never asked the provider to revoke the sign-in")
        }
    }
}
