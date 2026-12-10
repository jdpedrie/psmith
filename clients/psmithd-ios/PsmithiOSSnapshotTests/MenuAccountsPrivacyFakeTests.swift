import CoreLocation
import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The message action menu, Settings › Accounts and Settings › Privacy,
/// each driven through its controls.
@MainActor
final class MenuAccountsPrivacyFakeTests: FakeServerCase {
    private var suites: [String] = []
    private var managers: [AccountManager] = []
    private let clipboard = RecordingClipboard()

    override func tearDown() async throws {
        for m in managers { for a in m.accounts { await m.removeAccount(id: a.id) } }
        managers = []
        for s in suites { UserDefaults().removePersistentDomain(forName: s) }
        suites = []
        try await super.tearDown()
    }

    // MARK: Message action menu

    private func rig(_ messages: [PsmithMessage]) -> (ConversationViewModel, ConversationUIState) {
        let vm = SnapshotStubs.makeConversationViewModel(conversation: PagesBoard.conversation, client: app.client,
                                                         messages: messages, contexts: PagesBoard.contexts,
                                                         availableModels: PagesBoard.models, providerLabels: PagesBoard.labels,
                                                         providerTypes: PagesBoard.types)
        return (vm, ConversationUIState())
    }

    private func menu(_ message: PsmithMessage, _ vm: ConversationViewModel, _ ui: ConversationUIState,
                      opened: @escaping (ConversationPage) -> Void = { _ in }) {
        vm.actionMenuMessage = message
        mount(MessageActionMenu(message: message, model: vm, ui: ui)
            .environment(\.clipboard, clipboard)
            .environment(\.openConversationPage, OpenConversationPage(opened)),
              app: app, convos: convos)
    }

    private var question: PsmithMessage {
        PsmithMessage(id: "m1", contextID: "ctx-c-scroll", role: .user, content: "Why does the transcript jump?")
    }

    private var answer: PsmithMessage {
        PsmithMessage(id: "m2", contextID: "ctx-c-scroll", parentID: "m1", role: .assistant,
                      content: "A row above the fold changed height.", providerID: PagesBoard.anthropic,
                      modelID: "claude-opus-4-7", usage: PsmithMessageUsage(inputTokens: 100, outputTokens: 40, cacheReadTokens: 0))
    }

    func testCopyWritesTheMessageAndClosesTheMenu() async throws {
        let (vm, ui) = rig([question, answer])
        menu(answer, vm, ui)
        await waitForLabel("Claude Opus 4.7")
        await press("Copy")
        XCTAssertEqual(clipboard.written, ["A row above the fold changed height."])
        await waitFor("the menu stayed open after its action") { vm.actionMenuMessage == nil }
    }

    func testSelectTextTurnsAReplySelectableAndOpensAQuestionAsAPage() async throws {
        let (vm, ui) = rig([question, answer])
        menu(answer, vm, ui)
        await press("Select Text")
        XCTAssertEqual(vm.selectingTextMessageID, "m2")

        var opened: [ConversationPage] = []
        menu(question, vm, ui) { opened.append($0) }
        await press("Select Text")
        XCTAssertEqual(opened, [.fullText(title: "Message text", markdown: "Why does the transcript jump?")],
                       "a user message isn't selectable in place, so it opens as a page")
    }

    func testUsageShowsOnlyForAMeteredReplyAndOpensItsPanel() async throws {
        let (vm, ui) = rig([question, answer])
        menu(question, vm, ui)
        await waitForElement("Edit")
        XCTAssertFalse(has("Usage and Cost"), "a user message has no usage")

        menu(answer, vm, ui)
        await press("Usage and Cost")
        XCTAssertTrue(ui.usageExpanded.contains("m2"))
    }

    func testDeleteAsksInPlaceAndDeleteFromHereTakesWhatFollows() async throws {
        let (vm, ui) = rig([question, answer])
        vm.treeMessages = [question, answer]
        menu(question, vm, ui)
        await waitForElement("Delete from Here")
        await press("Delete from Here")
        XCTAssertEqual(ui.confirmingDelete?.messageID, "m1")
        XCTAssertEqual(ui.confirmingDelete?.cascade, true)
        XCTAssertEqual(fake.count("ConversationsService/DeleteMessage"), 0, "the menu only asks; the row confirms")

        ui.cancelDelete()
        menu(answer, vm, ui)
        await waitForElement("Delete")
        XCTAssertFalse(has("Delete from Here"), "nothing follows the last message")
        await press("Delete")
        XCTAssertEqual(ui.confirmingDelete?.messageID, "m2")
        XCTAssertEqual(ui.confirmingDelete?.cascade, false)
    }

    func testEditStartsEditingThatMessage() async throws {
        let (vm, ui) = rig([question, answer])
        menu(question, vm, ui)
        await press("Edit")
        XCTAssertEqual(vm.editingMessage?.id, "m1")
    }

    func testRegenerateAndReadAreHeldWhileAReplyStreams() async throws {
        let vm = SnapshotStubs.makeConversationViewModel(conversation: PagesBoard.conversation, client: app.client,
                                                         messages: [question, answer], contexts: PagesBoard.contexts,
                                                         streamRunID: "run-1", streamingText: "Still going")
        menu(answer, vm, ConversationUIState())
        await waitForElement("Regenerate")
        XCTAssertTrue(try XCTUnwrap(element("Regenerate")).accessibilityTraits.contains(.notEnabled))
        XCTAssertTrue(try XCTUnwrap(element("Read")).accessibilityTraits.contains(.notEnabled))
        XCTAssertFalse(try XCTUnwrap(element("Copy")).accessibilityTraits.contains(.notEnabled))
    }

    // MARK: Accounts

    private func isolatedAccounts() -> AccountManager {
        let name = "psmith-fake-settings-\(UUID().uuidString.prefix(8))"
        suites.append(name)
        let m = AccountManager(store: AccountStore(defaults: UserDefaults(suiteName: name)!))
        managers.append(m)
        return m
    }

    private func serveLogin() {
        fake.on("AuthService/Login") { body in
            let req = (try? Psmith_V1_LoginRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_LoginResponse.with {
                $0.sessionToken = "session-\(req.username)"
                $0.user = .with { $0.id = "u-\(req.username)"; $0.username = req.username }
            })
        }
    }

    func testAccountsListsEachAccountAndSwitchesInPlace() async throws {
        serveLogin()
        let accounts = isolatedAccounts()
        try await accounts.addAccount(host: fake.url, username: "jdp", password: "pw")
        try await accounts.addAccount(host: fake.url, username: "second", password: "pw")
        let first = try XCTUnwrap(accounts.accounts.first { $0.username == "jdp" })
        let second = try XCTUnwrap(accounts.accounts.first { $0.username == "second" })
        XCTAssertEqual(accounts.activeAccountID, second.id)
        page(accounts: accounts) { SettingsAccounts() }
        await waitForElement("Switch to jdp")
        await waitForElement("Current account")
        await waitForLabel("127.0.0.1")
        await waitForLabel("Swipe an account to remove it.")

        await press("Switch to jdp")
        XCTAssertEqual(accounts.activeAccountID, first.id)
        await waitForElement("Switch to second")
    }

    func testSigningOutEndsTheSessionAndKeepsTheAccount() async throws {
        serveLogin()
        let accounts = isolatedAccounts()
        try await accounts.addAccount(host: fake.url, username: "jdp", password: "pw")
        let id = try XCTUnwrap(accounts.activeAccountID)
        XCTAssertTrue(accounts.isSignedIn(id))
        page(accounts: accounts) { SettingsAccounts() }
        await waitForLabel("Ends this session on the server.")
        await press(containing: "Sign Out of")
        await waitFor("the account stayed signed in") { !accounts.isSignedIn(id) }
        await waitForCall("AuthService/Logout")
        XCTAssertEqual(accounts.accounts.map(\.username), ["jdp"], "signing out must not drop the account")
    }

    // MARK: Privacy

    private func privacy(_ authorization: CLAuthorizationStatus, enabled: Bool = true, city: String? = nil,
                         coordinates: String? = nil, lastFix: Date? = nil, now: Date = .now,
                         opened: @escaping () -> Void = {}) {
        page {
            SettingsPrivacyScreen(enabled: .constant(enabled), authorization: authorization, city: city,
                                  coordinates: coordinates, lastFix: lastFix, openSettings: opened, now: now)
        }
    }

    func testPrivacyShowsWhatWouldRideAlongOnceGranted() async throws {
        let now = Date()
        privacy(.authorizedWhenInUse, city: "Brooklyn, NY", coordinates: "40.68, −73.94", lastFix: now.addingTimeInterval(-240), now: now)
        await waitForLabel("While using the app")
        await waitForLabel("Brooklyn, NY")
        await waitForLabel("40.68, −73.94")
        await waitForLabel("4 min ago")

        privacy(.authorizedAlways, coordinates: nil)
        await waitForLabel("Always")
        await waitForLabel("Acquiring location…")

        privacy(.authorizedAlways, enabled: false, city: "Brooklyn, NY", coordinates: "40.68, −73.94")
        await waitForLabel("Always")
        XCTAssertFalse(hasText("40.68"), "with the switch off nothing rides along, so nothing is listed")
    }

    func testPrivacyNamesEachPermissionStateAndOffersSettingsWhenDenied() async throws {
        var opened = 0
        privacy(.denied) { opened += 1 }
        await waitForLabel("Denied")
        await press("Open iOS Settings")
        XCTAssertEqual(opened, 1)

        privacy(.notDetermined)
        await waitForLabel("Not asked yet")
        XCTAssertFalse(has("Open iOS Settings"))
        privacy(.restricted)
        await waitForLabel("Restricted")
    }
}
