import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The Accounts pane on a fake server: what it shows for each remembered
/// account, and what renaming, signing out and in, switching, removing and
/// adding send and leave behind.
@Suite(.serialized)
@MainActor
struct AccountsPaneTests {
    static let size = CGSize(width: 1052, height: 620)
    /// Nothing listens on the discard port, so a probe is refused at once.
    static let deadHost = URL(string: "http://127.0.0.1:9")!

    private func mount(_ backend: FakeBackend, _ rig: SettingsAccountsRig, adding: Bool = false) async -> (Bench, BenchWorld) {
        let world = BenchWorld(backend: backend, accounts: rig.manager)
        world.navigator.settingsAddingAccount = adding
        let bench = await world.mount(AccountsSettingsView(), size: Self.size)
        return (bench, world)
    }

    /// Fixed ids and dates: the avatar's color comes from the id, the
    /// list's order from the date.
    private static func remembered(_ name: String, _ n: UInt8, host: URL = deadHost, label: String? = nil) -> Account {
        Account(id: UUID(uuid: (n, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, n)), host: host, username: name, displayLabel: label,
                createdAt: Date(timeIntervalSince1970: 1_700_000_000 + Double(n)))
    }

    // MARK: A remembered account

    @Test
    func aSignedOutAccountOnADeadServerSaysSoAndOffersSignIn() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let rig = SettingsAccountsRig()
        rig.remember([Self.remembered("sam", 1), Self.remembered("pat", 2, label: "Work")])
        let (bench, _) = await mount(backend, rig)
        defer { bench.close() }
        await bench.waitForLabel("sam on 127.0.0.1:9")
        #expect(bench.has("Signed out"))
        await bench.waitForLabel("Unreachable")
        #expect(bench.has(containing: "127.0.0.1:9 · active"), "the first account is the active one")
        #expect(bench.has("Sign In…"))
        #expect(!bench.has("Sign Out"), "nothing to sign out of")
        #expect(!bench.has("Switch to This Account"))
        bench.snapshot("signed-out-unreachable")

        // The other account's page carries the name it was given.
        let pat = try #require(bench.control(containing: "pat"))
        await bench.click(pat)
        await bench.waitForLabel("pat on 127.0.0.1:9")
        #expect(bench.field("Name in menus")?.stringValue == "Work")
        #expect(Bench.isSelected(bench.control(containing: "pat")))
        #expect(!Bench.isSelected(bench.control(containing: "sam")))
    }

    @Test
    func aNameTypedAndReturnedIsSavedOnThisMac() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let rig = SettingsAccountsRig()
        let sam = Self.remembered("sam", 1)
        rig.remember([sam])
        let (bench, _) = await mount(backend, rig)
        defer { bench.close() }
        await bench.waitForLabel("sam on 127.0.0.1:9")
        await bench.fill("Name in menus", "  Home server ")
        await bench.submit("Name in menus")
        #expect(rig.manager.accounts.first?.displayLabel == "Home server")
        #expect(rig.store.loadAccounts().first?.displayLabel == "Home server", "the name didn't reach the store")

        // Blank clears it.
        await bench.fill("Name in menus", "")
        await bench.submit("Name in menus")
        #expect(rig.manager.accounts.first?.displayLabel == nil)
        #expect(backend.methods.allSatisfy { $0 == "AuthService/Probe" }, "a name is local; the server heard \(backend.methods)")
        await rig.tearDown()
    }

    @Test
    func removeAsksInItsRowAndCancelKeepsTheAccount() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let rig = SettingsAccountsRig()
        rig.remember([Self.remembered("sam", 1), Self.remembered("pat", 2)])
        let (bench, _) = await mount(backend, rig)
        defer { bench.close() }
        await bench.waitForLabel("Unreachable")
        await bench.click("Remove…")
        await bench.waitForLabel("Remove sam on 127.0.0.1:9 from this Mac?")
        #expect(!bench.has("Remove…"), "the strip takes the button's place")
        bench.snapshot("confirm-remove")
        await bench.click("Cancel")
        await bench.waitForNoLabel("Remove sam on 127.0.0.1:9 from this Mac?")
        #expect(rig.manager.accounts.map(\.username) == ["sam", "pat"])

        await bench.click("Remove…")
        await bench.click("Remove Account")
        await bench.waitFor("sam is still remembered") { rig.manager.accounts.map(\.username) == ["pat"] }
        #expect(rig.store.loadAccounts().map(\.username) == ["pat"])
        #expect(rig.manager.activeAccountID == rig.manager.accounts.first?.id, "the remaining account becomes the active one")
        await bench.waitFor("sam's row is still listed") { !bench.has(containing: "sam") }
        await rig.tearDown()
    }

    @Test
    func withNoAccountsThereIsOnlyTheAddRow() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let rig = SettingsAccountsRig()
        let (bench, _) = await mount(backend, rig)
        defer { bench.close() }
        await bench.waitForLabel("Add account…")
        #expect(bench.has("On this Mac"))
        #expect(!bench.has("Account"), "no detail without an account")
        #expect(backend.count("AuthService/Probe") == 0)
        bench.snapshot("empty")
    }

    // MARK: Adding

    @Test
    func addingChecksTheServerBeforeItTakesAPassword() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        SettingsAuthFixtures.serve(backend)
        let rig = SettingsAccountsRig()
        let (bench, world) = await mount(backend, rig, adding: true)
        defer { bench.close() }
        await bench.waitForLabel("Add an account")
        #expect(world.navigator.settingsAddingAccount == false, "the request to add is taken once")
        #expect(!bench.isEnabled("Sign In"))
        #expect(bench.field("Username")?.isEnabled == false, "no credentials before a server")
        bench.snapshot("add-empty")

        await bench.fill("Address", "http://")
        await bench.submit("Address")
        await bench.waitForLabel("That isn't a web address.")
        bench.snapshot("add-not-an-address")
        #expect(backend.count("AuthService/Probe") == 0, "nothing is sent to a non-address")

        await bench.fill("Address", Self.deadHost.absoluteString)
        #expect(!bench.has("That isn't a web address."), "editing the address clears the last answer")
        await bench.submit("Address")
        await bench.waitForLabel(containing: "Couldn't reach it:")
        #expect(!bench.isEnabled("Sign In"))

        backend.fail("AuthService/Probe", code: "unimplemented", "no such method")
        await bench.fill("Address", backend.url.absoluteString)
        await bench.submit("Address")
        await bench.waitForLabel("Something answered there, but it isn't Psmith.")

        SettingsAuthFixtures.serve(backend)
        // A bare host gets https in front of it, so the fake (plain http)
        // is given whole.
        await bench.fill("Address", backend.url.absoluteString + " ")
        await bench.submit("Address")
        await bench.waitForLabel("Psmith 1.4.2 found. Sign in with a password.")
        #expect(bench.field("Username")?.isEnabled == true)
        #expect(!bench.isEnabled("Sign In"), "still needs a username and a password")
        await bench.fill("Username", "pat")
        #expect(!bench.isEnabled("Sign In"))
        await bench.fill("Password", "wrong")
        #expect(bench.isEnabled("Sign In"))

        await bench.click("Sign In")
        await bench.waitForLabel("Couldn't sign in")
        #expect(bench.has(containing: "invalid username or password"))
        #expect(rig.manager.accounts.isEmpty, "a refused sign-in saved an account")

        await bench.fill("Password", "correct-horse")
        await bench.click("Sign In")
        await bench.waitFor("the account never arrived") { rig.manager.accounts.count == 1 }
        let sent = backend.requests("AuthService/Login", as: Psmith_V1_LoginRequest.self)
        #expect(sent.map(\.username) == ["pat", "pat"])
        #expect(sent.last?.password == "correct-horse")
        let account = try #require(rig.manager.accounts.first)
        #expect(account.host == backend.url)
        #expect(rig.manager.activeAccountID == account.id)

        // The form gives way to the new account's page.
        let hostPort = Bench.settingsHostPort(backend.url)
        await bench.waitForLabel("pat on \(hostPort)")
        await bench.waitForLabel("Signed in · server 1.4.2")
        await bench.waitForLabel("Reachable")
        #expect(bench.has(containing: "\(hostPort) · active"))
        #expect(!bench.has("Add an account"))
        await rig.tearDown()
    }

    @Test
    func aServerWithNoVersionReadsAsDevAndCancelLeavesTheForm() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let rig = SettingsAccountsRig()
        rig.remember([Self.remembered("sam", 1)])
        let (bench, _) = await mount(backend, rig)
        defer { bench.close() }
        await bench.click("Add account…")
        await bench.waitForLabel("Add an account")
        await bench.fill("Address", backend.url.absoluteString)
        await bench.submit("Address")
        await bench.waitForLabel("Psmith dev found. Sign in with a password.")
        await bench.click("Cancel")
        await bench.waitForLabel("sam on 127.0.0.1:9")
        #expect(!bench.has("Add an account"))
        #expect(rig.manager.accounts.count == 1)
        await rig.tearDown()
    }

    // MARK: A signed-in account

    @Test
    func signOutKeepsTheAccountAndSignInAgainRestoresIt() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        SettingsAuthFixtures.serve(backend)
        let rig = SettingsAccountsRig()
        let account = try await rig.manager.addAccount(host: backend.url, username: "pat", password: "correct-horse")
        let hostPort = Bench.settingsHostPort(backend.url)
        let (bench, _) = await mount(backend, rig)
        defer { bench.close() }
        await bench.waitForLabel("pat on \(hostPort)")
        await bench.waitForLabel("Signed in · server 1.4.2")
        #expect(!bench.has("Sign In…"))
        #expect(!bench.has("Switch to This Account"), "it is the active account")

        await bench.click("Sign Out")
        await bench.waitFor("Sign Out didn't sign out") { !rig.manager.isSignedIn(account.id) }
        #expect(backend.count("AuthService/Logout") == 1)
        await bench.waitForLabel("Signed out")
        #expect(!bench.has("Sign Out"))
        #expect(rig.manager.accounts.count == 1, "signing out forgot the account")

        await bench.click("Sign In…")
        await bench.waitForLabel("Sign in again")
        #expect(bench.has("Your sign-in on this server ended. Nothing else changed."))
        #expect(bench.field("Address")?.stringValue == backend.url.absoluteString)
        #expect(bench.field("Address")?.isEnabled == false, "the server is this account's")
        #expect(bench.field("Username")?.stringValue == "pat")
        // The server is checked without being asked.
        await bench.waitForLabel("Psmith 1.4.2 found. Sign in with a password.")

        await bench.click("Cancel")
        await bench.waitForLabel("pat on \(hostPort)")
        #expect(!rig.manager.isSignedIn(account.id))

        await bench.click("Sign In…")
        await bench.waitForLabel("Psmith 1.4.2 found. Sign in with a password.")
        await bench.fill("Password", "correct-horse")
        await bench.submit("Password")
        await bench.waitFor("signing back in didn't") { rig.manager.isSignedIn(account.id) }
        #expect(rig.manager.accounts.map(\.id) == [account.id], "signing in again made a second account")
        await bench.waitForLabel("Sign Out")
        await bench.waitForLabel("Signed in · server 1.4.2")
        await rig.tearDown()
    }

    @Test
    func switchToThisAccountMakesItTheActiveOne() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        SettingsAuthFixtures.serve(backend)
        let rig = SettingsAccountsRig()
        let pat = try await rig.manager.addAccount(host: backend.url, username: "pat", password: "correct-horse")
        let sam = try await rig.manager.addAccount(host: backend.url, username: "sam", password: "correct-horse")
        #expect(rig.manager.activeAccountID == sam.id)
        let (bench, _) = await mount(backend, rig)
        defer { bench.close() }
        await bench.waitForLabel("sam on \(Bench.settingsHostPort(backend.url))")
        #expect(!bench.has("Switch to This Account"))

        let row = try #require(bench.control(containing: "pat"))
        await bench.click(row)
        await bench.waitForLabel("pat on \(Bench.settingsHostPort(backend.url))")
        await bench.click("Switch to This Account")
        #expect(rig.manager.activeAccountID == pat.id)
        #expect(rig.store.loadActiveID() == pat.id)
        await bench.waitForNoLabel("Switch to This Account")
        let active = bench.labels().filter { $0.contains("· active") }
        #expect(active.count == 1 && active[0].contains("pat"), "the active mark didn't move: \(active)")
        await rig.tearDown()
    }
}
