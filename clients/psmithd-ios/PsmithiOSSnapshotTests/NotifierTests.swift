import SwiftUI
import UIKit
import UserNotifications
import XCTest
@testable import PsmithiOS
import PsmithKit
import PsmithUI

/// A notification centre with a set permission state. It never shows the
/// system prompt; it records what was asked for and what was delivered.
final class FakeNotificationCenter: NotificationCentering, @unchecked Sendable {
    private let lock = NSLock()
    private var _status: UNAuthorizationStatus
    private var _grants: Bool
    private var _asked: [UNAuthorizationOptions] = []
    private var _delivered: [UNNotificationRequest] = []
    private weak var _delegate: (any UNUserNotificationCenterDelegate)?

    init(status: UNAuthorizationStatus, grants: Bool = true) {
        _status = status
        _grants = grants
    }

    var delegate: (any UNUserNotificationCenterDelegate)? {
        get { lock.withLock { _delegate } }
        set { lock.withLock { _delegate = newValue } }
    }
    var asked: [UNAuthorizationOptions] { lock.withLock { _asked } }
    var delivered: [UNNotificationRequest] { lock.withLock { _delivered } }

    func authorizationStatus(_ done: @escaping @Sendable (UNAuthorizationStatus) -> Void) {
        let status = lock.withLock { _status }
        DispatchQueue.global().async { done(status) }
    }

    func requestAuthorization(options: UNAuthorizationOptions, completionHandler: @escaping @Sendable (Bool, (any Error)?) -> Void) {
        let granted = lock.withLock {
            _asked.append(options)
            _status = _grants ? .authorized : .denied
            return _grants
        }
        DispatchQueue.global().async { completionHandler(granted, nil) }
    }

    func add(_ request: UNNotificationRequest, withCompletionHandler: (@Sendable ((any Error)?) -> Void)?) {
        lock.withLock { _delivered.append(request) }
        withCompletionHandler?(nil)
    }
}

@MainActor
final class NotifierTests: XCTestCase {
    private var savedPref: Bool!

    override func setUp() async throws {
        savedPref = AppPreferences().notifyOnUnfocusedCompletion
    }

    override func tearDown() async throws {
        AppPreferences().notifyOnUnfocusedCompletion = savedPref
    }

    private func rig(status: UNAuthorizationStatus, grants: Bool = true, active: Bool = false, notify: Bool = true)
        -> (iOSNotifier, FakeNotificationCenter, iOSNavigator) {
        let prefs = AppPreferences()
        prefs.notifyOnUnfocusedCompletion = notify
        let center = FakeNotificationCenter(status: status, grants: grants)
        let navigator = iOSNavigator()
        let notifier = iOSNotifier(prefs: prefs, navigator: navigator, center: center, appIsActive: { active })
        return (notifier, center, navigator)
    }

    private func finish(_ notifier: iOSNotifier, title: String? = "Trip plan") {
        notifier.generationCompleted(conversationID: "conv-7", conversationTitle: title, messageID: "m-1",
                                     preview: "Here is the itinerary.")
    }

    /// Lets the permission callbacks and the main-actor hop behind them run.
    private func settle(until done: () -> Bool = { false }) async {
        for _ in 0..<40 {
            if done() { return }
            try? await Task.sleep(for: .milliseconds(10))
        }
    }

    func testTheNotifierTakesTheCentresDelegate() {
        let (notifier, center, _) = rig(status: .authorized)
        XCTAssertTrue(center.delegate === notifier)
    }

    func testAnAllowedReplyIsDeliveredWithItsConversation() async throws {
        let (notifier, center, _) = rig(status: .authorized)
        finish(notifier)
        await settle { !center.delivered.isEmpty }

        let request = try XCTUnwrap(center.delivered.first)
        XCTAssertEqual(center.delivered.count, 1)
        XCTAssertEqual(request.content.title, "Psmith")
        XCTAssertEqual(request.content.subtitle, "Trip plan")
        XCTAssertEqual(request.content.body, "Here is the itinerary.")
        XCTAssertEqual(request.content.userInfo["conversation_id"] as? String, "conv-7")
        XCTAssertEqual(request.content.threadIdentifier, "conversation:conv-7")
        XCTAssertNotNil(request.content.sound)
        XCTAssertNil(request.trigger, "a reply notification is immediate")
        XCTAssertTrue(center.asked.isEmpty, "asked again for a permission already given")
    }

    func testAnUntitledConversationSaysSo() async throws {
        let (notifier, center, _) = rig(status: .provisional)
        finish(notifier, title: nil)
        await settle { !center.delivered.isEmpty }
        XCTAssertEqual(center.delivered.first?.content.subtitle, "Untitled")
    }

    func testNothingIsSentWhileTheAppIsActive() async {
        let (notifier, center, _) = rig(status: .authorized, active: true)
        finish(notifier)
        await settle()
        XCTAssertTrue(center.delivered.isEmpty)
    }

    func testNothingIsSentWithThePreferenceOff() async {
        let (notifier, center, _) = rig(status: .notDetermined, notify: false)
        finish(notifier)
        await settle()
        XCTAssertTrue(center.delivered.isEmpty)
        XCTAssertTrue(center.asked.isEmpty, "the permission prompt showed with notifications turned off")
    }

    func testADeniedPermissionSendsNothingAndDoesNotAsk() async {
        let (notifier, center, _) = rig(status: .denied)
        finish(notifier)
        await settle()
        XCTAssertTrue(center.delivered.isEmpty)
        XCTAssertTrue(center.asked.isEmpty)
    }

    func testTheFirstReplyAsksAndDeliversOnceAllowed() async {
        let (notifier, center, _) = rig(status: .notDetermined, grants: true)
        finish(notifier)
        await settle { !center.delivered.isEmpty }
        XCTAssertEqual(center.asked, [[.alert, .sound]])
        XCTAssertEqual(center.delivered.count, 1)
    }

    func testTheFirstReplyAsksAndStaysQuietWhenRefused() async {
        let (notifier, center, _) = rig(status: .notDetermined, grants: false)
        finish(notifier)
        await settle { !center.asked.isEmpty }
        await settle()
        XCTAssertEqual(center.asked.count, 1)
        XCTAssertTrue(center.delivered.isEmpty)
    }

    func testOpeningANotificationQueuesItsConversation() {
        let (notifier, _, navigator) = rig(status: .authorized)
        notifier.opened(conversationID: nil)
        XCTAssertNil(navigator.pendingConversationSelection)
        notifier.opened(conversationID: "conv-7")
        XCTAssertEqual(navigator.pendingConversationSelection, "conv-7")
    }

    // MARK: Settings › Notifications

    private func mountSettings(_ center: FakeNotificationCenter, prefs: AppPreferences,
                               opened: @escaping () -> Void = {}) -> IKEventHost {
        IKEventHost(SettingsPushed {
            SettingsNotifications(center: center, openSystemSettings: opened).environment(prefs)
        }.settingsEnvironment(SettingsBoard.app()))
    }

    func testSettingsShowsADeniedPermissionAndOpensSystemSettings() async {
        let prefs = AppPreferences()
        var opened = 0
        let host = mountSettings(FakeNotificationCenter(status: .denied), prefs: prefs) { opened += 1 }
        await settle { host.has("Open iOS Settings") }
        host.settle()
        XCTAssertTrue(host.labels().contains { $0.contains("Off in iOS Settings") }, "\(host.labels())")
        host.press("Open iOS Settings")
        XCTAssertEqual(opened, 1)
    }

    func testSettingsShowsAnAllowedPermission() async {
        let host = mountSettings(FakeNotificationCenter(status: .authorized), prefs: AppPreferences())
        await settle { host.labels().contains { $0.contains("Allowed") } }
        host.settle()
        XCTAssertTrue(host.labels().contains { $0.contains("Allowed") }, "\(host.labels())")
        XCTAssertFalse(host.has("Open iOS Settings"))
    }

    /// Turning the switch on asks iOS straight away; off never asks.
    func testTurningNotificationsOnAsksForPermission() async {
        let prefs = AppPreferences()
        prefs.notifyOnUnfocusedCompletion = true
        let center = FakeNotificationCenter(status: .notDetermined, grants: true)
        let host = mountSettings(center, prefs: prefs)
        await settle { host.labels().contains { $0.contains("Not asked yet") } }
        host.settle()
        XCTAssertTrue(host.labels().contains { $0.contains("Not asked yet") }, "\(host.labels())")

        host.press("Notify when a reply finishes")
        XCTAssertFalse(prefs.notifyOnUnfocusedCompletion)
        await settle()
        XCTAssertTrue(center.asked.isEmpty, "turning notifications off asked for permission")

        host.press("Notify when a reply finishes")
        XCTAssertTrue(prefs.notifyOnUnfocusedCompletion)
        await settle { !center.asked.isEmpty }
        XCTAssertEqual(center.asked, [[.alert, .sound]])
        await settle { host.labels().contains { $0.contains("Allowed") } }
        host.settle()
        XCTAssertTrue(host.labels().contains { $0.contains("Allowed") }, "\(host.labels())")
    }

    func testTurningNotificationsOnWhenRefusedShowsDenied() async {
        let prefs = AppPreferences()
        prefs.notifyOnUnfocusedCompletion = false
        let center = FakeNotificationCenter(status: .notDetermined, grants: false)
        let host = mountSettings(center, prefs: prefs)
        await settle { host.labels().contains { $0.contains("Not asked yet") } }
        host.press("Notify when a reply finishes")
        await settle { host.has("Open iOS Settings") }
        host.settle()
        XCTAssertEqual(center.asked.count, 1)
        XCTAssertTrue(host.has("Open iOS Settings"), "\(host.labels())")
    }

    func testTurningNotificationsOnWhenAlreadyDeniedDoesNotAsk() async {
        let prefs = AppPreferences()
        prefs.notifyOnUnfocusedCompletion = false
        let center = FakeNotificationCenter(status: .denied)
        let host = mountSettings(center, prefs: prefs)
        await settle { host.has("Open iOS Settings") }
        host.press("Notify when a reply finishes")
        await settle()
        XCTAssertTrue(prefs.notifyOnUnfocusedCompletion)
        XCTAssertTrue(center.asked.isEmpty)
        XCTAssertTrue(host.has("Open iOS Settings"))
    }

    func testPermissionMapsFromTheSystemStatus() {
        XCTAssertEqual(NotificationPermission(.notDetermined), .notAsked)
        XCTAssertEqual(NotificationPermission(.denied), .denied)
        XCTAssertEqual(NotificationPermission(.authorized), .allowed)
        XCTAssertEqual(NotificationPermission(.provisional), .allowed)
        XCTAssertEqual(NotificationPermission(.ephemeral), .allowed)
    }

    // MARK: Background time

    func testBackgroundKeeperHoldsOneTokenUntilEnded() {
        let keeper = BackgroundTaskKeeper()
        XCTAssertFalse(keeper.isHoldingToken)
        keeper.end()
        XCTAssertFalse(keeper.isHoldingToken, "ending with nothing held took a token")
        keeper.extend()
        XCTAssertTrue(keeper.isHoldingToken)
        keeper.extend(name: "again")
        XCTAssertTrue(keeper.isHoldingToken)
        keeper.end()
        XCTAssertFalse(keeper.isHoldingToken)
    }
}
