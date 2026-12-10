import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The General pane on a fake server: the synced warnings load from it and
/// save to it, the About rows name it, and this Mac's own settings (the
/// notification switch, the cache) change what they say they change.
@Suite(.serialized)
@MainActor
struct GeneralSettingsTests {
    static let size = CGSize(width: 1052, height: 1100)

    nonisolated private static func prefs(warning: Int32 = 100_000, mode: Psmith_V1_CostWarningMode = .share, share: Double = 20, fixed: Double = 1) -> Psmith_V1_UserPreferences {
        var p = Psmith_V1_UserPreferences()
        p.contextWarningTokens = warning
        p.costWarningMode = mode
        p.costWarningSharePercent = share
        p.costWarningFixedUsd = fixed
        return p
    }

    /// Serves the preferences and applies each update to them.
    private static func serve(_ backend: FakeBackend, _ initial: Psmith_V1_UserPreferences) {
        let held = Locked(initial)
        backend.on("PreferencesService/GetPreferences") { (_: Psmith_V1_GetPreferencesRequest) in
            var out = Psmith_V1_GetPreferencesResponse()
            out.preferences = held.value
            return out
        }
        backend.on("PreferencesService/UpdatePreferences") { (req: Psmith_V1_UpdatePreferencesRequest) in
            var p = held.value
            if req.hasContextWarningTokens { p.contextWarningTokens = req.contextWarningTokens }
            if req.hasCostWarningMode { p.costWarningMode = req.costWarningMode }
            if req.hasCostWarningSharePercent { p.costWarningSharePercent = req.costWarningSharePercent }
            if req.hasCostWarningFixedUsd { p.costWarningFixedUsd = req.costWarningFixedUsd }
            held.value = p
            var out = Psmith_V1_UpdatePreferencesResponse()
            out.preferences = p
            return out
        }
    }


    /// The pane on an account of its own, so "Used" reads that account's
    /// empty cache file and not whatever other tests left in the shared one.
    @MainActor
    private final class Rig {
        let id = UUID()
        let app: AppModel
        let preferences = AppPreferences()

        init(_ backend: FakeBackend) {
            app = AppModel(host: backend.url, tokenStore: InMemoryTokenStore(), authState: AuthState(), accountID: id)
        }

        func mount() async -> Bench {
            let view = GeneralSettingsView()
                .environment(app)
                .environment(preferences)
                .background(SK.window)
            return await Bench.mount(view, size: GeneralSettingsTests.size)
        }

        func tearDown() {
            guard let support = try? PsmithStorage.supportRoot() else { return }
            try? FileManager.default.removeItem(at: support.appendingPathComponent("Psmith/Accounts/\(id.uuidString)", isDirectory: true))
        }
    }

    private func updates(_ backend: FakeBackend) -> [Psmith_V1_UpdatePreferencesRequest] {
        backend.requests("PreferencesService/UpdatePreferences", as: Psmith_V1_UpdatePreferencesRequest.self)
    }

    // MARK: About

    @Test
    func aboutNamesTheServerItsVersionAndWhenItCannotBeReached() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, Self.prefs())
        SettingsAuthFixtures.serve(backend)
        let world = Rig(backend)
        defer { world.tearDown() }
        let bench = await world.mount()
        await bench.waitForLabel("1.4.2 · 127.0.0.1")
        #expect(bench.has("Psmith"))
        #expect(bench.has(BuildInfo.commit))
        bench.close()

        // A server that doesn't say its version is a development build.
        backend.clear("AuthService/Probe")
        let dev = await world.mount()
        await dev.waitForLabel("dev · 127.0.0.1")
        dev.close()

        backend.fail("AuthService/Probe", code: "unavailable", "connection refused")
        let down = await world.mount()
        await down.waitForLabel("unreachable · 127.0.0.1")
        down.close()
    }

    // MARK: Context warning

    @Test
    func thePresetInForceIsNamedAndOffReadsAsOff() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, Self.prefs(warning: 150_000))
        let world = Rig(backend)
        defer { world.tearDown() }
        let bench = await world.mount()
        await bench.waitFor("the level never loaded") { world.app.preferences.hasLoaded }
        await bench.waitForLabel(containing: "150k tokens")
        #expect(!bench.has("Custom threshold"), "a preset needs no field")
        bench.close()

        let off = try FakeBackend()
        defer { off.stop() }
        Self.serve(off, Self.prefs(warning: 0))
        let offWorld = Rig(off)
        defer { offWorld.tearDown() }
        let offBench = await offWorld.mount()
        defer { offBench.close() }
        await offBench.waitFor("the level never loaded") { offWorld.app.preferences.hasLoaded }
        await offBench.waitForLabel(containing: "Off")
        #expect(!offBench.has(containing: "k tokens"))
    }

    @Test
    func aCustomThresholdSavesOnReturnAndRefusesWhatIsOutOfRange() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, Self.prefs(warning: 123_000))
        let world = Rig(backend)
        defer { world.tearDown() }
        let bench = await world.mount()
        defer { bench.close() }
        await bench.waitForLabel("Custom threshold")
        #expect(bench.has(containing: "Custom"))
        await bench.waitFor("the field didn't take the saved level") { bench.field("Thousands of tokens")?.stringValue == "123" }
        bench.snapshot("custom-threshold")

        for refused in ["0", "2001", "-5", "lots", ""] {
            await bench.fill("Thousands of tokens", refused)
            await bench.submit("Thousands of tokens")
        }
        #expect(updates(backend).isEmpty, "an out-of-range level was sent: \(updates(backend))")
        #expect(world.app.preferences.preferences.contextWarningTokens == 123_000)

        await bench.fill("Thousands of tokens", " 250 ")
        await bench.submit("Thousands of tokens")
        await bench.waitFor("the level never reached the server") { updates(backend).count == 1 }
        let sent = try #require(updates(backend).first)
        #expect(sent.hasContextWarningTokens && sent.contextWarningTokens == 250_000)
        #expect(!sent.hasCostWarningMode && !sent.hasCostWarningSharePercent && !sent.hasCostWarningFixedUsd)
        #expect(world.app.preferences.preferences.contextWarningTokens == 250_000)
        #expect(bench.has("Custom threshold"), "250k is not a preset, so the field stays")

        // A level that is a preset reads as that preset; its field goes.
        await bench.fill("Thousands of tokens", "200")
        await bench.submit("Thousands of tokens")
        await bench.waitForNoLabel("Custom threshold")
        await bench.waitForLabel(containing: "200k tokens")
        #expect(updates(backend).last?.contextWarningTokens == 200_000)
    }

    @Test
    func aRefusedLevelIsPutBackAndTheServersWordsShowUnderIt() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, Self.prefs(warning: 123_000))
        backend.fail("PreferencesService/UpdatePreferences", code: "unavailable", "psmithd is restarting")
        let world = Rig(backend)
        defer { world.tearDown() }
        let bench = await world.mount()
        defer { bench.close() }
        await bench.waitFor("the field didn't take the saved level") { bench.field("Thousands of tokens")?.stringValue == "123" }
        await bench.fill("Thousands of tokens", "300")
        await bench.submit("Thousands of tokens")
        await bench.waitForLabel(containing: "psmithd is restarting")
        #expect(world.app.preferences.preferences.contextWarningTokens == 123_000, "a refused level stayed in force")
        #expect(bench.labels().filter { $0.contains("psmithd is restarting") }.count == 1, "the message belongs under the control that caused it")
        bench.snapshot("context-warning-refused")
    }

    // MARK: Cost warning

    @Test
    func theCostWarningSavesToTheServerAndTellsOpenConversations() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, Self.prefs())
        let world = Rig(backend)
        defer { world.tearDown() }
        let bench = await world.mount()
        defer { bench.close() }
        await bench.waitFor("the share never loaded") { bench.field("Share")?.stringValue == "20%" }
        let told = Locked(0)
        let observer = NotificationCenter.default.addObserver(forName: .costThresholdChanged, object: nil, queue: nil) { _ in told.value += 1 }
        defer { NotificationCenter.default.removeObserver(observer) }

        await bench.fill("Share", "35")
        await bench.submit("Share")
        await bench.waitFor("the share never reached the server") { updates(backend).count == 1 }
        #expect(updates(backend).first?.costWarningSharePercent == 35)
        await bench.waitFor("open conversations weren't told") { told.value == 1 }

        await bench.click("Fixed amount")
        await bench.waitFor("the mode never reached the server") { updates(backend).count == 2 }
        #expect(updates(backend).last?.costWarningMode == .fixed)
        await bench.waitForLabel("Warns at the same amount on every model.")
        await bench.waitFor("the row didn't swap to dollars") { bench.field("Amount")?.stringValue == "$1.00" }

        await bench.fill("Amount", "2.50")
        await bench.submit("Amount")
        await bench.waitFor("the amount never reached the server") { updates(backend).count == 3 }
        #expect(updates(backend).last?.costWarningFixedUsd == 2.5)
        #expect(world.app.preferences.preferences.costWarningFixedUSD == 2.5)
        await bench.waitFor("each save tells them once") { told.value == 3 }

        // A refusal shows under this group, not under the context warning.
        backend.fail("PreferencesService/UpdatePreferences", code: "unavailable", "psmithd is restarting")
        await bench.fill("Amount", "4")
        await bench.submit("Amount")
        await bench.waitForLabel(containing: "psmithd is restarting")
        #expect(bench.labels().filter { $0.contains("psmithd is restarting") }.count == 1)
        #expect(world.app.preferences.preferences.costWarningFixedUSD == 2.5)
        await bench.waitFor("the field kept a level the server refused") { bench.field("Amount")?.stringValue == "$2.50" }
    }

    // MARK: This Mac

    @Test
    func theNotifySwitchChangesThePreferenceOnThisMac() async throws {
        let defaults = SettingsDefaultsGuard(SettingsDefaultsGuard.appearanceKeys)
        defer { defaults.restore() }
        let backend = try FakeBackend()
        defer { backend.stop() }
        let world = Rig(backend)
        defer { world.tearDown() }
        world.preferences.notifyOnUnfocusedCompletion = true
        let bench = await world.mount()
        defer { bench.close() }
        #expect(bench.value("Notify when a reply finishes") == "1")
        #expect(bench.has("Not asked yet"), "outside the app bundle there is no permission to report")
        await bench.click("Notify when a reply finishes")
        #expect(world.preferences.notifyOnUnfocusedCompletion == false)
        #expect(bench.value("Notify when a reply finishes") == "0")
        #expect(backend.count("PreferencesService/UpdatePreferences") == 0, "this switch is this Mac's, not the account's")
    }

    /// On an account's own cache file, made for the test and removed after.
    @Test
    func clearCacheAsksInItsRowThenEmptiesTheCache() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let world = Rig(backend)
        defer { world.tearDown() }
        let cache = try #require(world.app.client.cache)
        try await cache.set([String](repeating: "0123456789", count: 400), kind: "test", id: "blob", capBytes: 50_000_000)
        let bench = await world.mount()
        defer { bench.close() }
        await bench.waitFor("the size never showed") { bench.has(containing: " KB") && !bench.has("0 KB") }
        #expect(bench.isEnabled("Clear Cache…"))

        await bench.click("Clear Cache…")
        await bench.waitForLabel("Clear the cache?")
        #expect(!bench.has("Clear Cache…"), "the strip takes the button's place")
        bench.snapshot("confirm-clear-cache")
        await bench.click("Cancel")
        await bench.waitForNoLabel("Clear the cache?")
        #expect(await cache.totalBytes() > 0, "Cancel cleared the cache")

        await bench.click("Clear Cache…")
        await bench.click("Clear Cache")
        await bench.waitForLabel("0 KB")
        #expect(await cache.totalBytes() == 0)
        #expect(await cache.get([String].self, kind: "test", id: "blob") == nil)
        #expect(!bench.isEnabled("Clear Cache…"), "nothing left to clear")
    }
}
