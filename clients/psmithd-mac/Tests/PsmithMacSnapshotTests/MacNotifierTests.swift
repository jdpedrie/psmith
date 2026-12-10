import Testing
import AppKit
import UserNotifications
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The "reply ready" notifier against a recording notification center:
/// nothing here reaches the system's, so no banner is posted and no
/// permission prompt can appear.
@Suite(.serialized)
@MainActor
struct MacNotifierTests {
    /// Stands in for UNUserNotificationCenter: answers with the status a
    /// test set and keeps what it was asked to do.
    final class RecordingCenter: NotificationCenterClient, @unchecked Sendable {
        let status: Locked<UNAuthorizationStatus>
        let grants = Locked(true)
        let addError = Locked<Error?>(nil)
        let asked = Locked<[UNAuthorizationOptions]>([])
        let posted = Locked<[UNNotificationRequest]>([])
        let delegates = Locked<[ObjectIdentifier]>([])

        init(_ status: UNAuthorizationStatus) { self.status = Locked(status) }

        func setDelegate(_ delegate: UNUserNotificationCenterDelegate?) {
            if let delegate { delegates.value.append(ObjectIdentifier(delegate)) }
        }

        func authorizationStatus(_ done: @escaping @Sendable (UNAuthorizationStatus) -> Void) {
            let s = status.value
            // Off the main thread, as the system calls back.
            DispatchQueue.global().async { done(s) }
        }

        func requestAuthorization(options: UNAuthorizationOptions, _ done: @escaping @Sendable (Bool) -> Void) {
            asked.value.append(options)
            let granted = grants.value
            DispatchQueue.global().async { done(granted) }
        }

        func add(_ request: UNNotificationRequest, _ done: @escaping @Sendable (Error?) -> Void) {
            posted.value.append(request)
            done(addError.value)
        }
    }

    private struct Rig {
        let notifier: MacNotifier
        let center: RecordingCenter
        let prefs: AppPreferences
        let navigator: Navigator
        let active: Locked<Bool>
        let activations: Locked<Int>
    }

    /// `AppPreferences` writes its switch through to the defaults; the
    /// key is put back as it was when the test ends.
    private func withRig(_ status: UNAuthorizationStatus, notify: Bool = true,
                         _ body: (Rig) async throws -> Void) async rethrows {
        let key = "psmith.appPrefs.notifyOnUnfocusedCompletion"
        let saved = UserDefaults.standard.object(forKey: key)
        defer {
            if let saved { UserDefaults.standard.set(saved, forKey: key) } else { UserDefaults.standard.removeObject(forKey: key) }
        }
        let prefs = AppPreferences()
        prefs.notifyOnUnfocusedCompletion = notify
        let navigator = Navigator()
        let center = RecordingCenter(status)
        let active = Locked(false)
        let activations = Locked(0)
        let notifier = MacNotifier(prefs: prefs, navigator: navigator, center: center,
                                   isAppActive: { active.value }, activateApp: { activations.value += 1 })
        try await body(Rig(notifier: notifier, center: center, prefs: prefs, navigator: navigator, active: active, activations: activations))
    }

    private func settle(_ seconds: Double = 0.4) async {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end {
            try? await Task.sleep(for: .milliseconds(20))
        }
    }

    private func waitFor(_ cond: () -> Bool) async -> Bool {
        let end = Date().addingTimeInterval(4)
        while !cond() && Date() < end { try? await Task.sleep(for: .milliseconds(20)) }
        return cond()
    }

    private func complete(_ rig: Rig, title: String? = "Trip to Lisbon") {
        rig.notifier.generationCompleted(conversationID: "conv-7", conversationTitle: title,
                                         messageID: "msg-9", preview: "Here is the three-day plan.")
    }

    @Test
    func theNotifierTakesTheCentersDelegateSoClicksReachIt() async {
        await withRig(.authorized) { rig in
            #expect(rig.center.delegates.value == [ObjectIdentifier(rig.notifier)])
        }
    }

    @Test
    func aReplyFinishedInTheBackgroundPostsOneNotificationNamingTheConversation() async throws {
        try await withRig(.authorized) { rig in
            complete(rig)
            #expect(await waitFor { rig.center.posted.value.count == 1 })
            let content = try #require(rig.center.posted.value.first).content
            #expect(content.title == "Psmith")
            #expect(content.subtitle == "Trip to Lisbon")
            #expect(content.body == "Here is the three-day plan.")
            #expect(content.userInfo["conversation_id"] as? String == "conv-7")
            #expect(content.threadIdentifier == "conversation:conv-7", "one conversation's notifications stack together")
            #expect(content.sound != nil)
            #expect(rig.center.posted.value.first?.trigger == nil, "delivered now, not scheduled")
            #expect(rig.center.asked.value.isEmpty, "already allowed, so nothing is asked")
        }
    }

    @Test
    func anUntitledConversationIsCalledUntitledAndAFailedPostIsSwallowed() async {
        await withRig(.provisional) { rig in
            rig.center.addError.value = FakeBackend.Failure("internal", "notification center is busy")
            complete(rig, title: nil)
            #expect(await waitFor { rig.center.posted.value.count == 1 })
            #expect(rig.center.posted.value.first?.content.subtitle == "Untitled")
        }
    }

    @Test
    func nothingIsPostedWhileTheAppIsInFront() async {
        await withRig(.authorized) { rig in
            rig.active.value = true
            complete(rig)
            await settle()
            #expect(rig.center.posted.value.isEmpty, "the reader is already looking at the reply")
            rig.active.value = false
            complete(rig)
            #expect(await waitFor { rig.center.posted.value.count == 1 })
        }
    }

    @Test
    func nothingIsPostedOrAskedWithTheSettingOff() async {
        await withRig(.notDetermined, notify: false) { rig in
            complete(rig)
            await settle()
            #expect(rig.center.posted.value.isEmpty)
            #expect(rig.center.asked.value.isEmpty, "permission is only asked for when a notification is due")
            rig.prefs.notifyOnUnfocusedCompletion = true
            complete(rig)
            #expect(await waitFor { rig.center.posted.value.count == 1 })
        }
    }

    @Test
    func permissionIsAskedOnTheFirstNotificationAndAYesPostsIt() async {
        await withRig(.notDetermined) { rig in
            complete(rig)
            #expect(await waitFor { rig.center.posted.value.count == 1 })
            #expect(rig.center.asked.value == [[.alert, .sound]])
        }
    }

    @Test
    func leftToItselfTheNotifierAsksTheAppWhetherItIsInFront() async {
        let key = "psmith.appPrefs.notifyOnUnfocusedCompletion"
        let saved = UserDefaults.standard.object(forKey: key)
        defer {
            if let saved { UserDefaults.standard.set(saved, forKey: key) } else { UserDefaults.standard.removeObject(forKey: key) }
        }
        let prefs = AppPreferences()
        prefs.notifyOnUnfocusedCompletion = true
        let center = RecordingCenter(.authorized)
        let notifier = MacNotifier(prefs: prefs, navigator: Navigator(), center: center)
        notifier.generationCompleted(conversationID: "conv-7", conversationTitle: "Trip to Lisbon", messageID: "msg-9", preview: "Done.")
        // The test process is never the active app, so this is a reply
        // finished in the background.
        #expect(!NSApp.isActive)
        #expect(await waitFor { center.posted.value.count == 1 })
    }

    @Test
    func aNoToPermissionPostsNothing() async {
        await withRig(.notDetermined) { rig in
            rig.center.grants.value = false
            complete(rig)
            #expect(await waitFor { rig.center.asked.value.count == 1 })
            await settle()
            #expect(rig.center.posted.value.isEmpty)
        }
    }

    @Test
    func deniedPermissionPostsNothingAndDoesNotAskAgain() async {
        await withRig(.denied) { rig in
            complete(rig)
            await settle()
            #expect(rig.center.posted.value.isEmpty)
            #expect(rig.center.asked.value.isEmpty)
        }
    }

    @Test
    func aClickedNotificationBringsTheAppForwardAndAsksForItsConversation() async {
        await withRig(.authorized) { rig in
            rig.notifier.opened(conversationID: "conv-7")
            #expect(await waitFor { rig.navigator.pendingConversationSelection == "conv-7" })
            #expect(rig.activations.value == 1)

            // One with no conversation on it still brings the app forward
            // and leaves the selection alone.
            rig.navigator.pendingConversationSelection = nil
            rig.notifier.opened(conversationID: nil)
            #expect(await waitFor { rig.activations.value == 2 })
            #expect(rig.navigator.pendingConversationSelection == nil)
        }
    }
}
