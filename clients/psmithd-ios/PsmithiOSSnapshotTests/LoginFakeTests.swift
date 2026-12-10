import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// Signing in through the login screens against a fake psmithd: what each
/// answer to the server check shows, what a refused password does, and
/// the ways around the password prompt.
@MainActor
final class LoginFakeTests: FakeServerCase {
    private var suites: [String] = []
    private var managers: [AccountManager] = []
    private var savedServerURL: URL?

    override func setUp() async throws {
        try await super.setUp()
        savedServerURL = ServerURLStore.shared.current
    }

    override func tearDown() async throws {
        for m in managers { for a in m.accounts { await m.removeAccount(id: a.id) } }
        managers = []
        for s in suites { UserDefaults().removePersistentDomain(forName: s) }
        suites = []
        if let savedServerURL { ServerURLStore.shared.current = savedServerURL }
        try await super.tearDown()
    }

    private func isolatedAccounts() -> AccountManager {
        let name = "psmith-fake-accounts-\(UUID().uuidString.prefix(8))"
        suites.append(name)
        let m = AccountManager(store: AccountStore(defaults: UserDefaults(suiteName: name)!))
        managers.append(m)
        return m
    }

    private func serveLogin(version: String = "0.14.2") {
        fake.on("AuthService/Probe", .message(Psmith_V1_ProbeResponse.with { $0.server = "psmithd"; $0.version = version }))
        fake.on("AuthService/Login") { body in
            let req = (try? Psmith_V1_LoginRequest(serializedBytes: body)) ?? .init()
            guard req.password == "right-password" else {
                return .failure(code: "unauthenticated", message: "invalid username or password")
            }
            return .message(Psmith_V1_LoginResponse.with {
                $0.sessionToken = "session-\(req.username)"
                $0.user = .with { $0.id = "u-\(req.username)"; $0.username = req.username }
            })
        }
        fake.on("AuthService/WhoAmI", .message(Psmith_V1_WhoAmIResponse.with { $0.user = .with { $0.id = "u-jdp"; $0.username = "jdp" } }))
    }

    private func fillServer(_ url: String) async throws {
        await waitFor("the server field never showed") { !self.textFields().isEmpty }
        await type(url, into: try XCTUnwrap(textFields().first))
    }

    func testTheServerStepChecksTheURLThenCredentialsSignIn() async throws {
        serveLogin()
        let accounts = isolatedAccounts()
        mount(LoginView(), app: app, convos: convos, accounts: accounts)
        try await fillServer(fake.url.absoluteString)
        await press("Continue")
        XCTAssertFalse(has("Sign in"), "Continue worked before the server was checked")
        await press("Test connection")
        await waitForLabel("Reachable · psmithd 0.14.2")
        XCTAssertEqual(fake.count("AuthService/Probe"), 1)

        await press("Continue")
        await waitFor("credentials never showed") { self.textFields().count == 2 }
        XCTAssertTrue(hasText(fake.url.absoluteString))
        XCTAssertEqual(ServerURLStore.shared.current, fake.url, "the validated URL becomes the app's server hint")
        let fields = textFields()
        await type("jdp", into: fields[0])
        await type("right-password", into: fields[1])
        await press("Sign in")
        await waitFor("signing in never added the account") { accounts.accounts.count == 1 }
        let login: Psmith_V1_LoginRequest = try XCTUnwrap(fake.last("AuthService/Login"))
        XCTAssertEqual(login.username, "jdp")
        XCTAssertEqual(login.password, "right-password")
        XCTAssertEqual(accounts.accounts.first?.host, fake.url)
        XCTAssertEqual(accounts.accounts.first?.username, "jdp")
        XCTAssertEqual(accounts.activeAccountID, accounts.accounts.first?.id)
    }

    func testARefusedPasswordSaysSoAndAddsNothing() async throws {
        serveLogin()
        let accounts = isolatedAccounts()
        mount(LoginView(seed: .init(credentialsHost: fake.url)), app: app, convos: convos, accounts: accounts)
        await waitFor("credentials never showed") { self.textFields().count == 2 }
        let fields = textFields()
        await type("jdp", into: fields[0])
        await type("wrong", into: fields[1])
        await press("Sign in")
        await waitForLabel("invalid username or password")
        XCTAssertTrue(accounts.accounts.isEmpty, "a refused sign-in still added an account")
        await waitForElement("Sign in")
    }

    func testAURLThatIsNotPsmithOrDoesNotAnswerSaysWhich() async throws {
        fake.on("AuthService/Probe", .failure(code: "unimplemented", message: "404 page not found"))
        mount(LoginView(), app: app, convos: convos, accounts: isolatedAccounts())
        try await fillServer(fake.url.absoluteString)
        await press("Test connection")
        await waitForLabel("Server answered but isn't a Psmith server")
        await waitForLabel("404 page not found")
        await press("Continue")
        XCTAssertEqual(textFields().count, 1, "Continue worked for a server that isn't Psmith")

        fake.on("AuthService/Probe", .unavailable("upstream is down"))
        await press("Test connection")
        await waitForLabel("Couldn't reach this URL")

        // Editing the URL throws the old verdict away.
        serveLogin()
        await press("Test connection")
        await waitForLabel("Reachable")
        await type(fake.url.absoluteString + "/", into: try XCTUnwrap(textFields().first))
        await waitFor("an edited URL kept its old verdict") { !self.hasText("Reachable") }
    }

    func testSomethingThatIsNotAURLIsRefusedWithoutACall() async throws {
        mount(LoginView(), app: app, convos: convos, accounts: isolatedAccounts())
        try await fillServer("ht tp://not a url")
        await press("Test connection")
        await waitForLabel("Couldn't reach this URL")
        XCTAssertEqual(fake.count("AuthService/Probe"), 0)
    }

    func testChangeGoesBackToTheServerStepAndAKnownHostHasNoChange() async throws {
        serveLogin(version: "")
        mount(LoginView(seed: .init(credentialsHost: fake.url)), app: app, convos: convos, accounts: isolatedAccounts())
        await waitFor("credentials never showed") { self.textFields().count == 2 }
        await waitForLabel("Reachable")
        XCTAssertFalse(hasText("psmithd"), "a server with no version stamp reads plain Reachable. \(labels())")
        await press("Change")
        await waitFor("Change didn't return to the server step") { self.has("Test connection") }

        mount(LoginView(initialHost: fake.url, initialUsername: "jdp"), app: app, convos: convos, accounts: isolatedAccounts())
        await waitFor("credentials never showed") { self.textFields().count == 2 }
        XCTAssertFalse(has("Change"), "signing back in is to the account's own host")
        XCTAssertEqual(textFields().first?.text, "jdp")
    }

    func testSigningBackInSaysWhenTheServerIsNotAnswering() async throws {
        fake.on("AuthService/Probe", .unavailable())
        mount(LoginView(initialHost: fake.url, initialUsername: "jdp"), app: app, convos: convos, accounts: isolatedAccounts())
        await waitForLabel("Not answering")
    }

    /// Another signed-in account is one tap away, so signing out of one
    /// never strands the user at a password prompt.
    func testAnotherSignedInAccountIsOfferedAndSwitchesToIt() async throws {
        serveLogin()
        let accounts = isolatedAccounts()
        try await accounts.addAccount(host: fake.url, username: "jdp", password: "right-password")
        try await accounts.addAccount(host: fake.url, username: "second", password: "right-password")
        let first = try XCTUnwrap(accounts.accounts.first { $0.username == "jdp" })
        XCTAssertNotEqual(accounts.activeAccountID, first.id)
        mount(LoginView(), app: app, convos: convos, accounts: accounts)
        await waitForLabel("Or continue as")
        await waitForLabel("jdp")
        await press(containing: "jdp")
        await waitFor("the tap didn't switch accounts") { accounts.activeAccountID == first.id }
    }

    func testProbeResultsMapToWhatTheStepShows() {
        XCTAssertEqual(ServerProbeStatus(.ok(serverName: "psmithd", version: "1.2")), .ok(version: "1.2"))
        XCTAssertEqual(ServerProbeStatus(.wrongServer(detail: "nginx")), .wrong("nginx"))
        XCTAssertEqual(ServerProbeStatus(.unreachable(detail: "timed out")), .unreachable("timed out"))
    }
}
