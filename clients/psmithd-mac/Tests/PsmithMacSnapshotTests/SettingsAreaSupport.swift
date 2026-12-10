import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// An `AccountManager` for one test, on a defaults suite of its own, so a
/// test never reads or writes the accounts the app keeps.
///
/// `AccountManager` files each account's session token and cache under
/// Application Support by the account's id. The ids here are made for the
/// test, and `tearDown` removes what was filed under them.
@MainActor
final class SettingsAccountsRig {
    let suite = "psmith-mac-settings-tests-\(UUID().uuidString)"
    let store: AccountStore
    private(set) lazy var manager = AccountManager(store: store)
    private var seeded: [UUID] = []

    init() {
        store = AccountStore(defaults: UserDefaults(suiteName: suite)!)
    }

    deinit {
        // A test that only reads remembered accounts has nothing else to undo.
        UserDefaults.standard.removePersistentDomain(forName: suite)
    }

    /// Accounts as a previous launch left them: remembered, not signed in.
    /// Call before the first use of `manager`.
    func remember(_ accounts: [Account], active: UUID? = nil) {
        store.saveAccounts(accounts)
        store.saveActiveID(active ?? accounts.first?.id)
        seeded += accounts.map(\.id)
    }

    func tearDown() async {
        let ids = Set(seeded + manager.accounts.map(\.id))
        for account in manager.accounts { await manager.removeAccount(id: account.id) }
        UserDefaults.standard.removePersistentDomain(forName: suite)
        guard let support = try? PsmithStorage.supportRoot() else { return }
        for id in ids {
            try? FileManager.default.removeItem(at: support.appendingPathComponent("Psmith/Accounts/\(id.uuidString)", isDirectory: true))
            try? FileManager.default.removeItem(at: support.appendingPathComponent("PsmithAccounts/session-\(id.uuidString).token"))
        }
    }

    /// The ids of every account this rig has seen, for a test that removes
    /// one through the pane and still wants its files gone.
    func track(_ id: UUID) { seeded.append(id) }
}

/// Puts `UserDefaults.standard` keys back the way a test found them.
struct SettingsDefaultsGuard {
    private let saved: [(key: String, value: Any?)]

    init(_ keys: [String]) {
        saved = keys.map { ($0, UserDefaults.standard.object(forKey: $0)) }
    }

    func restore() {
        for (key, value) in saved {
            if let value { UserDefaults.standard.set(value, forKey: key) } else { UserDefaults.standard.removeObject(forKey: key) }
        }
    }

    static let appearanceKeys = [
        "psmith.theme.id", "psmith.appPrefs.fontScale", "psmith.appPrefs.showTurnDetails",
        "psmith.appPrefs.notifyOnUnfocusedCompletion",
    ]
}

/// Stands where the system browser would: a view's `openURL` lands here
/// and goes no further.
@MainActor
final class SettingsRecordingBrowser {
    private(set) var opened: [URL] = []

    var action: OpenURLAction {
        OpenURLAction { url in
            MainActor.assumeIsolated { self.opened.append(url) }
            return .handled
        }
    }
}

/// The server's side of sign-in and the probe, as most tests here want it.
enum SettingsAuthFixtures {
    nonisolated static func user(_ name: String) -> Psmith_V1_User {
        var u = Psmith_V1_User()
        u.id = "user-\(name)"
        u.username = name
        return u
    }

    /// Answers Probe with a version, Login for `password` only, and WhoAmI.
    static func serve(_ backend: FakeBackend, version: String = "1.4.2", password: String = "correct-horse") {
        var probe = Psmith_V1_ProbeResponse()
        probe.server = "psmithd"
        probe.version = version
        backend.stub("AuthService/Probe", probe)
        let last = Locked("")
        backend.on("AuthService/Login") { (req: Psmith_V1_LoginRequest) in
            guard req.password == password else { throw FakeBackend.Failure("unauthenticated", "invalid username or password") }
            last.value = req.username
            var out = Psmith_V1_LoginResponse()
            out.sessionToken = "token-\(req.username)"
            out.user = user(req.username)
            return out
        }
        backend.on("AuthService/WhoAmI") { (_: Psmith_V1_WhoAmIRequest) in
            var out = Psmith_V1_WhoAmIResponse()
            out.user = user(last.value)
            return out
        }
    }
}

extension Bench {
    /// "127.0.0.1:51234" for a fake server, as the Accounts pane writes it.
    static func settingsHostPort(_ url: URL) -> String {
        "\(url.host ?? ""):\(url.port ?? 0)"
    }

    /// Clicks near an element's trailing edge: for a row that holds a
    /// smaller control of its own nearer the leading edge.
    @discardableResult
    func settingsClickTrailing(_ e: NSObject, inset: CGFloat = 16, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        guard let f = frame(e), window.contentView!.bounds.contains(CGPoint(x: f.maxX - inset, y: f.midY)) else {
            Issue.record("“\(MacE2E.name(e))” is not inside the window", sourceLocation: sourceLocation)
            return false
        }
        await click(at: CGPoint(x: f.maxX - inset, y: f.midY))
        return true
    }
}
