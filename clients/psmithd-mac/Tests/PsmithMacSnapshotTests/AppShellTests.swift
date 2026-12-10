import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The app around the conversation: the window's mode and chrome, the
/// menu commands, the account gate, the signed-in gate, the main window's
/// routing, and the small platform pieces. Everything runs in offscreen
/// windows; the real Settings window and the Dock of any other process
/// are never touched.
@Suite(.serialized)
@MainActor
struct AppShellTests {
    // MARK: Rig

    private func offscreenWindow(_ size: NSSize, titled: Bool = true) -> NSWindow {
        let w = NSWindow(contentRect: NSRect(origin: .zero, size: size),
                         styleMask: titled ? [.titled, .closable, .resizable, .miniaturizable] : [.borderless],
                         backing: .buffered, defer: false)
        w.isReleasedWhenClosed = false
        w.setFrameOrigin(NSPoint(x: -10_000, y: -10_000))
        return w
    }

    private func pump(_ seconds: Double) async {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end {
            Self.spin()
            await Task.yield()
        }
    }

    nonisolated private static func spin() {
        RunLoop.main.run(until: Date().addingTimeInterval(0.02))
    }

    /// An account manager on its own defaults suite, holding one account
    /// on `host`. The suite is emptied before and after.
    private func withAccounts(host: URL?, _ body: @MainActor (AccountManager) async throws -> Void) async rethrows {
        let suite = "psmith-mac-appshell-tests"
        let defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
        defer { defaults.removePersistentDomain(forName: suite) }
        let store = AccountStore(defaults: defaults)
        if let host {
            store.append(Account(host: host, username: "ada", createdAt: Date(timeIntervalSince1970: 1_743_465_600)), makeActive: true)
        }
        try await body(AccountManager(store: store))
    }

    private func signedIn(_ backend: FakeBackend) -> BenchWorld {
        let world = BenchWorld(backend: backend)
        world.app.authState.setAuthenticated(SnapshotFixtures.user())
        return world
    }

    // MARK: Window mode

    @Test
    func aWindowThatNearlyFillsTheScreenIsZoomedAndASmallOneIsNormal() throws {
        let screen = try #require(NSScreen.main).visibleFrame
        let state = WindowState()
        let small = offscreenWindow(NSSize(width: screen.width * 0.5, height: screen.height * 0.5), titled: false)
        state.mode = .zoomed
        state.update(from: small)
        #expect(state.mode == .normal)

        let big = offscreenWindow(NSSize(width: screen.width * 0.95, height: screen.height * 0.95), titled: false)
        state.update(from: big)
        #expect(state.mode == .zoomed)

        // Wide enough but short: both axes have to reach 90%.
        let wide = offscreenWindow(NSSize(width: screen.width * 0.95, height: screen.height * 0.5), titled: false)
        state.update(from: wide)
        #expect(state.mode == .normal)
    }

    private final class FullScreenWindow: NSWindow {
        override var styleMask: NSWindow.StyleMask {
            get { super.styleMask.union(.fullScreen) }
            set { super.styleMask = newValue }
        }
    }

    @Test
    func aFullScreenWindowIsFullscreenWhateverItsFrame() {
        let state = WindowState()
        let w = FullScreenWindow(contentRect: NSRect(x: 0, y: 0, width: 300, height: 200), styleMask: [.borderless], backing: .buffered, defer: true)
        w.isReleasedWhenClosed = false
        state.update(from: w)
        #expect(state.mode == .fullscreen)
    }

    // MARK: Window chrome

    @Test
    func theChromeViewConfiguresTheWindowItLandsIn() async {
        let saved = sharedWindowState.mode
        defer { sharedWindowState.mode = saved }
        sharedWindowState.mode = .fullscreen
        let bench = await Bench.mount(Color.clear.background(WindowChrome()), size: CGSize(width: 700, height: 500), titled: true)
        defer { bench.close() }
        #expect(bench.window.toolbar?.identifier == "psmith.main")
        #expect(bench.window.titlebarAppearsTransparent)
        #expect(bench.window.titleVisibility == .hidden)
        #expect(bench.window.contentMinSize == MK.windowFloor)
        #expect(bench.window.appearance?.name == .darkAqua)
        #expect(sharedWindowState.mode == .normal, "the shared mode follows the window the chrome is in")
    }

    @Test
    func aSettingsWindowAndAPanelAreNotAppWindows() {
        // A window can only become main once it is on (here: off) screen.
        let main = offscreenWindow(NSSize(width: 600, height: 400))
        main.orderFront(nil)
        defer { main.orderOut(nil) }
        #expect(AppDelegate.isAppWindow(main))
        let settings = offscreenWindow(NSSize(width: 600, height: 400))
        settings.orderFront(nil)
        defer { settings.orderOut(nil) }
        settings.identifier = NSUserInterfaceItemIdentifier("com_apple_SwiftUI_Settings_window")
        #expect(!AppDelegate.isAppWindow(settings))
        AppDelegate.configure(settings)
        #expect(settings.toolbar == nil, "Settings keeps standard chrome")
        #expect(!settings.titlebarAppearsTransparent)
        let borderless = offscreenWindow(NSSize(width: 600, height: 400), titled: false)
        #expect(!AppDelegate.isAppWindow(borderless))
    }

    @Test
    func aWindowBelowTheFloorIsSnappedUpOnceAndThenLeftToTheUser() {
        let w = offscreenWindow(NSSize(width: 700, height: 400))
        w.orderFront(nil)
        defer { w.orderOut(nil) }
        AppDelegate.configure(w)
        #expect(w.frame.width >= MK.windowFloor.width)
        #expect(w.frame.height >= MK.windowFloor.height)
        #expect(AppDelegate.snappedWindows.contains(ObjectIdentifier(w)))
        // A later pass (a move, a focus change) doesn't resize again.
        w.contentMinSize = NSSize(width: 100, height: 100)
        w.setFrame(NSRect(x: -10_000, y: -10_000, width: 500, height: 300), display: false)
        AppDelegate.configure(w)
        #expect(w.frame.size == NSSize(width: 500, height: 300))
        #expect(w.contentMinSize == MK.windowFloor, "the floor itself is put back every pass")
    }

    @Test
    func trackingFollowsTheLargestVisibleAppWindow() throws {
        let screen = try #require(NSScreen.main).visibleFrame
        let saved = sharedWindowState.mode
        defer { sharedWindowState.mode = saved }
        let big = offscreenWindow(NSSize(width: screen.width, height: screen.height))
        big.orderFront(nil)
        defer { big.orderOut(nil) }
        sharedWindowState.mode = .normal
        AppDelegate.configureAndTrackAllWindows()
        #expect(sharedWindowState.mode == .zoomed)
        #expect(big.toolbar?.identifier == "psmith.main")
    }

    @Test
    func launchingWatchesWindowsSoOneThatAppearsLaterGetsItsChrome() async throws {
        let before = AppDelegate.windowObservers.count
        let savedMode = sharedWindowState.mode
        let savedIcon = NSApplication.shared.applicationIconImage
        defer {
            sharedWindowState.mode = savedMode
            NSApplication.shared.applicationIconImage = savedIcon
        }
        let delegate = AppDelegate()
        delegate.applicationDidFinishLaunching(Notification(name: NSApplication.didFinishLaunchingNotification))
        defer {
            for observer in AppDelegate.windowObservers.dropFirst(before) { NotificationCenter.default.removeObserver(observer) }
            AppDelegate.windowObservers.removeLast(AppDelegate.windowObservers.count - before)
        }
        #expect(AppDelegate.windowObservers.count == before + 7, "key, resize, move, live resize, both full-screen edges, deminiaturize")

        let late = offscreenWindow(NSSize(width: 1200, height: 700))
        late.orderFront(nil)
        defer { late.orderOut(nil) }
        late.toolbar = nil
        late.titlebarAppearsTransparent = false
        NotificationCenter.default.post(name: NSWindow.didMoveNotification, object: late)
        #expect(late.titlebarAppearsTransparent)
        #expect(late.toolbar?.identifier == "psmith.main")

        // The pass runs again shortly after, for a zoom that is still animating.
        late.titlebarAppearsTransparent = false
        await pump(0.8)
        #expect(late.titlebarAppearsTransparent)
    }

    // MARK: Menu commands

    private func items<V: View>(_ view: V) async -> NSMenu {
        let menu = NSHostingMenu(rootView: view)
        menu.update()
        await pump(0.3)
        return menu
    }

    private func choose(_ title: String, in menu: NSMenu) throws {
        let index = try #require(menu.items.firstIndex { $0.title == title })
        menu.performActionForItem(at: index)
    }

    @Test
    func newConversationStartsADraftFromAnyMode() async throws {
        let navigator = Navigator()
        navigator.mode = .settings
        let menu = await items(NewItemCommands(navigator: navigator))
        let item = try #require(menu.items.first)
        #expect(item.title == "New Conversation")
        #expect(item.keyEquivalent == "n" && item.keyEquivalentModifierMask == .command)
        try choose("New Conversation", in: menu)
        await pump(0.2)
        #expect(navigator.draft != nil)
        #expect(navigator.mode == .chats)
    }

    @Test
    func theViewMenuTogglesTheListAsksForAReloadAndZoomsText() async throws {
        let key = "psmith.appPrefs.fontScale"
        let saved = UserDefaults.standard.object(forKey: key)
        defer {
            if let saved { UserDefaults.standard.set(saved, forKey: key) } else { UserDefaults.standard.removeObject(forKey: key) }
        }
        let navigator = Navigator()
        let prefs = AppPreferences()
        prefs.fontScale = 1.0
        var menu = await items(ViewMenuCommands(navigator: navigator, prefs: prefs))
        #expect(menu.items.filter { !$0.isSeparatorItem }.map(\.title)
                == ["Hide Conversation List", "Reload From Server", "Increase Text Size", "Decrease Text Size", "Actual Text Size"])
        let hide = try #require(menu.items.first)
        #expect(hide.keyEquivalent == "s" && hide.keyEquivalentModifierMask == [.control, .command])

        try choose("Hide Conversation List", in: menu)
        await pump(0.3)
        #expect(!navigator.listShown)
        menu = await items(ViewMenuCommands(navigator: navigator, prefs: prefs))
        #expect(menu.items.first?.title == "Show Conversation List", "the item names what it will do")
        try choose("Show Conversation List", in: menu)
        await pump(0.3)
        #expect(navigator.listShown)

        let reloads = Locked(0)
        let observer = NotificationCenter.default.addObserver(forName: .psmithReloadRequested, object: nil, queue: nil) { _ in reloads.value += 1 }
        defer { NotificationCenter.default.removeObserver(observer) }
        try choose("Reload From Server", in: menu)
        #expect(reloads.value == 1)

        try choose("Increase Text Size", in: menu)
        try choose("Increase Text Size", in: menu)
        #expect(abs(prefs.fontScale - 1.2) < 0.0001)
        try choose("Decrease Text Size", in: menu)
        #expect(abs(prefs.fontScale - 1.1) < 0.0001)
        try choose("Actual Text Size", in: menu)
        #expect(prefs.fontScale == 1.0)
        // The scale stops at its limits.
        for _ in 0..<12 { try choose("Decrease Text Size", in: menu) }
        #expect(prefs.fontScale == AppPreferences.minFontScale)
    }

    // MARK: The Settings window's root

    @Test
    func settingsSaysNotSignedInWithNoAccount() async {
        await withAccounts(host: nil) { accounts in
            let bench = await BenchWorld().mount(SettingsWindowRoot().environment(accounts), size: CGSize(width: 480, height: 320))
            defer { bench.close() }
            #expect(bench.has("Not Signed In"))
            #expect(bench.has("Sign in to a server to change its settings."))
            bench.snapshot("not-signed-in")
        }
    }

    @Test
    func settingsShowsTheActiveAccountsPanesOnceItIsSignedIn() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        ShellServer.serveProviders(backend)
        try await withAccounts(host: backend.url) { accounts in
            let app = try #require(accounts.active)
            let world = BenchWorld()
            let bench = await world.mount(SettingsWindowRoot().environment(accounts), size: CGSize(width: 1052, height: 720))
            defer { bench.close() }
            #expect(bench.has("Not Signed In"), "an account that hasn't been checked yet has no settings to show")

            app.authState.setAuthenticated(SnapshotFixtures.user())
            await bench.waitForNoLabel("Not Signed In")
            // The settings are the active account's, loaded from its server.
            await bench.waitForLabel(containing: "Anthropic")
            #expect(backend.count("ModelProvidersService/ListUserModelProviders") > 0)
        }
    }

    // MARK: The account gate

    @Test
    func withNoAccountTheShellAsksForAServer() async {
        await withAccounts(host: nil) { accounts in
            let bench = await BenchWorld().mount(AppShell(accountManager: accounts).environment(accounts), size: CGSize(width: 900, height: 640))
            defer { bench.close() }
            #expect(bench.has("Connect to a Psmith server"))
            #expect(bench.field("Address") != nil)
        }
    }

    @Test
    func withAnAccountTheShellShowsItsRootAndASignedOutOneGetsItsNameBack() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        try await withAccounts(host: backend.url) { accounts in
            let app = try #require(accounts.active)
            let bench = await BenchWorld().mount(AppShell(accountManager: accounts).environment(accounts), size: CGSize(width: 900, height: 640))
            defer { bench.close() }
            #expect(bench.has("In progress"), "the stored session is still being checked")
            #expect(!bench.has("Connect to a Psmith server"))

            // The session turns out to be gone: the form comes back on
            // this account's server with its username filled in.
            app.authState.clear()
            await bench.waitForLabel("Username")
            #expect(bench.field("Username")?.stringValue == "ada")
            #expect(bench.has(containing: "127.0.0.1"))
            #expect(bench.field("Address") == nil, "the server is already known")
        }
    }

    // MARK: The account menu

    @Test
    func theAccountMenuSwitchesAccountsOpensAccountsSettingsAndSignsOut() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        try await withAccounts(host: backend.url) { accounts in
            // A second account, on a server that is never contacted here.
            let suite = UserDefaults(suiteName: "psmith-mac-appshell-tests")!
            let other = Account(host: URL(string: "http://psmith.example.test")!, username: "grace", createdAt: Date(timeIntervalSince1970: 1_743_465_700))
            AccountStore(defaults: suite).append(other, makeActive: false)
            let both = AccountManager(store: AccountStore(defaults: suite))
            let first = try #require(both.activeAccountID)
            #expect(accounts.accounts.count == 1 && both.accounts.count == 2)

            let navigator = Navigator()
            let opened = Locked(0)
            navigator.openSettingsWindow = { opened.value += 1 }
            let content = AccountMenuItems(user: SnapshotFixtures.user()).environment(both).environment(navigator)
            var m = await items(content)
            let titles = m.items.filter { !$0.isSeparatorItem }.map(\.title)
            #expect(titles == ["Accounts", "ada · 127.0.0.1", "grace · psmith.example.test", "Add Account…", "Manage Accounts…", "Settings…", "Sign Out of ada"])
            #expect(m.items.first { $0.title == "ada · 127.0.0.1" }?.image != nil, "the active account carries the check")
            #expect(m.items.first { $0.title == "grace · psmith.example.test" }?.image == nil)

            try choose("grace · psmith.example.test", in: m)
            await pump(0.2)
            #expect(both.activeAccountID == other.id)
            m = await items(content)
            #expect(m.items.first { $0.title == "grace · psmith.example.test" }?.image != nil)
            try choose("ada · 127.0.0.1", in: m)
            await pump(0.2)
            #expect(both.activeAccountID == first)

            try choose("Add Account…", in: m)
            #expect(navigator.settingsAddingAccount && navigator.settingsCategory == .accounts)
            #expect(opened.value == 1)
            navigator.settingsCategory = .general
            try choose("Manage Accounts…", in: m)
            #expect(navigator.settingsCategory == .accounts)
            #expect(opened.value == 2)

            let app = try #require(both.active)
            app.authState.setAuthenticated(SnapshotFixtures.user())
            try choose("Sign Out of ada", in: m)
            let end = Date().addingTimeInterval(5)
            while app.authState.phase != .signedOut && Date() < end { await pump(0.05) }
            #expect(app.authState.phase == .signedOut)
            #expect(backend.count("AuthService/Logout") == 1)
            #expect(both.accounts.count == 2, "signing out keeps the account in the list")
        }
    }

    // MARK: The signed-in gate

    @Test
    func aSignedInAccountWithNoProviderLandsInOnboarding() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let world = signedIn(backend)
        let bench = await world.mount(RootView(), size: CGSize(width: 1100, height: 720))
        defer { bench.close() }
        await bench.waitForLabel("Welcome to Psmith")
        #expect(world.app.providers.needsOnboarding)
        #expect(!bench.has("Nothing open"))
    }

    @Test
    func aSetUpAccountLandsInTheMainWindowAndAReloadPullsFromTheServer() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        ShellServer.serveProviders(backend)
        ShellServer.serveProfiles(backend)
        let held = Locked([ShellServer.conversation("conv-1", "Trip to Lisbon")])
        ShellServer.serveConversations(backend, held)
        let world = signedIn(backend)
        let bench = await world.mount(RootView(), size: CGSize(width: 1100, height: 720))
        defer { bench.close() }
        await bench.waitForLabel("Nothing open")
        await bench.waitForLabel(containing: "Trip to Lisbon")
        #expect(!bench.has("Welcome to Psmith"))
        #expect(world.app.onConversationListChanged != nil, "pushed list changes are wired to the list")

        // ⌘R: the list and the preferences are read again.
        held.value.append(ShellServer.conversation("conv-2", "Sourdough timing", minutesAgo: 1))
        let prefs = backend.count("PreferencesService/GetPreferences")
        NotificationCenter.default.post(name: .psmithReloadRequested, object: nil)
        await bench.waitForLabel(containing: "Sourdough timing")
        #expect(backend.count("PreferencesService/GetPreferences") == prefs + 1)

        // Coming back to the window does the same.
        held.value.append(ShellServer.conversation("conv-3", "Tax documents", minutesAgo: 0.5))
        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: bench.window)
        await bench.waitForLabel(containing: "Tax documents")
        #expect(backend.count("PreferencesService/GetPreferences") == prefs + 2)
    }

    @Test
    func aServerThatNeverAnswersStopsHoldingTheWindowOnASpinner() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let release = Locked(false)
        backend.on("ModelProvidersService/ListUserModelProviders") { (_: Psmith_V1_ListUserModelProvidersRequest) in
            while !release.value { Thread.sleep(forTimeInterval: 0.05) }
            return Psmith_V1_ListUserModelProvidersResponse()
        }
        defer { release.value = true }
        let world = signedIn(backend)
        let bench = await world.mount(RootView(), size: CGSize(width: 1100, height: 720))
        defer { bench.close() }
        #expect(bench.has("In progress"))
        #expect(!bench.has("Nothing open"))
        await bench.waitFor("the splash outlived its three seconds", timeout: 6) { bench.has("Nothing open") }
        #expect(!world.app.providers.hasLoadedOnce, "the providers still haven't answered")
    }

    // MARK: The main window

    private func mountHome(_ backend: FakeBackend, _ held: Locked<[Psmith_V1_Conversation]>) async -> (Bench, BenchWorld) {
        ShellServer.serveProviders(backend)
        ShellServer.serveProfiles(backend)
        ShellServer.serveConversations(backend, held)
        let world = signedIn(backend)
        let bench = await world.mount(HomeView(user: SnapshotFixtures.user()), size: CGSize(width: 1100, height: 720))
        await bench.waitForLabel(containing: "Trip to Lisbon")
        return (bench, world)
    }

    @Test
    func aClickedNotificationOpensItsConversationAndClearsThePageAndDraft() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let held = Locked([ShellServer.conversation("conv-1", "Trip to Lisbon"), ShellServer.conversation("conv-2", "Sourdough timing")])
        let (bench, world) = await mountHome(backend, held)
        defer { bench.close() }
        #expect(bench.has("Nothing open"))
        #expect(world.navigator.openSettingsWindow != nil, "the main window hands the navigator the way to open Settings")

        world.navigator.startNewConversation()
        world.navigator.page = .models
        world.navigator.pendingConversationSelection = "conv-2"
        await bench.waitFor("the notification's conversation never opened") { world.convos.selectedID == "conv-2" }
        #expect(world.navigator.pendingConversationSelection == nil, "the request is taken once")
        #expect(world.navigator.draft == nil)
        #expect(world.navigator.page == nil)
        await bench.waitForNoLabel("Nothing open")
    }

    @Test
    func aNotificationForAConversationTheListHasNotLoadedRefreshesOnceToFindIt() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let held = Locked([ShellServer.conversation("conv-1", "Trip to Lisbon")])
        let (bench, world) = await mountHome(backend, held)
        defer { bench.close() }
        // Made on another device since the list loaded.
        held.value.append(ShellServer.conversation("conv-late", "Made on the phone", minutesAgo: 0))
        let lists = backend.count("ConversationsService/ListConversations")
        world.navigator.pendingConversationSelection = "conv-late"
        await bench.waitFor("a conversation made elsewhere never opened") { world.convos.selectedID == "conv-late" }
        #expect(backend.count("ConversationsService/ListConversations") == lists + 1)

        // One the server doesn't have either: the selection stays put.
        world.navigator.pendingConversationSelection = "conv-gone"
        await bench.waitFor("the list was never refreshed for the missing conversation") {
            backend.count("ConversationsService/ListConversations") == lists + 2
        }
        await bench.pump(0.3)
        #expect(world.convos.selectedID == "conv-late")
        #expect(world.navigator.pendingConversationSelection == nil)
    }

    @Test
    func aNewDraftTakesTheReadingPaneAndPickingAConversationAbandonsIt() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let held = Locked([ShellServer.conversation("conv-1", "Trip to Lisbon"), ShellServer.conversation("conv-2", "Sourdough timing")])
        let (bench, world) = await mountHome(backend, held)
        defer { bench.close() }
        world.convos.selectedID = "conv-1"
        await bench.waitForNoLabel("Nothing open")

        await bench.click("New conversation (⌘N)")
        await bench.waitFor("the draft never took the pane") { world.navigator.draft != nil && world.convos.selectedID == nil }

        let row = try #require(bench.control(containing: "Sourdough timing"))
        await bench.click(row)
        await bench.waitFor("the draft outlived the selection") { world.navigator.draft == nil }
        #expect(world.convos.selectedID == "conv-2")
    }

    @Test
    func theListsHideButtonHidesTheColumn() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let held = Locked([ShellServer.conversation("conv-1", "Trip to Lisbon")])
        let (bench, world) = await mountHome(backend, held)
        defer { bench.close() }
        #expect(bench.has("ada"), "the account row names who is signed in")
        #expect(bench.has(containing: "127.0.0.1"))
        await bench.click("Hide the conversation list (⌃⌘S)")
        await bench.waitFor("the list never hid") { !world.navigator.listShown }
        await bench.waitForNoLabel("Hide the conversation list (⌃⌘S)")
        #expect(!bench.has(containing: "Trip to Lisbon"))
    }

    private struct ResizeHost: View {
        @State var width: Double = 290
        var body: some View {
            HStack(spacing: 0) {
                Color.clear.frame(width: CGFloat(width))
                    .accessibilityElement().accessibilityLabel("width \(Int(width))")
                    .overlay(alignment: .trailing) { ColumnResizeHandle(width: $width, range: MK.listRange) }
                Spacer(minLength: 0)
            }
        }
    }

    @Test
    func draggingAColumnsEdgeResizesItWithinItsRange() async {
        let bench = await Bench.mount(ResizeHost(), size: CGSize(width: 900, height: 300))
        defer { bench.close() }
        #expect(bench.has("width 290"))
        await bench.drag(from: CGPoint(x: 287, y: 150), to: CGPoint(x: 337, y: 150))
        #expect(bench.has("width 340"))
        await bench.drag(from: CGPoint(x: 337, y: 150), to: CGPoint(x: 700, y: 150))
        #expect(bench.has("width 420"), "the list stops at its widest")
        await bench.drag(from: CGPoint(x: 417, y: 150), to: CGPoint(x: 20, y: 150))
        #expect(bench.has("width 240"), "and at its narrowest")
    }

    // MARK: Welcome

    @Test
    func theWelcomeButtonStartsAConversationOrSendsYouToProfiles() async {
        let world = BenchWorld()
        let opened = Locked(0)
        world.navigator.openSettingsWindow = { opened.value += 1 }
        let ready = await world.mount(WelcomeView(), size: CGSize(width: 700, height: 500))
        #expect(ready.has("Pick a conversation, or start a new one."))
        await ready.click("New Conversation")
        #expect(world.navigator.draft != nil)
        #expect(opened.value == 0)
        ready.close()

        world.convos.profiles = [SnapshotFixtures.parentOnlyProfile()]
        let bare = await world.mount(WelcomeView(), size: CGSize(width: 700, height: 500))
        defer { bare.close() }
        #expect(bare.has("Add a profile in Settings to start your first conversation."))
        #expect(!bare.has("New Conversation"), "a parent-only profile can't hold a conversation")
        await bare.click("Open Profiles Settings")
        #expect(world.navigator.settingsCategory == .profiles)
        #expect(opened.value == 1)
    }

    // MARK: Navigation

    @Test
    func eachSettingsRouteSetsItsPaneAndOpensTheWindowOnce() {
        let navigator = Navigator()
        var opened = 0
        navigator.openSettingsWindow = { opened += 1 }

        navigator.showSettings(.usage)
        #expect(navigator.settingsCategory == .usage)
        #expect(opened == 1)

        navigator.showAddAccount()
        #expect(navigator.settingsCategory == .accounts)
        #expect(navigator.settingsAddingAccount)
        #expect(opened == 2)

        navigator.openModelSettings(providerID: "provider-anthropic", modelID: "claude-opus-4-7")
        #expect(navigator.settingsCategory == .models)
        #expect(navigator.pendingModelSelection == Navigator.ModelRoute(providerID: "provider-anthropic", modelID: "claude-opus-4-7"))
        #expect(opened == 3)

        navigator.openProfileSettings(id: "profile-default")
        #expect(navigator.settingsCategory == .profiles)
        #expect(navigator.pendingProfileSelection == "profile-default")
        #expect(opened == 4)

        // Before a main window exists there is nothing to open; the
        // pane is still remembered for when there is.
        let early = Navigator()
        early.showSettings(.general)
        #expect(early.settingsCategory == .general)
    }

    @Test
    func aNewConversationIsAFreshDraftEachTime() {
        let navigator = Navigator()
        navigator.mode = .settings
        navigator.startNewConversation()
        let first = navigator.draft
        #expect(navigator.mode == .chats)
        #expect(first?.createdID == nil)
        navigator.startNewConversation()
        #expect(navigator.draft != first, "a second ⌘N is a second draft")
    }

    @Test
    func everySettingsPaneAndIntegrationHasItsOwnNameAndIcon() {
        #expect(SettingsCategory.allCases.map(\.label)
                == ["General", "Appearance", "Accounts", "Models", "Profiles", "Plugins", "Servers", "Usage", "Integrations"])
        #expect(Set(SettingsCategory.allCases.map(\.systemImage)).count == SettingsCategory.allCases.count)
        for pane in SettingsCategory.allCases {
            #expect(NSImage(systemSymbolName: pane.systemImage, accessibilityDescription: nil) != nil, "\(pane.label) names a real symbol")
            #expect(pane.id == pane)
        }
        #expect(SettingsIntegration.allCases.map(\.label) == ["Langfuse", "Embedder", "Speech", "Device tools"])
        #expect(SettingsIntegration.allCases.map(\.detail)
                == ["Tracing and cost", "Memory search", "Read replies aloud", "Calendar, reminders, notes"])
        for service in SettingsIntegration.allCases {
            #expect(NSImage(systemSymbolName: service.systemImage, accessibilityDescription: nil) != nil, "\(service.label) names a real symbol")
            #expect(service.id == service)
        }
        #expect(InspectorTab.allCases.map(\.rawValue) == ["Context", "Settings", "Plugins"])
        #expect(InspectorTab.allCases.map(\.id) == InspectorTab.allCases)
    }

    // MARK: Dock icon

    @Test
    func aThemeWithNoBundledIconHandsTheDockBackTheAppsOwn() {
        let saved = NSApplication.shared.applicationIconImage
        defer { NSApplication.shared.applicationIconImage = saved }
        let marker = NSImage(size: NSSize(width: 16, height: 16))
        NSApplication.shared.applicationIconImage = marker
        // The test bundle carries no recolored icons, as `swift run` doesn't.
        DockIconSync.apply(themeID: "sage")
        #expect(NSApplication.shared.applicationIconImage !== marker)
        NSApplication.shared.applicationIconImage = marker
        DockIconSync.apply(themeID: "system")
        #expect(NSApplication.shared.applicationIconImage !== marker)
    }

    // MARK: Clipboard

    @Test
    func theClipboardWritesPlainTextOverWhateverWasThere() {
        let name = NSPasteboard.Name("psmith.tests.clipboard.\(UUID().uuidString)")
        let board = NSPasteboard(name: name)
        defer { board.releaseGlobally() }
        let clipboard = AppKitClipboard(pasteboardName: name)
        #expect(clipboard.read() == nil)

        board.clearContents()
        board.setString("<b>old</b>", forType: .html)
        board.setString("old", forType: .string)
        clipboard.write("new text")
        #expect(clipboard.read() == "new text")
        #expect(board.string(forType: .html) == nil, "a richer type left behind would win the next paste")
        #expect(AppKitClipboard().pasteboardName == .general, "the app's clipboard is the system one")
    }
}
