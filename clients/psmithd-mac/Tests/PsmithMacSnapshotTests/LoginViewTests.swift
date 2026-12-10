import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The sign-in screen against a fake server: the address is probed before
/// anything else is asked, then the credentials go to it.
@Suite(.serialized)
@MainActor
struct LoginViewTests {
    static let size = CGSize(width: 760, height: 620)
    private static let serverURLKey = "psmith.server.url"

    /// Runs `body` with the shared server-address store put back after:
    /// Continue writes the chosen address to it.
    private func keepingServerURL(_ body: () async throws -> Void) async rethrows {
        let defaults = SettingsDefaultsGuard([Self.serverURLKey])
        let before = ServerURLStore.shared.current
        defer {
            ServerURLStore.shared.current = before
            defaults.restore()
        }
        try await body()
    }

    private func mount<V: View>(_ view: V, _ backend: FakeBackend, _ rig: SettingsAccountsRig) async -> Bench {
        await BenchWorld(backend: backend, accounts: rig.manager).mount(view, size: Self.size)
    }

    @Test
    func theServerIsCheckedBeforeContinueOpens() async throws {
        try await keepingServerURL {
            let backend = try FakeBackend()
            defer { backend.stop() }
            let rig = SettingsAccountsRig()
            let bench = await mount(LoginView(), backend, rig)
            defer { bench.close() }
            await bench.waitForLabel("Connect to a Psmith server")
            #expect(!bench.isEnabled("Continue"), "Continue is open before the server is checked")
            #expect(!bench.has("Or continue as"))

            await bench.fill("Address", "   ")
            #expect(!bench.isEnabled("Test Connection"), "nothing to test")

            await bench.fill("Address", "http://127.0.0.1:9")
            await bench.click("Test Connection")
            await bench.waitForLabel(containing: "Couldn’t reach this address:")
            #expect(!bench.isEnabled("Continue"))

            backend.fail("AuthService/Probe", code: "unimplemented", "no Probe here")
            await bench.fill("Address", backend.url.absoluteString)
            await bench.submit("Address")
            await bench.waitForLabel(containing: "That server answered, but it isn’t Psmith:")
            #expect(bench.has(containing: "no Probe here"))
            #expect(!bench.isEnabled("Continue"))

            // A psmithd that doesn't say its version.
            backend.clear("AuthService/Probe")
            await bench.click("Test Connection")
            await bench.waitForLabel("Reachable. psmithd answered.")
            #expect(bench.isEnabled("Continue"))

            SettingsAuthFixtures.serve(backend)
            await bench.click("Test Connection")
            await bench.waitForLabel("Reachable. psmithd 1.4.2 answered.")
            #expect(backend.count("AuthService/Probe") == 3)
            #expect(backend.count("AuthService/Login") == 0, "nothing but the probe goes out before the credentials")

            await bench.click("Continue")
            await bench.waitForLabel("Sign in")
            #expect(bench.has("To 127.0.0.1"))
            #expect(ServerURLStore.shared.current == backend.url, "the address wasn't remembered")
        }
    }

    @Test
    func anAddressThatIsNotAURLIsRefusedWithoutAsking() async throws {
        try await keepingServerURL {
            let backend = try FakeBackend()
            defer { backend.stop() }
            let rig = SettingsAccountsRig()
            let bench = await mount(LoginView(), backend, rig)
            defer { bench.close() }
            await bench.fill("Address", "http://[")
            await bench.click("Test Connection")
            await bench.waitForLabel("Couldn’t reach this address: not a valid URL")
            #expect(backend.count("AuthService/Probe") == 0)
            #expect(!bench.isEnabled("Continue"))
            bench.snapshot("not-a-url")
        }
    }

    @Test
    func aWrongPasswordShowsUnderTheFormAndTheRightOneSignsIn() async throws {
        try await keepingServerURL {
            let backend = try FakeBackend()
            defer { backend.stop() }
            SettingsAuthFixtures.serve(backend)
            let rig = SettingsAccountsRig()
            let bench = await mount(LoginView(), backend, rig)
            defer { bench.close() }
            await bench.fill("Address", backend.url.absoluteString)
            await bench.submit("Address")
            await bench.waitForLabel("Reachable. psmithd 1.4.2 answered.")
            await bench.click("Continue")
            await bench.waitForLabel("Sign in")
            #expect(!bench.isEnabled("Sign In"), "no credentials yet")
            #expect(bench.has("Change"))

            await bench.fill("Username", "pat")
            #expect(!bench.isEnabled("Sign In"))
            await bench.fill("Password", "not-it")
            #expect(bench.isEnabled("Sign In"))
            await bench.click("Sign In")
            await bench.waitForLabel(containing: "invalid username or password")
            #expect(rig.manager.accounts.isEmpty, "a refused sign-in saved an account")
            bench.snapshot("wrong-password")

            await bench.fill("Password", "correct-horse")
            await bench.submit("Password")
            await bench.waitFor("the right password didn't sign in") { rig.manager.active?.authState.phase == .signedIn }
            #expect(rig.manager.accounts.map(\.username) == ["pat"])
            #expect(rig.manager.accounts.first?.host == backend.url)
            let sent = backend.requests("AuthService/Login", as: Psmith_V1_LoginRequest.self)
            #expect(sent.map(\.password) == ["not-it", "correct-horse"])
            #expect(sent.allSatisfy { $0.username == "pat" })
            await rig.tearDown()
        }
    }

    @Test
    func changeGoesBackToTheServerWithItsAddressKept() async throws {
        try await keepingServerURL {
            let backend = try FakeBackend()
            defer { backend.stop() }
            let rig = SettingsAccountsRig()
            let bench = await mount(LoginView(), backend, rig)
            defer { bench.close() }
            await bench.fill("Address", backend.url.absoluteString)
            await bench.submit("Address")
            await bench.waitForLabel("Reachable. psmithd answered.")
            await bench.click("Continue")
            await bench.waitForLabel("Sign in")
            await bench.click("Change")
            await bench.waitForLabel("Connect to a Psmith server")
            #expect(bench.field("Address")?.stringValue == backend.url.absoluteString)
            #expect(!bench.isEnabled("Continue"), "back on the server step it is checked again")
        }
    }

    /// The active account signed out: its server and name are filled in
    /// and the server can't be changed.
    @Test
    func signingBackInStartsOnTheCredentialsForThatAccount() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        SettingsAuthFixtures.serve(backend)
        let rig = SettingsAccountsRig()
        let account = try await rig.manager.addAccount(host: backend.url, username: "pat", password: "correct-horse")
        await rig.manager.signOut(id: account.id)
        let bench = await mount(LoginView(initialHost: backend.url, initialUsername: "pat"), backend, rig)
        defer { bench.close() }
        await bench.waitForLabel("Sign in")
        #expect(bench.has("To 127.0.0.1"))
        #expect(!bench.has("Change"), "the server is the account's")
        #expect(!bench.has("Connect to a Psmith server"))
        #expect(bench.field("Username")?.stringValue == "pat")
        #expect(!bench.isEnabled("Sign In"))
        bench.snapshot("sign-back-in")

        await bench.fill("Password", "correct-horse")
        await bench.click("Sign In")
        await bench.waitFor("signing back in didn't") { rig.manager.isSignedIn(account.id) }
        #expect(rig.manager.accounts.map(\.id) == [account.id], "signing back in made a second account")
        await rig.tearDown()
    }

    /// With another account still signed in, the screen offers it.
    @Test
    func anotherSignedInAccountIsOfferedAndAClickSwitchesToIt() async throws {
        try await keepingServerURL {
            let backend = try FakeBackend()
            defer { backend.stop() }
            SettingsAuthFixtures.serve(backend)
            let rig = SettingsAccountsRig()
            let pat = try await rig.manager.addAccount(host: backend.url, username: "pat", password: "correct-horse", displayLabel: "Work")
            let sam = try await rig.manager.addAccount(host: backend.url, username: "sam", password: "correct-horse")
            await rig.manager.signOut(id: sam.id)
            #expect(rig.manager.activeAccountID == sam.id)
            let bench = await mount(LoginView(), backend, rig)
            defer { bench.close() }
            await bench.waitForLabel("Or continue as")
            let row = try #require(bench.control(containing: "Work"))
            await bench.click(row)
            #expect(rig.manager.activeAccountID == pat.id)
            await rig.tearDown()
        }
    }
}
