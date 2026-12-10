import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// Profiles, plugins and MCP servers in Settings, over a fake psmithd.
@MainActor
final class SettingsProfilesFakeTests: FakeServerCase {
    private func profile(_ id: String, _ name: String, parent: String? = nil, favorite: Bool = false,
                         isDefault: Bool = false, parentOnly: Bool = false) -> Psmith_V1_Profile {
        .with {
            $0.id = id
            $0.name = name
            if let parent { $0.parentProfileID = parent }
            $0.favorite = favorite
            $0.isDefault = isDefault
            $0.parentOnly = parentOnly
        }
    }

    /// A list the fake serves and mutates, the way the server would.
    private final class Store: @unchecked Sendable {
        private let lock = NSLock()
        private var _profiles: [Psmith_V1_Profile]
        init(_ profiles: [Psmith_V1_Profile]) { _profiles = profiles }
        var profiles: [Psmith_V1_Profile] { lock.withLock { _profiles } }
        func remove(_ id: String) { lock.withLock { _profiles.removeAll { $0.id == id } } }
        func update(_ id: String, _ change: (inout Psmith_V1_Profile) -> Void) {
            lock.withLock {
                if let i = _profiles.firstIndex(where: { $0.id == id }) { change(&_profiles[i]) }
            }
        }
        func find(_ id: String) -> Psmith_V1_Profile? { lock.withLock { _profiles.first { $0.id == id } } }
    }

    @discardableResult
    private func serveProfiles(_ list: [Psmith_V1_Profile]) -> Store {
        let store = Store(list)
        fake.on("ProfilesService/ListProfiles") { _ in
            .message(Psmith_V1_ListProfilesResponse.with { $0.profiles = store.profiles })
        }
        fake.on("ProfilesService/GetProfile") { body in
            let id = (try? Psmith_V1_GetProfileRequest(serializedBytes: body).id) ?? ""
            guard let p = store.find(id) else { return .notFound("profile not found") }
            return .message(Psmith_V1_GetProfileResponse.with { $0.profile = p })
        }
        fake.on("ProfilesService/DeleteProfile") { body in
            store.remove((try? Psmith_V1_DeleteProfileRequest(serializedBytes: body).id) ?? "")
            return .empty
        }
        fake.on("ProfilesService/UpdateProfile") { body in
            let req = (try? Psmith_V1_UpdateProfileRequest(serializedBytes: body)) ?? .init()
            store.update(req.id) { p in
                if req.hasName { p.name = req.name }
                if req.hasFavorite { p.favorite = req.favorite }
                if req.hasSystemMessage { p.systemMessage = req.systemMessage }
            }
            return .message(Psmith_V1_UpdateProfileResponse.with { $0.profile = store.find(req.id) ?? .init() })
        }
        return store
    }

    private var three: [Psmith_V1_Profile] {
        [profile("p-shared", "Shared defaults", parentOnly: true),
         profile("p-coding", "Coding", parent: "p-shared"),
         profile("p-chief", "Chief of staff", favorite: true, isDefault: true)]
    }

    // MARK: Profiles list

    func testProfilesListLoadsSortsFavoritesFirstAndDescribesEachRow() async throws {
        serveProfiles(three)
        page { SettingsProfilesList() }
        await waitForLabel("Coding")
        let names = labels().filter { $0.hasPrefix("Chief of staff") || $0.hasPrefix("Coding") || $0.hasPrefix("Shared defaults") }
        XCTAssertEqual(names.first.map { String($0.prefix(14)) }, "Chief of staff", "favorites sort first. \(names)")
        await waitForLabel("Coding ‹ Shared defaults")
        await waitForLabel("Template for Coding")
        await waitForLabel("Default")
        await waitForLabel("PARENT")
    }

    func testProfilesListEmptyAndFailedStates() async throws {
        page { SettingsProfilesList() }
        await waitForLabel("No profiles yet")
        await waitForElement("New profile")
        await waitForElement("Import from a file")
        await waitForCall("ProfilesService/ListProfiles")
        await spin(0.3)
        app.profiles.error = "Couldn’t reach the server."
        await waitForLabel("Couldn’t reach the server.")
        await press("Dismiss")
        await waitFor("the banner stayed") { !self.hasText("Couldn’t reach the server.") }
        XCTAssertNil(app.profiles.error)
    }

    func testOpeningAProfileFromTheListShowsItsPage() async throws {
        serveProfiles(three)
        page { SettingsProfilesList() }
        await press(containing: "Coding ‹ Shared defaults")
        await waitFor("the profile page never opened") { self.field(holding: "Coding") != nil }
        await waitForLabel("Replaces Shared defaults’s prompt")
        await waitForCall("ProfilesService/GetProfilePlugins")
        let asked: Psmith_V1_GetProfilePluginsRequest = try XCTUnwrap(fake.last("ProfilesService/GetProfilePlugins"))
        XCTAssertEqual(asked.profileID, "p-coding")
        ProfileDraft.discard(ProfileDraft.draft(for: app.profiles.profile(id: "p-coding")))
    }

    func testNewProfileFromTheListCreatesAndComesBack() async throws {
        let store = serveProfiles(three)
        fake.on("ProfilesService/CreateProfile") { body in
            let req = (try? Psmith_V1_CreateProfileRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_CreateProfileResponse.with { $0.profile = .with { $0.id = "p-new"; $0.name = req.name } })
        }
        page { SettingsProfilesList() }
        await press("New profile")
        await waitFor("the new-profile page never opened") { self.field("Profile name") != nil }
        await waitForLabel("After it’s created")
        XCTAssertFalse(has("Create"), "an untouched new profile has nothing to create")
        await type("Travel", into: try XCTUnwrap(field("Profile name")))
        await waitForLabel("New profile")
        await press("Create")
        await waitForCall("ProfilesService/CreateProfile")
        let req: Psmith_V1_CreateProfileRequest = try XCTUnwrap(fake.last("ProfilesService/CreateProfile"))
        XCTAssertEqual(req.name, "Travel")
        await waitFor("the page didn't pop back to the list") { self.field("Profile name") == nil }
        _ = store
    }

    func testAPendingProfileSelectionOpensThatProfile() async throws {
        serveProfiles(three)
        let navigator = iOSNavigator()
        navigator.pendingProfileSelection = "p-chief"
        page(navigator: navigator) { SettingsProfilesList() }
        await waitFor("the pending profile never opened") { self.field(holding: "Chief of staff") != nil }
        XCTAssertNil(navigator.pendingProfileSelection, "the one-shot signal wasn't consumed")
        ProfileDraft.discard(ProfileDraft.draft(for: app.profiles.profile(id: "p-chief")))
    }

    func testAPendingSelectionForAMissingProfileIsDropped() async throws {
        serveProfiles(three)
        let navigator = iOSNavigator()
        navigator.pendingProfileSelection = "p-gone"
        page(navigator: navigator) { SettingsProfilesList() }
        await waitForLabel("Coding")
        await waitFor("the signal wasn't consumed") { navigator.pendingProfileSelection == nil }
        XCTAssertNil(field("Profile name"), "a profile page opened for a profile that isn't there")
    }

    // MARK: One profile

    func testProfilePageSavesAnEditedPromptAndDropsItsDraft() async throws {
        serveProfiles(three)
        await app.profiles.load()
        page { SettingsProfile(profileID: "p-coding") }
        await waitFor("the profile page never loaded") { self.field(holding: "Coding") != nil }
        await type("Coding 2", into: try XCTUnwrap(field(holding: "Coding")))
        await waitForLabel("1 unsaved change")
        await press("Save")
        await waitForCall("ProfilesService/UpdateProfile")
        let req: Psmith_V1_UpdateProfileRequest = try XCTUnwrap(fake.last("ProfilesService/UpdateProfile"))
        XCTAssertEqual(req.id, "p-coding")
        XCTAssertEqual(req.name, "Coding 2")
        XCTAssertEqual(req.parentProfileID, "p-shared")
        await waitFor("the save bar stayed") { !self.has("Save") }
        XCTAssertEqual(app.profiles.profile(id: "p-coding")?.name, "Coding 2")
        let fresh = ProfileDraft.draft(for: app.profiles.profile(id: "p-coding"))
        XCTAssertEqual(fresh.changeCount, 0, "a saved draft was kept")
        ProfileDraft.discard(fresh)
    }

    func testProfilePageForADeletedProfileSaysItIsGone() async throws {
        serveProfiles(three)
        page { SettingsProfile(profileID: "p-deleted-elsewhere") }
        await waitForLabel("This profile is gone.")
    }

    func testProfilePageShowsWhyItCouldNotLoad() async throws {
        fake.on("ProfilesService/GetProfile", .unavailable("psmithd is restarting"))
        page { SettingsProfile(profileID: "p-coding") }
        await waitForLabel("Couldn't load this profile.")
        await waitForLabel("psmithd is restarting")
    }

    func testAFailedProfileSaveShowsTheErrorAndKeepsTheBar() async throws {
        serveProfiles(three)
        fake.on("ProfilesService/UpdateProfile", .failure(code: "invalid_argument", message: "name already taken"))
        await app.profiles.load()
        page { SettingsProfile(profileID: "p-coding") }
        await waitFor("the profile page never loaded") { self.field(holding: "Coding") != nil }
        await type("Chief of staff", into: try XCTUnwrap(field(holding: "Coding")))
        await press("Save")
        await waitForLabel("name already taken")
        await waitForElement("Save")
        ProfileDraft.discard(ProfileDraft.draft(for: app.profiles.profile(id: "p-coding")))
    }

    // MARK: Share or delete

    func testShareExportAsksTheServerAndOffersTheFile() async throws {
        serveProfiles(three)
        fake.on("ProfilesService/ExportProfile", .message(Psmith_V1_ExportProfileResponse.with {
            $0.payload = Data("bundle".utf8)
            $0.suggestedFilename = "coding.psmithprofile"
            $0.notices = ["The Brave Search API key. Secrets stay on this server."]
        }))
        await app.profiles.load()
        page { SettingsProfileShare(profileID: "p-coding") }
        await press("Export Coding")
        await waitForCall("ProfilesService/ExportProfile")
        let req: Psmith_V1_ExportProfileRequest = try XCTUnwrap(fake.last("ProfilesService/ExportProfile"))
        XCTAssertEqual(req.profileID, "p-coding")
        await waitForLabel("Share coding.psmithprofile")
        await waitForLabel("Secrets stay on this server.")
        XCTAssertEqual(app.profiles.pendingExport?.payload, Data("bundle".utf8))
    }

    func testShareDeleteAsksThenDeletesAndLeaves() async throws {
        serveProfiles(three)
        await app.profiles.load()
        page { SettingsProfileShare(profileID: "p-coding") }
        await press("Delete Coding")
        await waitForLabel("Delete Coding?")
        XCTAssertEqual(fake.count("ProfilesService/DeleteProfile"), 0)
        await press("Delete")
        await waitForCall("ProfilesService/DeleteProfile")
        let req: Psmith_V1_DeleteProfileRequest = try XCTUnwrap(fake.last("ProfilesService/DeleteProfile"))
        XCTAssertEqual(req.id, "p-coding")
        await waitFor("the deleted profile stayed in the model") { self.app.profiles.profile(id: "p-coding") == nil }
    }

    func testShareForAProfileThatIsGone() async throws {
        page { SettingsProfileShare(profileID: "p-nowhere") }
        await waitForLabel("This profile is gone.")
    }

    func testImportReviewConfirmsOrCancels() async throws {
        serveProfiles(three)
        fake.on("ProfilesService/ImportProfile") { body in
            let req = (try? Psmith_V1_ImportProfileRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_ImportProfileResponse.with {
                $0.profiles = [.with { $0.id = req.dryRun ? "" : "p-imported"; $0.name = "Pirate tutor 2" }]
                $0.renamed = ["Pirate tutor 2"]
                $0.warnings = [.with { $0.kind = .providerMissing; $0.message = "Needs a provider: OpenRouter."; $0.subject = "openrouter" }]
            })
        }
        await app.profiles.load()
        page { SettingsProfilesList() }
        await waitForLabel("Coding")
        await app.profiles.previewImport(payload: Data("bundle".utf8))
        let dry: Psmith_V1_ImportProfileRequest = try XCTUnwrap(fake.last("ProfilesService/ImportProfile"))
        XCTAssertTrue(dry.dryRun, "the review must not create anything")
        await waitForLabel("Nothing is created until you confirm.")
        await press("Cancel")
        await waitFor("the review stayed after Cancel") { self.app.profiles.pendingImport == nil }
        XCTAssertEqual(fake.count("ProfilesService/ImportProfile"), 1)

        await app.profiles.previewImport(payload: Data("bundle".utf8))
        await press("Import")
        await waitForCall("ProfilesService/ImportProfile", count: 3)
        let real: Psmith_V1_ImportProfileRequest = try XCTUnwrap(fake.last("ProfilesService/ImportProfile"))
        XCTAssertFalse(real.dryRun)
        XCTAssertEqual(real.payload, Data("bundle".utf8))
        await waitForLabel("Imported. Still needs setting up")
        await waitForLabel("Needs a provider: OpenRouter.")
        await press("Dismiss")
        await waitFor("the warnings stayed") { self.app.profiles.importWarnings.isEmpty }
    }

    // MARK: Plugins

    private var braveType: Psmith_V1_PluginType {
        .with {
            $0.name = "brave_search"
            $0.displayName = "Brave Search"
            $0.description_p = "Web search."
            $0.capabilities = .with { $0.configurable = true; $0.toolProvider = true }
            $0.configFields = [
                .with { $0.name = "api_key"; $0.display = "API key"; $0.type = .text; $0.required = true; $0.global = true },
                .with { $0.name = "count"; $0.display = "Default result count"; $0.type = .number },
            ]
        }
    }

    private func servePlugins(stored: String? = nil) {
        let brave = braveType
        fake.on("ProfilesService/ListPluginTypes", .message(Psmith_V1_ListPluginTypesResponse.with {
            $0.pluginTypes = [brave, .with { $0.name = "memory"; $0.displayName = "Memory" },
                              .with { $0.name = "mcp:linear"; $0.displayName = "Linear" }]
        }))
        fake.on("ProfilesService/ListUserPluginSettings", .message(Psmith_V1_ListUserPluginSettingsResponse.with {
            if let stored { $0.settings = [.with { $0.pluginName = "brave_search"; $0.config = Data(stored.utf8) }] }
        }))
        fake.on("ProfilesService/ListMCPServers", .message(Psmith_V1_ListMCPServersResponse.with {
            $0.servers = [.with { $0.id = "mcp-linear"; $0.name = "Linear"; $0.transport = "http"; $0.url = "https://mcp.linear.app/mcp" }]
        }))
        fake.on("ProfilesService/UpsertUserPluginSettings") { body in
            let req = (try? Psmith_V1_UpsertUserPluginSettingsRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_UpsertUserPluginSettingsResponse.with {
                $0.settings = .with { $0.pluginName = req.pluginName; $0.config = req.config }
            })
        }
    }

    func testPluginsListShowsWhatEachNeedsAndLeavesMCPToItsOwnGroup() async throws {
        servePlugins()
        page { SettingsPlugins() }
        await waitForLabel("Brave Search")
        await waitForLabel("Needs an API key")
        await waitForLabel("No shared settings")
        await waitForLabel("From MCP servers")
        XCTAssertEqual(labels().filter { $0.contains("Linear") }.count, 1, "an MCP plugin was listed with the built-ins too")
    }

    func testPluginsListFailureOffersRetry() async throws {
        fake.on("ProfilesService/ListPluginTypes", .unavailable("plugins are offline"))
        page { SettingsPlugins() }
        await waitForLabel("Couldn’t load plugins.")
        servePlugins()
        await press("Retry")
        await waitForLabel("Brave Search")
    }

    func testPluginSharedSettingsSaveAsJSON() async throws {
        servePlugins(stored: #"{"api_key":"old-key"}"#)
        await app.profiles.loadPluginTypes()
        await app.profiles.loadUserPluginSettings()
        let brave = try XCTUnwrap(app.profiles.pluginTypes.first { $0.name == "brave_search" })
        page { SettingsPluginConfig(plugin: brave) }
        await waitFor("the stored key never showed") { self.field(holding: "old-key") != nil }
        await waitForLabel("Default result count")
        await type("new-key", into: try XCTUnwrap(field(holding: "old-key")))
        await waitForLabel("1 unsaved change")
        await press("Save")
        await waitForCall("ProfilesService/UpsertUserPluginSettings")
        let req: Psmith_V1_UpsertUserPluginSettingsRequest = try XCTUnwrap(fake.last("ProfilesService/UpsertUserPluginSettings"))
        XCTAssertEqual(req.pluginName, "brave_search")
        XCTAssertEqual(try JSONSerialization.jsonObject(with: req.config) as? [String: String], ["api_key": "new-key"])
        await waitFor("the save bar stayed") { !self.has("Save") }
    }

    func testPluginSharedSettingsFailedSaveKeepsTheDraft() async throws {
        servePlugins(stored: #"{"api_key":"old-key"}"#)
        fake.on("ProfilesService/UpsertUserPluginSettings", .failure(code: "invalid_argument", message: "key rejected"))
        await app.profiles.loadPluginTypes()
        await app.profiles.loadUserPluginSettings()
        let brave = try XCTUnwrap(app.profiles.pluginTypes.first { $0.name == "brave_search" })
        page { SettingsPluginConfig(plugin: brave) }
        await waitFor("the stored key never showed") { self.field(holding: "old-key") != nil }
        await type("bad", into: try XCTUnwrap(field(holding: "old-key")))
        await press("Save")
        await waitForLabel("key rejected")
        await waitForElement("Save")
        XCTAssertNotNil(field(holding: "bad"))
    }

    /// Settings that didn't load must not be seeded from defaults: saving
    /// those would overwrite the real ones.
    func testPluginSharedSettingsThatDidNotLoadOfferRetryInsteadOfAForm() async throws {
        servePlugins(stored: #"{"api_key":"old-key"}"#)
        await app.profiles.loadPluginTypes()
        let brave = try XCTUnwrap(app.profiles.pluginTypes.first { $0.name == "brave_search" })
        fake.on("ProfilesService/ListUserPluginSettings", .unavailable())
        await app.profiles.loadUserPluginSettings()
        page { SettingsPluginConfig(plugin: brave) }
        await waitForLabel("Couldn’t load this plugin’s saved settings.")
        XCTAssertTrue(textFields().isEmpty, "a form showed over settings that never loaded")
        servePlugins(stored: #"{"api_key":"old-key"}"#)
        await press("Retry")
        await waitFor("retry didn't bring the stored key") { self.field(holding: "old-key") != nil }
    }

    // MARK: Profile plugins

    func testProfilePluginsAttachRemoveAndInheritedSwitch() async throws {
        serveProfiles(three)
        servePlugins(stored: #"{"api_key":"k"}"#)
        fake.on("ProfilesService/GetProfilePlugins") { body in
            let id = (try? Psmith_V1_GetProfilePluginsRequest(serializedBytes: body).profileID) ?? ""
            return .message(Psmith_V1_GetProfilePluginsResponse.with {
                if id == "p-shared" { $0.plugins = [.with { $0.pluginName = "memory"; $0.config = Data("{}".utf8) }] }
            })
        }
        await app.profiles.load()
        let draft = ProfileDraft(profile: try XCTUnwrap(app.profiles.profile(id: "p-coding")))
        page { SettingsProfilePlugins(draft: draft) }
        await waitForLabel("Inherited plugins run unless you turn them off here.")
        XCTAssertTrue(draft.pluginsLoaded)

        await press("Memory")
        XCTAssertEqual(draft.plugins.map(\.pluginName), ["memory"])
        XCTAssertEqual(draft.plugins.first?.disabled, true)
        await waitFor("the switch didn't read off") { self.value("Memory") == "Off" }
        await waitForLabel("1 unsaved change")
        await press("Memory")
        XCTAssertTrue(draft.plugins.isEmpty)

        await press(containing: "Add plugin")
        await waitForLabel("Linear")
        await press(containing: "Memory")
        await waitFor("the pick never attached") { draft.plugins.map(\.pluginName) == ["memory"] }
        XCTAssertEqual(draft.plugins.first?.disabled, false)
        await waitFor("the picker didn't pop") { self.has("Remove Memory") }
        await press("Remove Memory")
        XCTAssertTrue(draft.plugins.isEmpty)
    }

    func testProfilePluginsLoadFailureIsReadOnlyWithRetry() async throws {
        serveProfiles(three)
        servePlugins()
        fake.on("ProfilesService/GetProfilePlugins", .unavailable())
        await app.profiles.load()
        let draft = ProfileDraft(profile: try XCTUnwrap(app.profiles.profile(id: "p-chief")))
        page { SettingsProfilePlugins(draft: draft) }
        await waitForLabel("Couldn’t load this profile’s plugins.")
        XCTAssertFalse(hasText("Add plugin"), "an unloaded list must not be editable")
        fake.on("ProfilesService/GetProfilePlugins", .message(Psmith_V1_GetProfilePluginsResponse.with {
            $0.plugins = [.with { $0.pluginName = "brave_search"; $0.config = Data(#"{"count":5}"#.utf8) }]
        }))
        await press("Retry")
        await waitForLabel("Configure Brave Search")
        await waitForLabel("Global setup needed")
        await waitForElement("Tool")
    }

    func testProfilePluginConfigPageWritesIntoTheDraft() async throws {
        servePlugins()
        await app.profiles.loadPluginTypes()
        let draft = ProfileDraft(profile: SettingsBoard.coding)
        draft.seedPlugins([PsmithProfilePlugin(pluginName: "brave_search", ordinal: 0, config: Data(#"{"count":5}"#.utf8)),
                           PsmithProfilePlugin(pluginName: "memory", ordinal: 1, config: Data("{}".utf8))])
        let brave = draft.plugins[0].id, memory = draft.plugins[1].id
        page { ProfilePluginConfigPage(draft: draft, pluginID: brave) }
        await waitForLabel("For this profile")
        await waitForLabel("Shared settings, like credentials, live in Settings › Plugins.")
        XCTAssertFalse(textFields().isEmpty, "no editor for the per-profile field")

        page { ProfilePluginConfigPage(draft: draft, pluginID: memory) }
        await waitForLabel("Nothing to set per profile.")

        page { ProfilePluginConfigPage(draft: draft, pluginID: UUID()) }
        await waitForLabel("This plugin isn’t attached any more.")
    }

    // MARK: Servers

    private func server(_ id: String, _ name: String) -> Psmith_V1_MCPServer {
        .with { $0.id = id; $0.name = name; $0.transport = "http"; $0.url = "https://\(name.lowercased()).example/mcp"; $0.toolPrefix = "\(name.lowercased())_" }
    }

    private final class Servers: @unchecked Sendable {
        private let lock = NSLock()
        private var _list: [Psmith_V1_MCPServer]
        init(_ list: [Psmith_V1_MCPServer]) { _list = list }
        var list: [Psmith_V1_MCPServer] { lock.withLock { _list } }
        func remove(_ id: String) { lock.withLock { _list.removeAll { $0.id == id } } }
        func upsert(_ s: Psmith_V1_MCPServer) {
            lock.withLock {
                if let i = _list.firstIndex(where: { $0.id == s.id }) { _list[i] = s } else { _list.append(s) }
            }
        }
    }

    @discardableResult
    private func serveServers(_ list: [Psmith_V1_MCPServer]) -> Servers {
        let servers = Servers(list)
        fake.on("ProfilesService/ListMCPServers") { _ in .message(Psmith_V1_ListMCPServersResponse.with { $0.servers = servers.list }) }
        fake.on("ProfilesService/DeleteMCPServer") { body in
            servers.remove((try? Psmith_V1_DeleteMCPServerRequest(serializedBytes: body).id) ?? "")
            return .empty
        }
        fake.on("ProfilesService/UpsertMCPServer") { body in
            let req = (try? Psmith_V1_UpsertMCPServerRequest(serializedBytes: body)) ?? .init()
            let saved = Psmith_V1_MCPServer.with {
                $0.id = req.id.isEmpty ? "mcp-new" : req.id
                $0.name = req.name; $0.transport = req.transport; $0.url = req.url
                $0.command = req.command; $0.args = req.args; $0.toolPrefix = req.toolPrefix
                $0.hasHeaders_p = req.hasHeaders; $0.hasEnv_p = req.hasEnv
            }
            servers.upsert(saved)
            return .message(Psmith_V1_UpsertMCPServerResponse.with { $0.server = saved })
        }
        return servers
    }

    func testServersListLoadsOpensADetailAndTestsIt() async throws {
        serveServers([server("mcp-linear", "Linear"), server("mcp-github", "GitHub")])
        fake.on("ProfilesService/TestMCPServer", .message(Psmith_V1_TestMCPServerResponse.with {
            $0.ok = true; $0.toolNames = ["linear_list_issues", "linear_get_issue"]
        }))
        page { SettingsServers() }
        await waitForLabel("Linear")
        await waitForLabel("Not tested")
        await press(containing: "Linear")
        await waitForLabel("Delete server")
        await press("Test")
        await waitForCall("ProfilesService/TestMCPServer")
        let req: Psmith_V1_TestMCPServerRequest = try XCTUnwrap(fake.last("ProfilesService/TestMCPServer"))
        XCTAssertEqual(req.id, "mcp-linear")
        await waitForLabel("linear_get_issue")
        guard case .result(let result) = app.mcpServers.testStates["mcp-linear"] else {
            return XCTFail("no test result on the model: \(String(describing: app.mcpServers.testStates["mcp-linear"]))")
        }
        XCTAssertTrue(result.ok)
        XCTAssertEqual(result.toolNames.count, 2)
    }

    func testServersEmptyAndFailedStates() async throws {
        page { SettingsServers() }
        await waitForLabel("No servers yet")

        fake.on("ProfilesService/ListMCPServers", .unavailable("registry is offline"))
        page { SettingsServers() }
        await waitForLabel("registry is offline")
        serveServers([server("mcp-linear", "Linear")])
        await press("Retry")
        await waitForLabel("Linear")
    }

    func testServerDetailDeleteRemovesItFromTheRegistry() async throws {
        serveServers([server("mcp-linear", "Linear")])
        await app.mcpServers.load()
        page { SettingsServerDetail(serverID: "mcp-linear") }
        await press("Delete server")
        XCTAssertEqual(fake.count("ProfilesService/DeleteMCPServer"), 0)
        await press("Delete")
        await waitForCall("ProfilesService/DeleteMCPServer")
        let req: Psmith_V1_DeleteMCPServerRequest = try XCTUnwrap(fake.last("ProfilesService/DeleteMCPServer"))
        XCTAssertEqual(req.id, "mcp-linear")
        await waitFor("the deleted server stayed in the model") { self.app.mcpServers.servers.isEmpty }
    }

    func testServerDetailForAServerThatIsGone() async throws {
        page { SettingsServerDetail(serverID: "mcp-nowhere") }
        await waitForLabel("This server is gone.")
    }

    func testAddServerSendsTheTrimmedFormAndLeavesBlankSecretsUnset() async throws {
        serveServers([])
        page { SettingsAddServer(server: nil) }
        await waitFor("the form never showed") { self.field("GitHub") != nil }
        await type("  Linear ", into: try XCTUnwrap(field("GitHub")))
        await type(" https://mcp.linear.app/mcp ", into: try XCTUnwrap(field("https://example.com/mcp")))
        await type("linear_", into: try XCTUnwrap(field("Optional")))
        await press("Register")
        await waitForCall("ProfilesService/UpsertMCPServer")
        let req: Psmith_V1_UpsertMCPServerRequest = try XCTUnwrap(fake.last("ProfilesService/UpsertMCPServer"))
        XCTAssertEqual(req.id, "")
        XCTAssertEqual(req.name, "Linear")
        XCTAssertEqual(req.url, "https://mcp.linear.app/mcp")
        XCTAssertEqual(req.transport, "http")
        XCTAssertEqual(req.toolPrefix, "linear_")
        XCTAssertFalse(req.hasHeaders, "blank headers must leave the stored ones alone")
        XCTAssertFalse(req.hasEnv)
        await waitFor("the new server never reached the model") { self.app.mcpServers.servers.map(\.name) == ["Linear"] }
    }

    func testEditServerSeedsFromTheServerAndKeepsItsID() async throws {
        serveServers([server("mcp-linear", "Linear")])
        await app.mcpServers.load()
        let existing = try XCTUnwrap(app.mcpServers.servers.first)
        page { SettingsAddServer(server: existing) }
        await waitFor("the form wasn't seeded") { self.field(holding: "Linear") != nil }
        XCTAssertNotNil(field(holding: "https://linear.example/mcp"))
        await type("Linear (work)", into: try XCTUnwrap(field(holding: "Linear")))
        await press("Save")
        await waitForCall("ProfilesService/UpsertMCPServer")
        let req: Psmith_V1_UpsertMCPServerRequest = try XCTUnwrap(fake.last("ProfilesService/UpsertMCPServer"))
        XCTAssertEqual(req.id, "mcp-linear")
        XCTAssertEqual(req.name, "Linear (work)")
        XCTAssertEqual(req.toolPrefix, "linear_")
    }

    func testAFailedServerSaveShowsTheErrorAndStays() async throws {
        fake.on("ProfilesService/UpsertMCPServer", .failure(code: "invalid_argument", message: "url is not reachable"))
        page { SettingsAddServer(server: nil) }
        await waitFor("the form never showed") { self.field("GitHub") != nil }
        await type("Broken", into: try XCTUnwrap(field("GitHub")))
        await type("https://nope.example", into: try XCTUnwrap(field("https://example.com/mcp")))
        await press("Register")
        await waitForLabel("url is not reachable")
        XCTAssertNotNil(field(holding: "Broken"), "a failed save must keep the form")
    }

    func testServerDraftSeedsFromAStoredServer() {
        let s = PsmithMCPServer(id: "x", name: "Firecrawl", transport: "stdio", command: "npx", hasEnv: true)
        let draft = MCPServerDraft(s)
        XCTAssertEqual(draft.name, "Firecrawl")
        XCTAssertEqual(draft.transport, "stdio")
        XCTAssertEqual(draft.command, "npx")
        XCTAssertEqual(draft.env, "", "secrets are write only")
        XCTAssertEqual(MCPServerDraft().transport, "http")
    }

    func testServerStatusLine() {
        XCTAssertEqual(MCPServerStatus.line(nil).0, "Not tested")
        XCTAssertEqual(MCPServerStatus.line(.testing).0, "Testing…")
        XCTAssertEqual(MCPServerStatus.line(.result(PsmithMCPServerTestResult(ok: true, errorMessage: "", toolNames: ["a"]))).0,
                       "Connected · 1 tool")
        XCTAssertEqual(MCPServerStatus.line(.result(PsmithMCPServerTestResult(ok: true, errorMessage: "", toolNames: ["a", "b"]))).0,
                       "Connected · 2 tools")
        XCTAssertEqual(MCPServerStatus.line(.result(PsmithMCPServerTestResult(ok: false, errorMessage: "exit status 1", toolNames: []))).0,
                       "Failed · exit status 1")
    }

    func testPluginSetupNamesWhatIsMissing() {
        func field(_ display: String) -> PsmithConfigField {
            PsmithConfigField(name: display, display: display, description: "", type: .text, defaultJSON: "",
                              options: [], required: true, global: true)
        }
        XCTAssertEqual(PluginSetup.needs([field("API key")]), "Needs an API key")
        XCTAssertEqual(PluginSetup.needs([field("Base URL")]), "Needs a base url")
        XCTAssertEqual(PluginSetup.needs([field("Endpoint")]), "Needs an endpoint")
        XCTAssertEqual(PluginSetup.needs([field("A"), field("B")]), "Needs 2 settings")
        XCTAssertEqual(PluginSetup.unsetGlobals(SettingsBoard.brave, config: Data()).map(\.name), ["api_key"])
        XCTAssertEqual(PluginSetup.unsetGlobals(SettingsBoard.brave, config: Data(#"{"api_key":"k"}"#.utf8)).map(\.name), [])
        XCTAssertEqual(PluginSetup.unsetGlobals(SettingsBoard.memory, config: Data()).count, 0)
    }
}
