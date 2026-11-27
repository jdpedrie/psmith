import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
import PsmithKit
import PsmithUI

/// Plays the user in a browser: fetches the provider's sign-in page and
/// follows its redirects, which ends on the app's loopback listener.
@MainActor
final class FakeSignInBrowser: ProviderSignInBrowser {
    enum Mode {
        /// Loads the page, as a user who approves at once.
        case loads
        /// Shows the page and does nothing, as a user still reading it.
        case stalls
    }

    var mode = Mode.loads
    private(set) var opened: [URL] = []
    private(set) var closes = 0
    var isOpen: Bool { onUserClose != nil }
    /// Where the last page load ended, or why it didn't, for failure messages.
    private(set) var lastLoad = "nothing loaded"
    private var onUserClose: (@MainActor () -> Void)?

    func open(_ url: URL, onUserClose: @escaping @MainActor () -> Void) -> Bool {
        opened.append(url)
        self.onUserClose = onUserClose
        if mode == .loads {
            Task {
                do {
                    let (_, response) = try await URLSession(configuration: .ephemeral).data(from: url)
                    lastLoad = "ended at \(response.url?.absoluteString ?? "?") with \((response as? HTTPURLResponse)?.statusCode ?? 0)"
                } catch {
                    lastLoad = "failed: \(error)"
                }
            }
        }
        return true
    }

    func close() {
        if onUserClose != nil { closes += 1 }
        onUserClose = nil
    }

    /// The user closes the browser without finishing.
    func userCloses() {
        let ended = onUserClose
        onUserClose = nil
        ended?()
    }
}

/// Connecting a provider by signing in, end to end: the real screens, the
/// real coordinator and loopback listener, psmithd, and the stand-in
/// providers (`cmd/fake-provider-auth`) psmithd is pointed at. Only the
/// browser is played.
@MainActor
final class ProviderSignInE2ETests: E2ETestCase {
    private var auth: URL!
    private var client: PsmithClient?
    private let browser = FakeSignInBrowser()

    override func tearDown() async throws {
        if auth != nil {
            try? await control(["deny_authorize": false, "grant_plan_scope": true, "refresh_error": "", "expires_in": 3600])
        }
        if let client { await removeSignedIn(client) }
        try await super.tearDown()
    }

    // MARK: Support

    private func start() async throws -> (AppModel, ConversationsModel) {
        guard let raw = ProcessInfo.processInfo.environment["PSMITH_E2E_PROVIDER_AUTH"], let url = URL(string: raw) else {
            throw XCTSkip("PSMITH_E2E_PROVIDER_AUTH not set; run `make ios-e2e`")
        }
        auth = url
        let (app, convos, _) = try await signedIn()
        client = app.client
        // A redirect that never comes should fail the test, not hold it
        // for the ten minutes a person gets.
        app.providers.providerSignIn.callbackTimeout = 20
        try await control(["deny_authorize": false, "grant_plan_scope": true, "refresh_error": "", "expires_in": 3600])
        // Every test shares one account, and each preset can be added once.
        await removeSignedIn(app.client)
        await app.providers.load()
        await app.providers.loadTemplates()
        return (app, convos)
    }

    private func removeSignedIn(_ client: PsmithClient) async {
        for p in await signedIn(client) { try? await client.modelProviders.delete(id: p.id) }
    }

    /// The providers the sign-in presets made, as the server lists them.
    private func signedIn(_ client: PsmithClient) async -> [PsmithUserModelProvider] {
        ((try? await client.modelProviders.listFromServer()) ?? [])
            .filter { $0.presetID == "chatgpt" || $0.presetID == "openrouter" }
    }

    /// Changes how the stand-in provider answers, and returns its state
    /// and counters.
    @discardableResult
    private func control(_ change: [String: Any]? = nil) async throws -> [String: Any] {
        var req = URLRequest(url: auth.appendingPathComponent("control"))
        if let change {
            req.httpMethod = "POST"
            req.httpBody = try JSONSerialization.data(withJSONObject: change)
        }
        let (data, _) = try await URLSession.shared.data(for: req)
        return (try JSONSerialization.jsonObject(with: data) as? [String: Any]) ?? [:]
    }

    @discardableResult
    private func page<V: View>(_ app: AppModel, _ convos: ConversationsModel, @ViewBuilder _ v: () -> V) -> UIWindow {
        mount(E2EPushed(v).environment(\.providerSignInBrowser, browser), app: app, convos: convos)
    }

    private func has(_ label: String) -> Bool { labels().contains(label) }

    private func has(containing parts: String...) -> Bool {
        labels().contains { label in parts.allSatisfy(label.contains) }
    }

    /// A ChatGPT provider signed in through the coordinator, as a screen
    /// would, for tests that start from one.
    private func connectChatGPT(_ app: AppModel) async throws -> PsmithUserModelProvider {
        let outcome = await app.providers.providerSignIn.run(kind: .chatGPT, in: browser)
        guard case .signedIn(let provider) = outcome else {
            throw XCTSkip("couldn't sign in to the stand-in ChatGPT: \(outcome), \(app.providers.providerSignIn.state)")
        }
        return provider
    }

    // MARK: OpenRouter

    func testConnectOpenRouterEndsWithTheProviderInTheModelsList() async throws {
        let (app, convos) = try await start()
        let w = page(app, convos) { ModelsSettingsScreen() }
        await press("Add Provider", timeout: 10)
        await waitFor("Add Provider never pushed") { E2ETimeline.navigationDepth(w) == 3 }
        await press(containing: "Sign in or paste a key")
        await waitFor("the OpenRouter page never pushed") { E2ETimeline.navigationDepth(w) == 4 }
        await press("Connect with OpenRouter")

        var made: PsmithUserModelProvider?
        await eventually("the server never got an OpenRouter provider") {
            made = await self.signedIn(app.client).first { $0.presetID == "openrouter" }
            return made != nil
        }
        XCTAssertEqual(browser.opened.count, 1)
        XCTAssertTrue(browser.opened.first?.path.hasSuffix("/openrouter/auth") ?? false, "opened \(browser.opened)")
        await waitFor("the browser was left open") { !self.browser.isOpen }
        XCTAssertEqual(browser.closes, 1)
        XCTAssertNil(made?.signIn?.accountEmail)

        await waitFor("the flow didn't end on the Models list") { E2ETimeline.navigationDepth(w) == 2 }
        await waitFor("the Models list doesn't show OpenRouter") { self.has(containing: "OpenRouter", "Key saved") }
        await waitFor("the OpenRouter page is still up") { !self.has("Connect with OpenRouter") }
    }

    // MARK: ChatGPT

    func testContinueWithChatGPTEndsOnTheSignedInProvider() async throws {
        let (app, convos) = try await start()
        let w = page(app, convos) { ModelsSettingsScreen() }
        await press("Add Provider", timeout: 10)
        await waitFor("Add Provider never pushed") { E2ETimeline.navigationDepth(w) == 3 }
        await press(containing: "Uses your Plus or Pro plan")
        await waitFor("the ChatGPT page never pushed") { E2ETimeline.navigationDepth(w) == 4 }
        await press("Continue with ChatGPT")

        await waitFor("the page never became the signed-in provider. The browser \(browser.lastLoad)") {
            self.has("pat@example.com") && self.has(containing: "Status", "Signed in")
        }
        XCTAssertTrue(has("Sign in again"))
        XCTAssertTrue(has("Disconnect"))
        XCTAssertFalse(has("Continue with ChatGPT"))
        XCTAssertTrue(browser.opened.first?.path.hasSuffix("/chatgpt/authorize") ?? false, "opened \(browser.opened)")
        XCTAssertFalse(browser.isOpen, "the browser was left open")
        XCTAssertEqual(browser.closes, 1)

        let onServer = await signedIn(app.client)
        XCTAssertEqual(onServer.map(\.presetID), ["chatgpt"])
        XCTAssertEqual(onServer.first?.signIn?.kind, "chatgpt")
        XCTAssertEqual(onServer.first?.signIn?.accountEmail, "pat@example.com")
        XCTAssertEqual(onServer.first?.signIn?.needsSignIn, false)
        XCTAssertEqual(app.providers.providerSignIn.state, .idle)
    }

    func testADeniedSignInShowsTheMessageAndTryAgain() async throws {
        let (app, convos) = try await start()
        try await control(["deny_authorize": true])
        page(app, convos) { ConnectChatGPTScreen() }
        await press("Continue with ChatGPT", timeout: 10)

        await waitFor("no Try again after a denied sign-in") { self.has("Try again") }
        guard case .failed(let message) = app.providers.providerSignIn.state else {
            return XCTFail("the coordinator isn't failed: \(app.providers.providerSignIn.state)")
        }
        XCTAssertFalse(message.isEmpty)
        XCTAssertTrue(has(message), "the server's message “\(message)” isn't on the page. Have: \(labels())")
        XCTAssertFalse(has("Continue with ChatGPT"))
        XCTAssertFalse(browser.isOpen, "the browser was left open")
        let none = await signedIn(app.client)
        XCTAssertTrue(none.isEmpty, "a denied sign-in made a provider")

        // The user allows it the second time.
        try await control(["deny_authorize": false])
        await press("Try again")
        await waitFor("Try again didn't sign in") { self.has(containing: "Status", "Signed in") }
        XCTAssertEqual(browser.opened.count, 2)
    }

    func testClosingTheBrowserWhileWaitingReturnsToTheIdlePage() async throws {
        let (app, convos) = try await start()
        browser.mode = .stalls
        page(app, convos) { ConnectChatGPTScreen() }
        await press("Continue with ChatGPT", timeout: 10)

        await waitFor("the sign-in never reached the browser") {
            if case .waiting = app.providers.providerSignIn.state { return self.browser.isOpen }
            return false
        }
        await waitFor("the waiting page still offers the button") {
            self.has("Finishing sign-in") && !self.has("Continue with ChatGPT")
        }

        browser.userCloses()
        await waitFor("closing the browser didn't cancel the sign-in") { app.providers.providerSignIn.state == .idle }
        await waitFor("the page didn't go back to idle") {
            self.has("Continue with ChatGPT") && !self.has("Finishing sign-in") && !self.has("Try again")
        }
        let none = await signedIn(app.client)
        XCTAssertTrue(none.isEmpty)
    }

    /// The provider is signed out the way it happens for real: its token
    /// is about to expire, and ChatGPT rejects the refresh the next use
    /// triggers with `invalid_grant`.
    func testSignInAgainOnASignedOutProvider() async throws {
        let (app, convos) = try await start()
        try await control(["expires_in": 1, "refresh_error": "invalid_grant"])
        let provider = try await connectChatGPT(app)
        _ = try? await app.client.modelProviders.discoverModels(providerID: provider.id)
        await eventually("the rejected refresh never marked the provider signed out") {
            _ = try? await app.client.modelProviders.discoverModels(providerID: provider.id)
            return await self.signedIn(app.client).first?.signIn?.needsSignIn == true
        }
        try await control(["expires_in": 3600, "refresh_error": ""])
        await app.providers.load()
        let opensBefore = browser.opened.count

        let w = page(app, convos) { ModelsSettingsScreen() }
        await waitFor("the list row doesn't say a sign-in is needed", timeout: 10) {
            self.has(containing: "ChatGPT", "Sign in needed")
        }
        await press(containing: "Sign in needed")
        await waitFor("the provider never pushed") { E2ETimeline.navigationDepth(w) == 3 }
        await waitFor("the signed-out page doesn't ask for a sign-in") {
            self.has("ChatGPT signed this provider out. Sign in again to keep using it.")
                && self.has(containing: "Status", "Sign in needed")
        }

        await press("Sign in again")
        await waitFor("the page still asks for a sign-in") {
            self.has(containing: "Status", "Signed in") && !self.has("Continue with ChatGPT")
        }
        XCTAssertEqual(browser.opened.count, opensBefore + 1)
        let onServer = await signedIn(app.client)
        XCTAssertEqual(onServer.map(\.id), [provider.id], "signing in again made a second provider")
        XCTAssertEqual(onServer.first?.signIn?.needsSignIn, false)
    }

    func testTheSignedOutCardSignsInAgain() async throws {
        let (app, convos) = try await start()
        try await control(["expires_in": 1, "refresh_error": "invalid_grant"])
        let provider = try await connectChatGPT(app)
        await eventually("the rejected refresh never marked the provider signed out") {
            _ = try? await app.client.modelProviders.discoverModels(providerID: provider.id)
            return await self.signedIn(app.client).first?.signIn?.needsSignIn == true
        }
        try await control(["expires_in": 3600, "refresh_error": ""])
        await app.providers.load()
        let signedOut = try XCTUnwrap(app.providers.providers.first { $0.id == provider.id })

        page(app, convos) { ModelsProviderScreen(provider: signedOut) }
        await press("Continue with ChatGPT", timeout: 10)
        await eventually("the card's button didn't sign the provider in") {
            await self.signedIn(app.client).first?.signIn?.needsSignIn == false
        }
        await waitFor("the card stayed after signing in") { !self.has("Continue with ChatGPT") }
    }

    func testDisconnectRemovesTheProvider() async throws {
        let (app, convos) = try await start()
        let provider = try await connectChatGPT(app)
        let revokedBefore = (try await control()["revoked"] as? [Any])?.count ?? 0

        page(app, convos) { ModelsProviderScreen(provider: provider) }
        await press("Disconnect", timeout: 10)
        await waitFor("Disconnect didn't ask first") { self.has("Disconnect ChatGPT?") }
        let still = await signedIn(app.client)
        XCTAssertEqual(still.map(\.id), [provider.id], "the first tap already disconnected")

        await press("Disconnect")
        await eventually("the server still has the provider") { await self.signedIn(app.client).isEmpty }
        await waitFor("the app still lists the provider") { !app.providers.providers.contains { $0.id == provider.id } }
        let revoked = (try await control()["revoked"] as? [Any])?.count ?? 0
        XCTAssertEqual(revoked, revokedBefore + 1, "ChatGPT wasn't asked to revoke the sign-in")
    }

    // MARK: The system browser

    /// The real sign-in sheet against the stand-in provider: the sheet's
    /// page is redirected to http://127.0.0.1, and the listener in the app
    /// has to get it while the sheet is up. Run as a private session, which
    /// differs from the app's only in skipping the system's consent prompt
    /// and Safari's cookies.
    func testTheSystemSignInSheetReachesTheLoopbackListener() async throws {
        let (app, convos) = try await start()
        page(app, convos) { Color.clear }
        let sheet = AuthSessionBrowser()
        sheet.ephemeral = true
        let outcome = await app.providers.providerSignIn.run(kind: .chatGPT, in: sheet)
        guard case .signedIn(let provider) = outcome else {
            return XCTFail("the sheet's redirect never reached the listener: \(outcome), \(app.providers.providerSignIn.state)")
        }
        XCTAssertEqual(provider.signIn?.accountEmail, "pat@example.com")
        // Closed by the app, so the sheet's own completion must stay quiet.
        await spin(1.5)
        XCTAssertEqual(app.providers.providerSignIn.state, .idle)
    }
}
