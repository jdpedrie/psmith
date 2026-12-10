import Connect
import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// AccountManager's sign-in, switch, sign-out and remove flows against
/// a live psmithd, and the AppModel paths that need a signed-in server:
/// adopting runs, reconnect reconcile, and pushed provider changes.
/// Session tokens live in memory, the account list in a defaults suite
/// of its own.
@Suite("Accounts and AppModel, live", .serialized)
@MainActor
struct AccountsAndAppModelTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    // MARK: - Helpers

    final class Tokens: @unchecked Sendable {
        private let lock = NSLock()
        private var stores: [UUID: InMemoryTokenStore] = [:]
        func store(for account: Account) -> InMemoryTokenStore {
            lock.lock(); defer { lock.unlock() }
            if let s = stores[account.id] { return s }
            let s = InMemoryTokenStore()
            stores[account.id] = s
            return s
        }
        func token(_ id: UUID) -> String? {
            lock.lock(); defer { lock.unlock() }
            return (try? stores[id]?.load()) ?? nil
        }
    }

    struct Rig {
        let manager: AccountManager
        let store: AccountStore
        let tokens: Tokens
        let defaults: UserDefaults
        let suite: String
    }

    func rig(seed: [Account] = [], activeID: UUID? = nil) -> Rig {
        let suite = "psmith.test.accounts.live.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let store = AccountStore(defaults: defaults)
        if !seed.isEmpty { store.saveAccounts(seed) }
        if let activeID { store.saveActiveID(activeID) }
        let tokens = Tokens()
        let manager = AccountManager(store: store, tokenStoreFactory: { tokens.store(for: $0) })
        return Rig(manager: manager, store: store, tokens: tokens, defaults: defaults, suite: suite)
    }

    /// Stops what bootstrap started and removes the per-account cache
    /// folders AppModel made in Application Support.
    func teardown(_ r: Rig, extra: [UUID] = []) {
        var ids = Set(r.store.loadAccounts().map(\.id)).union(extra)
        for account in r.manager.accounts { ids.insert(account.id) }
        for id in ids {
            if let model = r.manager.appModel(for: id) { stop(model) }
            removeCache(id)
        }
        r.defaults.removePersistentDomain(forName: r.suite)
    }

    func stop(_ model: AppModel) {
        model.connectivity.stop()
        model.client.events.stop()
        model.streamHub.reset()
    }

    func removeCache(_ id: UUID) {
        guard let support = try? PsmithStorage.supportRoot() else { return }
        try? FileManager.default.removeItem(
            at: support.appendingPathComponent("Psmith/Accounts/\(id.uuidString)", isDirectory: true))
    }

    func makeUser(_ prefix: String) async throws -> (username: String, password: String) {
        let admin = try await TestSession.adminHandle(server: server)
        let username = "\(prefix)-\(UUID().uuidString.prefix(8))".lowercased()
        let password = "p-\(UUID().uuidString.prefix(8))"
        var req = Psmith_V1_CreateUserRequest()
        req.username = username
        req.password = password
        let resp = await admin.rawAuthClient.createUser(request: req, headers: [:])
        if resp.message == nil, let err = resp.error { throw PsmithError.from(err) }
        return (username, password)
    }

    // MARK: - AccountManager

    @Test("an empty manager has no active account")
    func empty() {
        let r = rig()
        defer { teardown(r) }
        #expect(!r.manager.hasAnyAccount)
        #expect(r.manager.active == nil)
        #expect(r.manager.activeAccountID == nil)
        #expect(r.manager.otherSignedInAccounts.isEmpty)
        #expect(r.manager.appModel(for: UUID()) == nil)
    }

    @Test("addAccount signs in, persists the account, makes it active and bootstraps its model")
    func addAccount() async throws {
        let user = try await makeUser("acct-add")
        let r = rig()
        defer { teardown(r) }

        let account = try await r.manager.addAccount(
            host: server.baseURL, username: user.username, password: user.password, displayLabel: "Test box")

        #expect(r.manager.hasAnyAccount)
        #expect(r.manager.accounts == [account])
        #expect(r.manager.activeAccountID == account.id)
        #expect(account.displayLabel == "Test box")
        #expect(r.store.loadAccounts() == [account])
        #expect(r.store.loadActiveID() == account.id)
        #expect(r.tokens.token(account.id)?.isEmpty == false)

        let model = try #require(r.manager.active)
        #expect(model === r.manager.appModel(for: account.id))
        #expect(model.accountID == account.id)
        #expect(model.serverURL == server.baseURL)
        #expect(model.authState.phase == .signedIn)
        #expect(model.authState.currentUser?.username == user.username)
        #expect(r.manager.isSignedIn(account.id))
        // Bootstrap ran: preferences came from the server.
        #expect(model.preferences.hasLoaded)

        // A relaunch reads the same account back and finds it signed in.
        let relaunched = AccountManager(store: r.store, tokenStoreFactory: { r.tokens.store(for: $0) })
        #expect(relaunched.accounts == [account])
        #expect(relaunched.activeAccountID == account.id)
        #expect(relaunched.isSignedIn(account.id))
        if let m = relaunched.appModel(for: account.id) { stop(m) }
    }

    @Test("a refused password adds nothing")
    func addAccountBadPassword() async throws {
        let user = try await makeUser("acct-bad")
        let r = rig()
        defer { teardown(r) }
        await #expect(throws: PsmithError.self) {
            _ = try await r.manager.addAccount(host: server.baseURL, username: user.username, password: "wrong")
        }
        #expect(r.manager.accounts.isEmpty)
        #expect(r.manager.activeAccountID == nil)
        #expect(r.store.loadAccounts().isEmpty)
    }

    @Test("a second account becomes active; the first is offered as a switch target; switching persists")
    func twoAccountsAndSwitch() async throws {
        let one = try await makeUser("acct-one")
        let two = try await makeUser("acct-two")
        let r = rig()
        defer { teardown(r) }
        let first = try await r.manager.addAccount(host: server.baseURL, username: one.username, password: one.password)
        let second = try await r.manager.addAccount(host: server.baseURL, username: two.username, password: two.password)

        #expect(r.manager.accounts.map(\.id) == [first.id, second.id])
        #expect(r.manager.activeAccountID == second.id)
        #expect(r.manager.otherSignedInAccounts == [first])
        #expect(r.manager.active?.authState.currentUser?.username == two.username)

        r.manager.switchAccount(to: first.id)
        #expect(r.manager.activeAccountID == first.id)
        #expect(r.store.loadActiveID() == first.id)
        #expect(r.manager.otherSignedInAccounts == [second])
        #expect(r.manager.active?.authState.currentUser?.username == one.username)

        // Unknown ids and the already-active one change nothing.
        r.manager.switchAccount(to: UUID())
        r.manager.switchAccount(to: first.id)
        #expect(r.manager.activeAccountID == first.id)
    }

    @Test("signing out keeps the account but ends its session; signing back in reuses the same row")
    func signOutAndBackIn() async throws {
        let one = try await makeUser("acct-out")
        let two = try await makeUser("acct-out2")
        let r = rig()
        defer { teardown(r) }
        let first = try await r.manager.addAccount(host: server.baseURL, username: one.username, password: one.password)
        let second = try await r.manager.addAccount(host: server.baseURL, username: two.username, password: two.password)
        let firstModel = try #require(r.manager.appModel(for: first.id))
        let oldToken = try #require(r.tokens.token(first.id))

        r.manager.switchAccount(to: first.id)
        await r.manager.signOutActive()
        #expect(r.manager.accounts.map(\.id) == [first.id, second.id])
        #expect(firstModel.authState.phase == .signedOut)
        #expect(!r.manager.isSignedIn(first.id))
        #expect(r.tokens.token(first.id) == nil)
        // The server forgot the session too.
        let stale = await TestSession.makeClient(server: server, tokenStore: InMemoryTokenStore(initial: oldToken))
        await #expect(throws: PsmithError.self) { _ = try await stale.auth.whoAmI() }

        // Signed out, it's no longer offered as a switch target.
        r.manager.switchAccount(to: second.id)
        #expect(r.manager.otherSignedInAccounts.isEmpty)

        let again = try await r.manager.addAccount(host: server.baseURL, username: one.username, password: one.password)
        #expect(again.id == first.id)
        #expect(r.manager.accounts.count == 2)
        #expect(r.manager.activeAccountID == first.id)
        #expect(r.manager.appModel(for: first.id) === firstModel)
        #expect(firstModel.authState.phase == .signedIn)
        #expect(r.manager.isSignedIn(first.id))
        #expect(r.manager.otherSignedInAccounts == [second])

        await r.manager.signOut(id: UUID())
        #expect(r.manager.accounts.count == 2)
    }

    @Test("signing back in with the wrong password throws and leaves the account signed out")
    func signBackInBadPassword() async throws {
        let one = try await makeUser("acct-reauth")
        let r = rig()
        defer { teardown(r) }
        let first = try await r.manager.addAccount(host: server.baseURL, username: one.username, password: one.password)
        await r.manager.signOutActive()
        await #expect(throws: PsmithError.self) {
            _ = try await r.manager.addAccount(host: server.baseURL, username: one.username, password: "wrong")
        }
        #expect(r.manager.accounts.map(\.id) == [first.id])
        #expect(!r.manager.isSignedIn(first.id))
    }

    @Test("removing an account logs it out, forgets its token and moves the active pointer")
    func removeAccount() async throws {
        let one = try await makeUser("acct-rm")
        let two = try await makeUser("acct-rm2")
        let r = rig()
        let first = try await r.manager.addAccount(host: server.baseURL, username: one.username, password: one.password)
        let second = try await r.manager.addAccount(host: server.baseURL, username: two.username, password: two.password)
        defer { teardown(r, extra: [first.id, second.id]) }
        let secondModel = try #require(r.manager.appModel(for: second.id))
        let secondToken = try #require(r.tokens.token(second.id))

        await r.manager.removeAccount(id: second.id)
        stop(secondModel)
        #expect(r.manager.accounts == [first])
        #expect(r.store.loadAccounts() == [first])
        #expect(r.manager.activeAccountID == first.id)
        #expect(r.manager.appModel(for: second.id) == nil)
        #expect(r.tokens.token(second.id) == nil)
        let stale = await TestSession.makeClient(server: server, tokenStore: InMemoryTokenStore(initial: secondToken))
        await #expect(throws: PsmithError.self) { _ = try await stale.auth.whoAmI() }

        await r.manager.removeAccount(id: UUID())
        #expect(r.manager.accounts == [first])

        let firstModel = try #require(r.manager.appModel(for: first.id))
        await r.manager.removeAccount(id: first.id)
        stop(firstModel)
        #expect(!r.manager.hasAnyAccount)
        #expect(r.manager.active == nil)
        #expect(r.manager.activeAccountID == nil)
    }

    @Test("a persisted active id that points at nothing falls back to the first account; none set picks the first")
    func activePointerFixups() {
        let a = Account(host: URL(string: "https://a.psmith.test")!, username: "a")
        let b = Account(host: URL(string: "https://b.psmith.test")!, username: "b")

        let dangling = rig(seed: [a, b], activeID: UUID())
        defer { teardown(dangling) }
        #expect(dangling.manager.activeAccountID == a.id)
        #expect(dangling.store.loadActiveID() == a.id)
        #expect(dangling.manager.active === dangling.manager.appModel(for: a.id))

        let unset = rig(seed: [b, a])
        defer { teardown(unset) }
        // The store's own order (oldest first) decides which is first.
        #expect(unset.manager.accounts.map(\.id) == [a.id, b.id])
        #expect(unset.manager.activeAccountID == a.id)
        #expect(unset.store.loadActiveID() == a.id)

        let kept = rig(seed: [a, b], activeID: b.id)
        defer { teardown(kept) }
        #expect(kept.manager.activeAccountID == b.id)

        // Renaming an account that isn't there changes nothing.
        kept.manager.setDisplayLabel("x", for: UUID())
        #expect(kept.store.loadAccounts() == [a, b])
    }

    @Test("an account still resolving is offered as a switch target only if it has a stored session")
    func switchOfferWhileResolving() {
        let a = Account(host: URL(string: "https://a.psmith.test")!, username: "a")
        let b = Account(host: URL(string: "https://b.psmith.test")!, username: "b")
        let c = Account(host: URL(string: "https://c.psmith.test")!, username: "c")
        let r = rig(seed: [a, b, c], activeID: a.id)
        defer { teardown(r) }
        // Nothing has bootstrapped: every model is still resolving.
        #expect(r.manager.appModel(for: b.id)?.authState.phase == .resolving)
        #expect(r.manager.otherSignedInAccounts.isEmpty)

        try? r.tokens.store(for: b).save("a-session-token")
        try? r.tokens.store(for: c).save("")
        #expect(r.manager.otherSignedInAccounts == [b])
        #expect(r.manager.isSignedIn(b.id))
        #expect(!r.manager.isSignedIn(c.id))

        #expect(AccountManager.offersSwitch(phase: .signedIn, hasStoredSession: { false }))
        #expect(!AccountManager.offersSwitch(phase: .signedOut, hasStoredSession: { true }))
        #expect(AccountManager.offersSwitch(phase: .resolving, hasStoredSession: { true }))
        #expect(!AccountManager.offersSwitch(phase: .resolving, hasStoredSession: { false }))
    }

    @Test("the legacy import runs only for the shipped apps' bundle ids")
    func legacyImportWhitelist() {
        #expect(AccountManager.shouldAttemptLegacyImport(bundleID: "dev.jdpedrie.PsmithMac"))
        #expect(AccountManager.shouldAttemptLegacyImport(bundleID: "dev.jdpedrie.PsmithiOS"))
        #expect(!AccountManager.shouldAttemptLegacyImport(bundleID: "com.apple.dt.xctest.tool"))
        #expect(!AccountManager.shouldAttemptLegacyImport(bundleID: nil))
        #expect(!AccountManager.shouldAttemptLegacyImport(bundleID: Bundle.main.bundleIdentifier))
    }

    // MARK: - AppModel

    /// A signed-in AppModel plus a provider that takes `delay` seconds
    /// to answer, so a run stays active long enough to adopt.
    func slowApp(_ prefix: String, delay: TimeInterval) async throws -> (AppModel, RecordingHTTPServer, PsmithProfile, InMemoryTokenStore) {
        let user = try await makeUser(prefix)
        let tokenStore = InMemoryTokenStore()
        let login = await TestSession.makeClient(server: server, tokenStore: tokenStore)
        _ = try await login.auth.login(username: user.username, password: user.password)
        let app = AppModel(host: server.baseURL, tokenStore: tokenStore, authState: AuthState())

        let upstream = RecordingHTTPServer()
        try upstream.start()
        upstream.script(pathPrefix: "/v1/models", .init(
            body: Data(#"{"object":"list","data":[{"id":"slow-model","object":"model","owned_by":"test"}]}"#.utf8)))
        let sse = """
            data: {"id":"s","object":"chat.completion.chunk","created":0,"model":"slow-model","choices":[{"index":0,"delta":{"content":"finally"}}]}

            data: {"id":"s","object":"chat.completion.chunk","created":0,"model":"slow-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}

            data: [DONE]


            """
        upstream.script(pathPrefix: "/v1/chat/completions", .init(
            contentType: "text/event-stream", body: Data(sse.utf8), delay: delay))

        let provider = try await app.client.modelProviders.create(
            type: "openai-compatible", label: "Slow",
            config: Fixtures.fakeProviderConfig(baseURL: upstream.baseURL.appendingPathComponent("v1")))
        _ = try await app.client.modelProviders.enableModels(providerID: provider.id, modelIDs: ["slow-model"])
        let profile = try await app.client.profiles.create(PsmithProfilePatch(
            name: "Slow profile",
            defaultSettings: PsmithProfileDefaults(defaultProviderID: provider.id, defaultModelID: "slow-model")))
        return (app, upstream, profile, tokenStore)
    }

    @Test("a run still going on the server is adopted by the hub, once, and streams to its end")
    func adoptActiveRuns() async throws {
        let (app, upstream, profile, _) = try await slowApp("app-adopt", delay: 2.0)
        defer { stop(app); upstream.stop() }
        await app.bootstrap()
        #expect(app.authState.phase == .signedIn)
        #expect(app.streamHub.streams.isEmpty)

        let conv = try await app.client.conversations.create(profileID: profile.id)
        let (_, run) = try await app.client.conversations.sendMessage(conversationID: conv.id, content: "take your time")

        await app.adoptActiveRunsFromServer()
        #expect(app.streamHub.streams[conv.id]?.runID == run.id)
        #expect(app.streamHub.streams[conv.id]?.purpose == .assistantResponse)
        #expect(app.streamHub.activeConversationIDs == [conv.id])

        // Adopting the same run again keeps the stream it has.
        await app.adoptActiveRunsFromServer()
        #expect(app.streamHub.streams.count == 1)

        await waitUntil(seconds: 20) { app.streamHub.streams[conv.id] == nil }
        #expect(app.streamHub.streams[conv.id] == nil)
        // Nobody was viewing it when it finished.
        #expect(app.streamHub.unseenConversationIDs.contains(conv.id))
        app.streamHub.markSeen(conversationID: conv.id)

        let messages = try await app.client.conversations.listMessages(contextID: conv.activeContextID)
        #expect(messages.last?.content == "finally")
    }

    @Test("a conversation change adopts its run only when that conversation is on screen and has no stream")
    func adoptWhenViewing() async throws {
        let (app, upstream, profile, _) = try await slowApp("app-adopt-view", delay: 2.0)
        defer { stop(app); upstream.stop() }
        await app.bootstrap()
        let conv = try await app.client.conversations.create(profileID: profile.id)
        let (_, run) = try await app.client.conversations.sendMessage(conversationID: conv.id, content: "slowly")

        await app.adoptActiveRunIfViewing(conversationID: conv.id)
        #expect(app.streamHub.streams[conv.id] == nil)

        app.streamHub.markViewing(conversationID: conv.id)
        await app.adoptActiveRunIfViewing(conversationID: conv.id)
        #expect(app.streamHub.streams[conv.id]?.runID == run.id)

        await app.adoptActiveRunIfViewing(conversationID: conv.id)
        #expect(app.streamHub.streams.count == 1)

        await waitUntil(seconds: 20) { app.streamHub.streams[conv.id] == nil }
        // Viewed while it finished: not marked unseen.
        #expect(!app.streamHub.unseenConversationIDs.contains(conv.id))
    }

    @Test("reconcileAfterReconnect refreshes the list, the open conversations, providers and preferences")
    func reconcile() async throws {
        let (app, upstream, _, _) = try await slowApp("app-reconcile", delay: 0)
        defer { stop(app); upstream.stop() }
        await app.bootstrap()
        #expect(app.providers.providers.isEmpty)

        let listRefreshes = Flag()
        let openRefreshes = Flag()
        let closedRefreshes = Flag()
        app.onConversationListChanged = { listRefreshes.set() }
        app.streamHub.attachChangeObserver(conversationID: "open") { openRefreshes.set() }
        app.streamHub.attachChangeObserver(conversationID: "closed") { closedRefreshes.set() }
        app.streamHub.markViewing(conversationID: "open")

        await app.reconcileAfterReconnect()
        await waitUntil { openRefreshes.count == 1 }
        #expect(listRefreshes.count == 1)
        #expect(openRefreshes.count == 1)
        #expect(closedRefreshes.count == 0)
        #expect(app.providers.providers.map(\.label) == ["Slow"])
        #expect(app.preferences.hasLoaded)
    }

    @Test("changes pushed from another client reload providers and profiles and reach the list callback")
    func pushedChanges() async throws {
        let (app, upstream, profile, tokenStore) = try await slowApp("app-push", delay: 0)
        defer { stop(app); upstream.stop() }
        await app.bootstrap()
        let listRefreshes = Flag()
        app.onConversationListChanged = { listRefreshes.set() }
        // Let the events stream connect before anything is pushed.
        try await Task.sleep(nanoseconds: 500_000_000)

        // A second device on the same account makes the changes.
        let token = try #require(try tokenStore.load())
        let other = await TestSession.makeClient(server: server, tokenStore: InMemoryTokenStore(initial: token))
        _ = try await other.modelProviders.create(
            type: "openai-compatible", label: "From elsewhere",
            config: Fixtures.fakeProviderConfig(baseURL: upstream.baseURL.appendingPathComponent("v1")))
        await waitUntil { app.providers.providers.contains { $0.label == "From elsewhere" } }
        #expect(app.providers.providers.contains { $0.label == "From elsewhere" })

        _ = try await other.profiles.create(Fixtures.minimalProfilePatch(name: "Pushed profile"))
        await waitUntil { app.profiles.profiles.contains { $0.name == "Pushed profile" } }
        #expect(app.profiles.profiles.contains { $0.name == "Pushed profile" })

        _ = try await other.conversations.create(profileID: profile.id, title: "Pushed chat")
        await waitUntil { listRefreshes.count >= 1 }
        #expect(listRefreshes.count >= 1)
    }
}
