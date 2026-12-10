import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The Plugins pane on a fake server: every plugin on the left, the
/// settings one shares across profiles and the profiles that use it on
/// the right.
@Suite(.serialized)
@MainActor
struct PluginsPaneTests {
    static let size = CGSize(width: 1052, height: 820)

    private func mount(_ fake: ProfilesSettingsFake, select plugin: String? = nil) async -> (Bench, BenchWorld) {
        let world = BenchWorld(profiles: fake)
        world.app.profiles.selectedPluginID = plugin
        let bench = await world.mount(PluginsPane(model: world.app.profiles), size: Self.size)
        // The last thing the pane loads is each profile's attachments.
        await bench.waitFor("the pane never finished loading") {
            !world.app.profiles.pluginTypes.isEmpty && world.app.profiles.profilePlugins.count == world.app.profiles.profiles.count
                && !world.app.profiles.profiles.isEmpty
        }
        await bench.pump(0.3)
        return (bench, world)
    }

    private func attachments() -> [String: [Psmith_V1_ProfilePlugin]] {
        [
            "p-coding": [ProfilesSettingsFake.attached("brave_search", 0)],
            "p-writing": [ProfilesSettingsFake.attached("brave_search", 0), ProfilesSettingsFake.attached("clock", 1)],
        ]
    }

    // MARK: The list

    @Test
    func theListMarksWhatNeedsSetupAndWhatIsAnMCPServer() async throws {
        let fake = try ProfilesSettingsFake(plugins: attachments(), servers: [ProfilesSettingsFake.server("mcp-clock", "Clock", transport: "inproc")])
        defer { fake.stop() }
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        #expect(bench.has("Brave Search, Needs setup"), "its required shared key isn't set")
        #expect(bench.has("Clock, MCP"), "a registered server of the same name")
        #expect(bench.control("Lettered Choices") != nil)
        #expect(bench.control("Text Injector") != nil)
        #expect(world.app.profiles.selectedPluginID == "brave_search", "the first plugin opens by itself")
        #expect(bench.has(containing: "Needs an ") && bench.has(containing: "before it works"), "a vowel takes an")
        #expect(bench.has("Coding and Writing have it attached. It doesn't run until this is set."))
        #expect(bench.has("Each profile also has 1 setting of its own for this plugin. Change those on the profile's Plugins tab."))
        #expect(bench.value("Safe search") == "1", "a switch with no stored value shows its default")
        #expect(bench.has("Filtering"), "fields are grouped by category")
        bench.snapshot("needs-setup")

        await bench.fill("Filter plugins", "LETT")
        await bench.waitFor("the filter never applied") { !bench.has("Clock, MCP") }
        #expect(bench.control("Lettered Choices") != nil)
        await bench.fill("Filter plugins", "")
        await bench.waitForLabel("Clock, MCP")

        await bench.click("Clock, MCP")
        await bench.waitForLabel("This plugin has no shared settings. Anything it needs is set on each profile.")
        #expect(bench.has("Tells the model the time."))
        #expect(world.app.profiles.selectedPluginID == "clock")
        #expect(!bench.has(containing: "Each profile also has"))

        await bench.click("Lettered Choices")
        await bench.waitForLabel("Each profile also has 4 settings of its own for this plugin. Change those on the profile's Plugins tab.")
        #expect(bench.has("No profile uses it yet. Attach it from a profile's Plugins tab."))
    }

    // MARK: Shared settings

    @Test
    func aFirstValueIsAddedDiscardedThenSavedAndTheWarningGoes() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        #expect(bench.has("No profile uses it yet."), "the warning, with nobody waiting on it")
        #expect(bench.has("Required"))
        #expect(!bench.has("Save"))

        await bench.fill("API key", "brave-123")
        await bench.waitForLabel("API key added", timeout: 3)
        #expect(!bench.has("Required"))
        await bench.click("Discard")
        await bench.waitForNoLabel("Save")
        #expect(bench.field("API key")?.stringValue == "")
        #expect(fake.settingSaves.isEmpty)

        await bench.fill("API key", "brave-123")
        await bench.fill("Max results", "8")
        await bench.click("Safe search")
        await bench.waitForLabel("API key and 2 more changed", timeout: 3)
        bench.snapshot("unsaved")
        await bench.click("Save")
        guard await bench.waitFor("the settings never reached the server", { fake.settingSaves.count == 1 }) else { return }
        #expect(fake.settingSaves[0].pluginName == "brave_search")
        let sent = ProfilesSettingsFake.json(fake.settingSaves[0].config)
        #expect(sent["api_key"] as? String == "brave-123")
        #expect(sent["max_results"] as? Int == 8, "a number field stores a number")
        #expect(sent["safe"] as? Bool == false)
        #expect(sent["region"] == nil, "an untouched field stays unset so its default applies")
        await bench.waitForNoLabel("Save")
        #expect(!bench.has(containing: "before it works"))
        #expect(bench.control("Brave Search") != nil, "the list drops its warning mark")
        #expect(!bench.has("Brave Search, Needs setup"))
    }

    @Test
    func aStoredValueIsChangedAndClearingARequiredOneBringsTheWarningBack() async throws {
        let fake = try ProfilesSettingsFake(plugins: ["p-writing": [ProfilesSettingsFake.attached("brave_search", 0)]],
                                           settings: ["brave_search": Data(#"{"api_key":"old-key","max_results":3,"region":"de"}"#.utf8)])
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        #expect(bench.field("API key")?.stringValue == "old-key")
        #expect(bench.field("Max results")?.stringValue == "3")
        #expect(bench.field("Region")?.stringValue == "de")
        #expect(!bench.has(containing: "before it works"))

        await bench.fill("Region", "fr")
        await bench.waitForLabel("Region changed", timeout: 3)
        await bench.fill("Max results", "2.5")
        await bench.click("Save")
        guard await bench.waitFor("the change never reached the server", { fake.settingSaves.count == 1 }) else { return }
        let sent = ProfilesSettingsFake.json(fake.settingSaves[0].config)
        #expect(sent["region"] as? String == "fr")
        #expect(sent["max_results"] as? Double == 2.5)
        #expect(sent["api_key"] as? String == "old-key")
        await bench.waitForNoLabel("Save")

        await bench.fill("API key", "")
        await bench.waitForLabel(containing: "before it works")
        #expect(bench.has("Writing has it attached. It doesn't run until this is set."))
        await bench.fill("Max results", "")
        await bench.waitForLabel("API key and 1 more changed", timeout: 3)
        await bench.click("Save")
        guard await bench.waitFor("the clear never reached the server", { fake.settingSaves.count == 2 }) else { return }
        let cleared = ProfilesSettingsFake.json(fake.settingSaves[1].config)
        #expect(cleared["api_key"] == nil && cleared["max_results"] == nil, "an emptied field is removed, not stored as empty")
        #expect(cleared["region"] as? String == "fr")
    }

    @Test
    func aRefusedSaveSaysWhyAndKeepsTheEdit() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        fake.backend.fail("ProfilesService/UpsertUserPluginSettings", code: "invalid_argument", "api_key is not a Brave key")
        await bench.fill("API key", "nope")
        await bench.click("Save")
        await bench.waitForLabel("Couldn't save")
        #expect(bench.has(containing: "api_key is not a Brave key"))
        #expect(bench.field("API key")?.stringValue == "nope")
        #expect(bench.has("Save"))
        bench.snapshot("save-failed")
    }

    @Test
    func whenTheSavedSettingsCantBeLoadedTheFormIsHeldBackUntilRetryWorks() async throws {
        let fake = try ProfilesSettingsFake(settings: ["brave_search": Data(#"{"api_key":"stored"}"#.utf8)])
        defer { fake.stop() }
        let world = BenchWorld(profiles: fake)
        var list = Psmith_V1_ListUserPluginSettingsResponse()
        var row = Psmith_V1_UserPluginSettings()
        row.pluginName = "brave_search"
        row.config = Data(#"{"api_key":"stored"}"#.utf8)
        list.settings = [row]
        fake.backend.fail("ProfilesService/ListUserPluginSettings", code: "unavailable", "database is restarting")
        let bench = await world.mount(PluginsPane(model: world.app.profiles), size: Self.size)
        defer { bench.close() }
        await bench.waitForLabel("Couldn't load this plugin's saved settings")
        // Showing empty fields here would let a save overwrite the stored key.
        #expect(bench.field("API key") == nil)
        bench.snapshot("load-failed")

        fake.backend.stub("ProfilesService/ListUserPluginSettings", list)
        await bench.click("Retry")
        await bench.waitFor("the form never came back") { bench.field("API key") != nil }
        #expect(!bench.has("Couldn't load this plugin's saved settings"))
    }

    // MARK: Used by

    @Test
    func usedByListsTheProfilesAndOpenGoesToThatProfilesPluginsTab() async throws {
        var profiles = ProfilesSettingsFake.family()
        profiles.append(ProfilesSettingsFake.profile("p-notes", "Notes"))
        var plugins = attachments()
        plugins["p-notes"] = [ProfilesSettingsFake.attached("brave_search", 0)]
        let fake = try ProfilesSettingsFake(profiles: profiles, plugins: plugins)
        defer { fake.stop() }
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        #expect(bench.has("Coding, Writing and Notes have it attached. It doesn't run until this is set."))
        #expect(bench.all("Open").count == 3)
        world.app.profiles.detailMode = .adding

        await bench.click("Open", after: "Writing")
        #expect(world.app.profiles.selectedID == "p-writing")
        #expect(world.app.profiles.detailMode == .viewing, "an unfinished new profile doesn't hide the one asked for")
        #expect(world.navigator.settingsCategory == .profiles)
        #expect(world.navigator.settingsProfileTab == .plugins)
    }

    @Test
    func beforeTheRegistryLoadsThePaneAsksForAPick() async throws {
        let fake = try ProfilesSettingsFake(pluginTypes: [])
        defer { fake.stop() }
        let world = BenchWorld(profiles: fake)
        let bench = await world.mount(PluginsPane(model: world.app.profiles), size: Self.size)
        defer { bench.close() }
        await bench.waitForLabel("Pick one to see the settings it shares across profiles.")
        #expect(world.app.profiles.selectedPluginID == nil)
    }
}
