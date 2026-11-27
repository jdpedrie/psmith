import Foundation
import Testing
import Connect
@testable import PsmithKit
import PsmithKitTestHarness

/// Layer 1 tests for connecting a provider by signing in. psmithd signs
/// in against the fake provider the harness runs beside it. The fake's
/// behavior is global, so the suite is serialized and every test resets it.
@Suite("Provider sign-in", .serialized)
@MainActor
struct ProviderSignInTests {
    let server: TestPsmithdServer
    let fake: FakeProviderAuth

    init() throws {
        self.server = try TestPsmithdServer.sharedWithProviderAuth()
        self.fake = try #require(server.providerAuth)
    }

    /// Plays the user's browser: loads the authorize address and follows
    /// the redirect, which lands on the loopback listener.
    private final class Browser: @unchecked Sendable {
        private let lock = NSLock()
        private var _opened: [URL] = []
        var opened: [URL] { lock.withLock { _opened } }

        func open(_ url: URL) {
            lock.withLock { _opened.append(url) }
            Task.detached {
                let session = URLSession(configuration: .ephemeral)
                defer { session.finishTasksAndInvalidate() }
                _ = try? await session.data(from: url)
            }
        }

        /// A user who never finishes in the browser.
        func openAndWalkAway(_ url: URL) {
            lock.withLock { _opened.append(url) }
        }
    }

    /// A sign-in that never reaches the listener would otherwise hold a
    /// test for the ten-minute default.
    private static let boundedTimeout: TimeInterval = 15

    private func makeViewModel(_ client: PsmithClient) -> ProvidersViewModel {
        let vm = ProvidersViewModel(client: client)
        vm.providerSignIn.callbackTimeout = Self.boundedTimeout
        return vm
    }

    private func rawConfig(_ client: PsmithClient, providerID: String) async throws -> String {
        var req = Psmith_V1_GetUserModelProviderRequest()
        req.id = providerID
        let resp = await client.modelProviders.client.getUserModelProvider(request: req, headers: [:])
        let msg = try #require(resp.message)
        return String(decoding: msg.provider.config, as: UTF8.self)
    }

    private func waitUntil(_ what: String, _ condition: @MainActor () -> Bool) async throws {
        for _ in 0..<250 {
            if condition() { return }
            try await Task.sleep(nanoseconds: 20_000_000)
        }
        Issue.record("timed out waiting until \(what)")
    }

    private func callbackPort(of authorizeURL: URL) throws -> Int {
        let items = URLComponents(url: authorizeURL, resolvingAgainstBaseURL: false)?.queryItems ?? []
        let redirect = try #require(items.first { $0.name == "redirect_uri" || $0.name == "callback_url" }?.value)
        return try #require(URLComponents(string: redirect)?.port)
    }

    // MARK: - Templates and mapping

    @Test("templates expose sign-in for ChatGPT and OpenRouter, and not for a key-only provider")
    func templatesExposeSignIn() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-tpl")
        let templates = try await client.modelProviders.listTemplates()

        let chatGPT = try #require(templates.first { $0.signIn == "chatgpt" })
        #expect(chatGPT.signInKind == .chatGPT)
        #expect(chatGPT.signInOnly)

        let openRouter = try #require(templates.first { $0.signIn == "openrouter" })
        #expect(openRouter.signInKind == .openRouter)
        #expect(!openRouter.signInOnly)

        let anthropic = try #require(templates.first { $0.catalogProviderID == "anthropic" })
        #expect(anthropic.signIn == nil)
        #expect(anthropic.signInKind == nil)
        #expect(!anthropic.signInOnly)
    }

    @Test("a provider message's sign_in maps to the domain, including needs sign-in")
    func signInMapping() {
        var proto = Psmith_V1_UserModelProvider()
        proto.id = "p1"
        #expect(PsmithUserModelProvider(from: proto).signIn == nil)

        proto.signIn.kind = "chatgpt"
        proto.signIn.accountEmail = "pat@example.com"
        proto.signIn.needsSignIn = true
        proto.signIn.expiresAt = .init(date: Date(timeIntervalSince1970: 1_800_000_000))
        let mapped = PsmithUserModelProvider(from: proto).signIn
        #expect(mapped == PsmithProviderSignIn(
            kind: "chatgpt",
            accountEmail: "pat@example.com",
            needsSignIn: true,
            expiresAt: Date(timeIntervalSince1970: 1_800_000_000)
        ))
        #expect(mapped?.knownKind == .chatGPT)

        var keyless = Psmith_V1_UserModelProvider()
        keyless.signIn.kind = "openrouter"
        let openRouter = PsmithUserModelProvider(from: keyless).signIn
        #expect(openRouter?.accountEmail == nil)
        #expect(openRouter?.expiresAt == nil)
        #expect(openRouter?.needsSignIn == false)
    }

    // MARK: - Repository

    @Test("startProviderSignIn returns the flow, and completeProviderSignIn takes a copied code")
    func repositoryStartAndComplete() async throws {
        try await fake.reset()
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-repo")

        let chatGPT = try await client.modelProviders.startProviderSignIn(
            kind: .chatGPT,
            redirectURI: "http://127.0.0.1:45871/auth/callback"
        )
        #expect(!chatGPT.flowID.isEmpty)
        #expect(chatGPT.redirectURI == "http://127.0.0.1:45871/auth/callback")
        #expect(chatGPT.authorizeURL.absoluteString.hasPrefix(fake.baseURL.absoluteString + "/chatgpt/authorize?"))
        let expiry = try #require(chatGPT.expiresAt)
        #expect(abs(expiry.timeIntervalSinceNow - 600) < 30)

        // With no redirect address OpenRouter shows the code for copying;
        // the fake's page is that code as JSON.
        let openRouter = try await client.modelProviders.startProviderSignIn(kind: .openRouter, redirectURI: "")
        #expect(openRouter.flowID != chatGPT.flowID)
        let (page, _) = try await URLSession.shared.data(from: openRouter.authorizeURL)
        let code = try #require((try JSONSerialization.jsonObject(with: page) as? [String: String])?["code"])

        let provider = try await client.modelProviders.completeProviderSignIn(flowID: openRouter.flowID, callback: code)
        #expect(provider.signIn?.kind == "openrouter")
        #expect(try await client.modelProviders.list().map(\.id) == [provider.id])

        // A flow completes once.
        await #expect(throws: PsmithError.self) {
            _ = try await client.modelProviders.completeProviderSignIn(flowID: openRouter.flowID, callback: code)
        }
    }

    @Test("startProviderSignIn with providerID refuses a provider that wasn't signed in")
    func repositoryStartRejectsKeyProvider() async throws {
        try await fake.reset()
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-key")
        let (keyed, _) = try await Fixtures.seedFakeProvider(client: client)
        await #expect(throws: PsmithError.self) {
            _ = try await client.modelProviders.startProviderSignIn(
                kind: .chatGPT,
                redirectURI: "http://127.0.0.1:45872/auth/callback",
                providerID: keyed.id
            )
        }
    }

    // MARK: - Coordinator, end to end

    @Test("OpenRouter sign-in creates a provider with sign-in kind openrouter")
    func openRouterEndToEnd() async throws {
        try await fake.reset()
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-or")
        let vm = makeViewModel(client)
        await vm.load()
        let coordinator = vm.providerSignIn
        #expect(coordinator.state == .idle)

        let browser = Browser()
        var stateWhenOpened: ProviderSignInState?
        let provider = try await coordinator.signIn(kind: .openRouter) { url in
            stateWhenOpened = coordinator.state
            browser.open(url)
        }

        #expect(provider.signIn?.kind == "openrouter")
        #expect(provider.signIn?.knownKind == .openRouter)
        #expect(provider.signIn?.accountEmail == nil)
        #expect(provider.signIn?.needsSignIn == false)
        #expect(provider.presetID == "openrouter")
        #expect(provider.type == "openai-compatible")

        let opened = try #require(browser.opened.first)
        #expect(browser.opened.count == 1)
        #expect(opened.absoluteString.hasPrefix(fake.baseURL.absoluteString + "/openrouter/auth?"))
        #expect(stateWhenOpened == .waiting(authorizeURL: opened))
        let callback = URLComponents(url: opened, resolvingAgainstBaseURL: false)?
            .queryItems?.first { $0.name == "callback_url" }?.value
        #expect(callback?.hasPrefix("http://localhost:") == true)
        #expect(callback?.hasSuffix("/auth/callback") == true)

        #expect(coordinator.state == .idle)
        #expect(coordinator.activeKind == .openRouter)
        // The view model's list was reloaded before signIn returned.
        #expect(vm.providers.map(\.id) == [provider.id])
        #expect(vm.providers.first?.signIn?.kind == "openrouter")

        let config = try await rawConfig(client, providerID: provider.id)
        // OpenRouter's sign-in returns an ordinary key, which clients see as
        // they see a pasted one. Only the sign-in bookkeeping is withheld.
        #expect(config.contains("sk-or-v1"))
        #expect(!config.contains("oauth"))

        // The listener is gone once the sign-in lands.
        let port = try callbackPort(of: opened)
        try await waitUntil("the callback port closes") { !tcpProbe(host: "127.0.0.1", port: port) }
    }

    @Test("ChatGPT sign-in creates a provider with the account's email and no token material")
    func chatGPTEndToEnd() async throws {
        try await fake.reset()
        try await fake.control(.init(sub: "user-sam", email: "sam@example.com"))
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-gpt")
        let vm = makeViewModel(client)
        let browser = Browser()

        let provider = try await vm.providerSignIn.signIn(kind: .chatGPT, openURL: browser.open)

        let signIn = try #require(provider.signIn)
        #expect(signIn.kind == "chatgpt")
        #expect(signIn.knownKind == .chatGPT)
        #expect(signIn.accountEmail == "sam@example.com")
        #expect(!signIn.needsSignIn)
        let expiry = try #require(signIn.expiresAt)
        #expect(abs(expiry.timeIntervalSinceNow - 3600) < 60)
        #expect(provider.presetID == "chatgpt")

        // ChatGPT takes only the literal loopback address.
        let opened = try #require(browser.opened.first)
        let redirect = URLComponents(url: opened, resolvingAgainstBaseURL: false)?
            .queryItems?.first { $0.name == "redirect_uri" }?.value
        #expect(redirect?.hasPrefix("http://127.0.0.1:") == true)
        #expect(redirect?.hasSuffix("/auth/callback") == true)

        let config = try await rawConfig(client, providerID: provider.id)
        #expect(config.contains("chatgpt"))
        for secret in ["oauth", "api_key", "refresh", "access-", "id_token", "client_id"] {
            #expect(!config.contains(secret), "config carries \(secret): \(config)")
        }
        #expect(vm.providerSignIn.state == .idle)
        #expect(vm.providers.map(\.id) == [provider.id])
    }

    @Test("signing in again with providerID updates the same provider")
    func signInAgainUpdates() async throws {
        try await fake.reset()
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-again")
        let vm = makeViewModel(client)
        let browser = Browser()

        let first = try await vm.providerSignIn.signIn(kind: .chatGPT, openURL: browser.open)
        let firstExpiry = try #require(first.signIn?.expiresAt)

        // A longer-lived token the second time shows the stored sign-in
        // was replaced, not just returned.
        try await fake.control(.init(expiresIn: 3 * 3600))
        let second = try await vm.providerSignIn.signIn(kind: .chatGPT, providerID: first.id, openURL: browser.open)

        #expect(second.id == first.id)
        #expect(vm.providerSignIn.activeProviderID == first.id)
        let secondExpiry = try #require(second.signIn?.expiresAt)
        #expect(secondExpiry.timeIntervalSince(firstExpiry) > 3600)
        #expect(vm.providers.map(\.id) == [first.id])
        #expect(vm.providers.first?.signIn?.expiresAt == secondExpiry)
        #expect(try await client.modelProviders.list().count == 1)

        // Without providerID the same sign-in makes a second provider.
        let third = try await vm.providerSignIn.signIn(kind: .chatGPT, openURL: browser.open)
        #expect(third.id != first.id)
        #expect(vm.providers.count == 2)
    }

    @Test("the user cancelling at the provider fails with the server's message and creates nothing")
    func deniedAtProvider() async throws {
        try await fake.reset()
        try await fake.control(.init(denyAuthorize: true))
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-deny")
        let vm = makeViewModel(client)
        let browser = Browser()

        await #expect(throws: PsmithError.self) {
            _ = try await vm.providerSignIn.signIn(kind: .chatGPT, openURL: browser.open)
        }
        #expect(vm.providerSignIn.state == .failed("the sign-in was cancelled"))
        #expect(vm.providers.isEmpty)
        #expect(try await client.modelProviders.list().isEmpty)

        // cancel() clears the failure.
        vm.providerSignIn.cancel()
        #expect(vm.providerSignIn.state == .idle)
    }

    @Test("plan usage declined fails with the server's message and creates nothing")
    func planUsageDeclined() async throws {
        try await fake.reset()
        try await fake.control(.init(grantPlanScope: false))
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-plan")
        let coordinator = ProviderSignInCoordinator(client: client, callbackTimeout: Self.boundedTimeout)
        let browser = Browser()

        await #expect(throws: PsmithError.self) {
            _ = try await coordinator.signIn(kind: .chatGPT, openURL: browser.open)
        }
        #expect(coordinator.state == .failed(
            "ChatGPT signed you in but didn't grant plan usage; this account or plan may not be eligible"
        ))
        #expect(try await client.modelProviders.list().isEmpty)
    }

    @Test("cancel() while waiting returns to idle, frees the port and creates nothing")
    func cancelWhileWaiting() async throws {
        try await fake.reset()
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-cancel")
        let coordinator = ProviderSignInCoordinator(client: client, callbackTimeout: Self.boundedTimeout)
        let browser = Browser()

        let run = Task { try await coordinator.signIn(kind: .chatGPT, openURL: browser.openAndWalkAway) }
        try await waitUntil("the coordinator is waiting") {
            if case .waiting = coordinator.state { return true } else { return false }
        }
        let opened = try #require(browser.opened.first)
        #expect(coordinator.state == .waiting(authorizeURL: opened))
        #expect(coordinator.state.isInProgress)
        let port = try callbackPort(of: opened)
        #expect(tcpProbe(host: "127.0.0.1", port: port))

        coordinator.cancel()
        #expect(coordinator.state == .idle)
        // Checked before the run is awaited: the port must close because
        // of cancel(), not because the run ended some other way.
        try await waitUntil("the callback port closes") { !tcpProbe(host: "127.0.0.1", port: port) }
        await #expect(throws: CancellationError.self) { _ = try await run.value }
        #expect(coordinator.state == .idle)
        #expect(try await client.modelProviders.list().isEmpty)
    }

    @Test("a callback that never arrives fails with a timed-out message")
    func callbackTimesOut() async throws {
        try await fake.reset()
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-timeout")
        let coordinator = ProviderSignInCoordinator(client: client, callbackTimeout: 0.5)
        let browser = Browser()

        await #expect(throws: LoopbackCallbackError.timedOut) {
            _ = try await coordinator.signIn(kind: .openRouter, openURL: browser.openAndWalkAway)
        }
        #expect(coordinator.state == .failed("The sign-in wasn't finished in time. Start it again."))
        #expect(!coordinator.state.isInProgress)
    }

    @Test("a new signIn supersedes the one in progress")
    func newSignInSupersedes() async throws {
        try await fake.reset()
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "psi-super")
        let coordinator = ProviderSignInCoordinator(client: client, callbackTimeout: Self.boundedTimeout)
        let abandoned = Browser()
        let browser = Browser()

        let first = Task { try await coordinator.signIn(kind: .chatGPT, openURL: abandoned.openAndWalkAway) }
        try await waitUntil("the first sign-in is waiting") {
            if case .waiting = coordinator.state { return true } else { return false }
        }
        let firstPort = try callbackPort(of: try #require(abandoned.opened.first))

        let provider = try await coordinator.signIn(kind: .openRouter, openURL: browser.open)
        #expect(provider.signIn?.kind == "openrouter")
        // Checked before the first run is awaited, so it is the new
        // signIn that closed the abandoned listener.
        try await waitUntil("the first callback port closes") { !tcpProbe(host: "127.0.0.1", port: firstPort) }
        await #expect(throws: CancellationError.self) { _ = try await first.value }
        #expect(coordinator.state == .idle)
        #expect(coordinator.activeKind == .openRouter)
    }
}
