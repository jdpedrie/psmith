import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The app's root gate over a fake psmithd: what a launch shows for each
/// sign-in state and each answer the server gives.
@MainActor
final class RootFakeTests: FakeServerCase {
    private var suites: [String] = []
    private var managers: [AccountManager] = []

    override func tearDown() async throws {
        for m in managers { for a in m.accounts { await m.removeAccount(id: a.id) } }
        managers = []
        for s in suites { UserDefaults().removePersistentDomain(forName: s) }
        suites = []
        try await super.tearDown()
    }

    /// A launch with its own empty cache, so "nothing cached" is true.
    private func launch(_ phase: AuthPhase, user: PsmithUser? = nil) -> AppModel {
        AppModel(host: fake.url, tokenStore: InMemoryTokenStore(), authState: AuthState(phase: phase, currentUser: user),
                 accountID: FakeAppCaches.newAccount(), connectivityState: .online)
    }

    private func isolatedAccounts() -> AccountManager {
        let name = "psmith-fake-root-\(UUID().uuidString.prefix(8))"
        suites.append(name)
        let m = AccountManager(store: AccountStore(defaults: UserDefaults(suiteName: name)!))
        managers.append(m)
        return m
    }

    private func root(_ app: AppModel, accounts: AccountManager? = nil) {
        let convos = ConversationsModel(client: app.client, profiles: app.profiles, hub: app.streamHub)
        mount(RootView(), app: app, convos: convos, accounts: accounts ?? isolatedAccounts())
    }

    /// A server with one provider and one model on: a set-up account.
    private func serveSetUpAccount() {
        fake.on("ModelProvidersService/ListUserModelProviders", .message(Psmith_V1_ListUserModelProvidersResponse.with {
            $0.providers = [.with { $0.id = "prov-1"; $0.label = "Anthropic"; $0.type = "anthropic" }]
        }))
        fake.on("ModelProvidersService/GetUserModelProvider", .message(Psmith_V1_GetUserModelProviderResponse.with {
            $0.provider = .with { $0.id = "prov-1"; $0.label = "Anthropic"; $0.type = "anthropic" }
            $0.enabledModels = [.with { $0.userModelProviderID = "prov-1"; $0.modelID = "opus"; $0.displayName = "Claude Opus" }]
        }))
        fake.on("ModelProvidersService/ListAllUserModels", .message(Psmith_V1_ListAllUserModelsResponse.with {
            $0.entries = [.with {
                $0.provider = .with { $0.id = "prov-1"; $0.label = "Anthropic"; $0.type = "anthropic" }
                $0.model = .with { $0.userModelProviderID = "prov-1"; $0.modelID = "opus"; $0.displayName = "Claude Opus" }
            }]
        }))
        fake.on("ConversationsService/ListConversations", .message(Psmith_V1_ListConversationsResponse.with {
            $0.conversations = [.with { $0.id = "c-1"; $0.profileID = "p-1"; $0.title = "Aardvark notes"; $0.activeContextID = "ctx-1" }]
        }))
    }

    // MARK: Before the shell

    func testWhileTheSessionResolvesTheLaunchScreenNamesTheHost() async throws {
        root(launch(.resolving))
        await waitForLabel("Connecting to 127.0.0.1")
        XCTAssertNil(field("https://psmith.example.com"), "the login form flashed before the session resolved")
    }

    func testSignedInWithNoUserYetStillWaits() async throws {
        root(launch(.signedIn, user: nil))
        await waitForLabel("Connecting to 127.0.0.1")
    }

    func testSignedOutWithNoAccountStartsAtTheServerStep() async throws {
        root(launch(.signedOut))
        await waitForElement("Test connection")
        await waitFor("the server field never showed") { self.textFields().count == 1 }
    }

    /// Signing back in is just the password: the active account's host
    /// and username are already there.
    func testSignedOutWithAnAccountAsksOnlyForThePassword() async throws {
        fake.on("AuthService/Login") { body in
            let req = (try? Psmith_V1_LoginRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_LoginResponse.with {
                $0.sessionToken = "t"; $0.user = .with { $0.id = "u-1"; $0.username = req.username }
            })
        }
        let accounts = isolatedAccounts()
        try await accounts.addAccount(host: fake.url, username: "jdp", password: "pw")
        root(launch(.signedOut), accounts: accounts)
        await waitFor("the credentials step never showed") { self.textFields().count == 2 }
        XCTAssertEqual(textFields().first?.text, "jdp")
        await waitForLabel(fake.url.absoluteString)
        XCTAssertFalse(has("Change"))
        XCTAssertFalse(has("Test connection"))
    }

    // MARK: The signed-in shell

    func testASetUpAccountLandsOnItsChats() async throws {
        serveSetUpAccount()
        root(launch(.signedIn, user: Board.user))
        await waitForText("aardvark notes")
        XCTAssertNotNil(field("Search"))
        XCTAssertFalse(hasText("Welcome to Psmith"))
        XCTAssertGreaterThanOrEqual(fake.count("ConversationsService/ListConversations"), 1)
        XCTAssertGreaterThanOrEqual(fake.count("ModelProvidersService/ListUserModelProviders"), 1)
    }

    /// The server says there is nothing to chat with: the setup steps
    /// stand in for the app.
    func testAnAccountWithNoProviderGetsOnboarding() async throws {
        root(launch(.signedIn, user: Board.user))
        await waitForLabel("Welcome to Psmith")
        XCTAssertNil(field("Search"), "the chats list drew behind onboarding")
    }

    /// The server never answers and nothing is cached: say so, rather
    /// than showing an empty list or the setup steps.
    func testAServerThatNeverAnswersWithNothingCachedSaysSoAndRetries() async throws {
        for method in ["ConversationsService/ListConversations", "ModelProvidersService/ListUserModelProviders",
                       "ProfilesService/ListProfiles"] {
            fake.on(method, .unavailable("no route to host"))
        }
        root(launch(.signedIn, user: Board.user))
        await waitForText("can't reach", timeout: 12)
        XCTAssertFalse(hasText("Welcome to Psmith"), "an unreachable server must not look like a new account")
        XCTAssertNil(field("Search"))

        serveSetUpAccount()
        fake.on("ProfilesService/ListProfiles", .empty)
        await press("Retry")
        await waitForText("aardvark notes", timeout: 12)
    }
}
