import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The Settings window as a whole, on a fake server: its header of pane
/// tabs, the window it configures, and the two ways the main window sends
/// someone straight to a record.
@Suite(.serialized)
@MainActor
struct SettingsWindowTests {
    static let size = CGSize(width: 1052, height: 720)

    private func mount(_ server: ModelsFakeServer, _ rig: SettingsAccountsRig, pane: SettingsCategory = .general,
                       prepare: (BenchWorld) -> Void = { _ in }) async -> (Bench, BenchWorld) {
        let world = BenchWorld(backend: server.backend, accounts: rig.manager)
        world.navigator.settingsCategory = pane
        prepare(world)
        let view = SettingsView(providersModel: world.app.providers, profilesModel: world.app.profiles, mcpServersModel: world.app.mcpServers)
        let bench = await world.mount(view, size: Self.size, titled: true)
        return (bench, world)
    }

    @Test
    func eachTabShowsItsPaneAndNamesTheWindow() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let rig = SettingsAccountsRig()
        let (bench, world) = await mount(server, rig)
        defer { bench.close() }
        await bench.waitForLabel("Context warning")
        await bench.waitFor("the window wasn't set up") { bench.window.title == "General" }
        #expect(bench.window.titlebarAppearsTransparent)
        #expect(bench.window.titleVisibility == .hidden)
        #expect(bench.window.styleMask.contains(.fullSizeContentView))
        #expect(bench.window.toolbar == nil, "the header is drawn by the view, not a toolbar")
        #expect(bench.window.appearance?.name == .darkAqua)

        // What only that pane shows.
        let panes: [(SettingsCategory, String)] = [
            (.appearance, "Theme"), (.accounts, "On this Mac"), (.models, "Providers"),
            (.usage, "By provider"), (.general, "Context warning"),
        ]
        for (pane, mark) in panes {
            await bench.click(pane.label)
            #expect(world.navigator.settingsCategory == pane)
            await bench.waitForLabel(mark)
            await bench.waitFor("the window kept its old title") { bench.window.title == pane.label }
            #expect(Bench.isSelected(bench.control(pane.label)), "\(pane.label)'s tab isn't marked")
            #expect(bench.all(pane.label, text: true).contains { MacE2E.role($0) == "AXStaticText" }, "the header doesn't name the pane")
        }
        for pane in [SettingsCategory.profiles, .plugins, .servers, .integrations] {
            await bench.click(pane.label)
            #expect(world.navigator.settingsCategory == pane)
            #expect(Bench.isSelected(bench.control(pane.label)))
        }
    }

    /// ⌘1 to ⌘9 pick a pane by its place in the header.
    @Test
    func commandAndANumberPicksThatPane() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let rig = SettingsAccountsRig()
        let (bench, world) = await mount(server, rig)
        defer { bench.close() }
        await bench.waitForLabel("Context warning")
        await bench.key(28, "8", modifiers: .command)
        #expect(world.navigator.settingsCategory == .usage)
        await bench.waitForLabel("By provider")
        await bench.key(19, "2", modifiers: .command)
        #expect(world.navigator.settingsCategory == .appearance)
        await bench.key(18, "1", modifiers: .command)
        #expect(world.navigator.settingsCategory == .general)
    }

    /// The inspector's "Model settings" link: Models, that provider, that
    /// model's page.
    @Test
    func aLinkToAModelOpensItsPage() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let rig = SettingsAccountsRig()
        let (bench, world) = await mount(server, rig) { world in
            world.navigator.settingsProviderTab = .defaults
            world.navigator.pendingModelSelection = Navigator.ModelRoute(providerID: ModelsFixtures.localID, modelID: "llama-fine")
        }
        defer { bench.close() }
        await bench.waitForLabel("llama-fine · on")
        #expect(world.navigator.settingsCategory == .models)
        #expect(world.navigator.settingsProviderTab == .models)
        #expect(world.navigator.pendingModelSelection == nil, "the link is followed once")
        #expect(world.app.providers.selectedID == ModelsFixtures.localID)
        #expect(bench.field("Name")?.stringValue == "Llama Fine-tune")

        // While the window is open, on the provider already showing.
        world.app.providers.detailMode = .viewing
        await world.app.providers.selectProvider(ModelsFixtures.anthropicID)
        world.navigator.settingsCategory = .general
        world.navigator.pendingModelSelection = Navigator.ModelRoute(providerID: ModelsFixtures.anthropicID, modelID: "claude-haiku-4-5")
        await bench.waitForLabel("claude-haiku-4-5 · on")
        #expect(world.navigator.settingsCategory == .models)

        // A model that isn't on leaves the provider's list showing.
        world.navigator.pendingModelSelection = Navigator.ModelRoute(providerID: ModelsFixtures.anthropicID, modelID: "claude-sonnet-4-5")
        await bench.waitForLabel("Anthropic · 2 of 5 models on")
        #expect(world.app.providers.detailMode == .viewing)
        #expect(world.navigator.pendingModelSelection == nil)
    }

    /// A profile card's gear: Profiles, with that profile selected.
    @Test
    func aLinkToAProfileSelectsItOnProfiles() async throws {
        let server = try ModelsFakeServer(ModelsFixtures.standard())
        defer { server.stop() }
        let rig = SettingsAccountsRig()
        let (bench, world) = await mount(server, rig) { $0.navigator.pendingProfileSelection = "profile-7" }
        defer { bench.close() }
        #expect(world.navigator.settingsCategory == .profiles)
        #expect(world.app.profiles.selectedID == "profile-7")
        #expect(world.navigator.pendingProfileSelection == nil)

        world.navigator.settingsCategory = .general
        world.navigator.pendingProfileSelection = "profile-9"
        await bench.waitFor("the second link wasn't followed") { world.app.profiles.selectedID == "profile-9" }
        #expect(world.navigator.settingsCategory == .profiles)
    }
}
