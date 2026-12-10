import UIKit
import Foundation
import Observation
import UserNotifications

import PsmithKit
import PsmithUI

/// iOS counterpart to MacNotifier. Drives "your reply is ready" local
/// notifications via `UNUserNotificationCenter`; mirrors the same
/// suppression rule (no notification when the app is currently
/// active). Click handling routes through `iOSNavigator` so the
/// active tab + conversation selection survive the focus hop.
///
/// Wired into the env at app construction time
/// (`.environment(\.notifier, sharedIOSNotifier)`); the
/// `ConversationViewModel`'s `onAssistantTurnComplete` closure reads
/// it at conversation-mount time.
@MainActor
final class iOSNotifier: NSObject, UNUserNotificationCenterDelegate, Notifier {
    private let prefs: AppPreferences
    private let navigator: iOSNavigator
    private let center: any NotificationCentering
    private let appIsActive: @MainActor () -> Bool

    init(prefs: AppPreferences, navigator: iOSNavigator,
         center: any NotificationCentering = UNUserNotificationCenter.current(),
         appIsActive: @escaping @MainActor () -> Bool = { UIApplication.shared.applicationState == .active }) {
        self.prefs = prefs
        self.navigator = navigator
        self.center = center
        self.appIsActive = appIsActive
        super.init()
        center.delegate = self
    }

    func generationCompleted(
        conversationID: String,
        conversationTitle: String?,
        messageID: String,
        preview: String
    ) {
        guard prefs.notifyOnUnfocusedCompletion else { return }
        // Don't fire when the app is currently active — the user is
        // already looking at the result.
        if appIsActive() { return }

        ensurePermission { [weak self] granted in
            guard granted, let self else { return }
            Task { @MainActor in
                self.deliver(
                    conversationID: conversationID,
                    title: conversationTitle ?? "Untitled",
                    preview: preview
                )
            }
        }
    }

    private func ensurePermission(_ done: @escaping @Sendable (Bool) -> Void) {
        let center = center
        center.authorizationStatus { status in
            switch status {
            case .authorized, .provisional:
                done(true)
            case .denied:
                done(false)
            case .notDetermined:
                center.requestAuthorization(options: [.alert, .sound]) { granted, _ in done(granted) }
            @unknown default:
                done(false)
            }
        }
    }

    private func deliver(conversationID: String, title: String, preview: String) {
        let content = UNMutableNotificationContent()
        content.title = "Psmith"
        content.subtitle = title
        content.body = preview
        content.sound = .default
        content.userInfo = ["conversation_id": conversationID]
        // Groups consecutive notifications per conversation in
        // Notification Center — same key the Mac uses.
        content.threadIdentifier = "conversation:\(conversationID)"

        let req = UNNotificationRequest(
            identifier: UUID().uuidString,
            content: content,
            trigger: nil
        )
        center.add(req) { error in
            if let error {
                NSLog("iOSNotifier: add request failed: \(error)")
            }
        }
    }

    // MARK: - UNUserNotificationCenterDelegate

    /// Called when a notification arrives while the app IS active.
    /// We've already filtered for inactive-only delivery upstream so
    /// this is defensive — drop the in-app banner because the user is
    /// already here.
    nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) {
        completionHandler([])
    }

    /// User tapped the notification. Hop to the Chats tab + queue a
    /// pending conversation selection that ChatsRoot will consume on
    /// next appear. Completion handler called immediately on the
    /// delivering thread per Swift 6 strict-concurrency
    /// (the same shape MacNotifier uses).
    nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        let userInfo = response.notification.request.content.userInfo
        let convID = userInfo["conversation_id"] as? String
        completionHandler()
        Task { @MainActor in opened(conversationID: convID) }
    }

    func opened(conversationID: String?) {
        if let conversationID {
            navigator.pendingConversationSelection = conversationID
        }
    }
}

/// What the app needs from `UNUserNotificationCenter`, so the permission
/// states and the delivered request can be checked without the system
/// prompt.
protocol NotificationCentering: AnyObject, Sendable {
    var delegate: (any UNUserNotificationCenterDelegate)? { get set }
    func authorizationStatus(_ done: @escaping @Sendable (UNAuthorizationStatus) -> Void)
    func requestAuthorization(options: UNAuthorizationOptions, completionHandler: @escaping @Sendable (Bool, (any Error)?) -> Void)
    func add(_ request: UNNotificationRequest, withCompletionHandler: (@Sendable ((any Error)?) -> Void)?)
}

extension UNUserNotificationCenter: NotificationCentering {
    func authorizationStatus(_ done: @escaping @Sendable (UNAuthorizationStatus) -> Void) {
        getNotificationSettings { done($0.authorizationStatus) }
    }
}

/// Module-level shared instance — same pattern as `sharedNotifier` on
/// Mac. Lazily constructed on first access so the prefs + navigator
/// singletons are guaranteed live.
@MainActor
let sharedIOSNotifier: iOSNotifier = iOSNotifier(
    prefs: sharedAppPreferences,
    navigator: sharedIOSNavigator
)
