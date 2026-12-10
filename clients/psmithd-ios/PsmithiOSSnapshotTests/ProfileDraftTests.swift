import Foundation
import SwiftUI
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The profile draft and the lookups the profile pages share: what counts
/// as a change, and exactly what a save sends to the server.
@MainActor
final class ProfileDraftTests: XCTestCase {
    override func tearDown() async throws {
        FakeAppCaches.removeAll()
        try await super.tearDown()
    }

    private func proto(_ id: String, _ name: String) -> Psmith_V1_Profile {
        var p = Psmith_V1_Profile()
        p.id = id
        p.name = name
        return p
    }

    // MARK: Change counting

    func testAModelChoiceCountsOnce() {
        var a = ProfileFields(SettingsBoard.demo)
        let b = a
        a.defaultProviderID = "provider-openai"
        a.defaultModelID = "gpt"
        XCTAssertEqual(a.changes(from: b), 1, "provider and model are one choice")
        a.compressionProviderID = "provider-openai"
        a.titleModelID = "other"
        XCTAssertEqual(a.changes(from: b), 3)
    }

    func testEveryFieldCounts() {
        let base = ProfileFields()
        var f = ProfileFields()
        f.name = "n"; f.description = "d"; f.favorite = true; f.parentOnly = true; f.parentProfileID = "p"
        f.defaultModelID = "m"; f.systemMessage = "s"; f.defaultUserMessage = "u"; f.welcomeMessage = "w"
        f.compressionMode = .append; f.compressionModelID = "c"; f.compressionGuide = "g"
        f.titleProviderKind = PsmithTitleProviderKind.appleFoundation; f.titleModelID = "t"; f.titleGuide = "tg"
        XCTAssertEqual(f.changes(from: base), 15)
        XCTAssertEqual(base.changes(from: base), 0)
    }

    func testPluginChangesCompareRowByRow() {
        let draft = ProfileDraft(profile: SettingsBoard.demo)
        XCTAssertEqual(draft.pluginChanges, 0, "plugins that haven't loaded can't have changed")
        draft.seedPlugins([
            PsmithProfilePlugin(pluginName: "brave_search", ordinal: 0, config: Data(#"{"count":5}"#.utf8)),
            PsmithProfilePlugin(pluginName: "memory", ordinal: 1, config: Data("{}".utf8), disabled: true),
        ])
        XCTAssertEqual(draft.pluginChanges, 0)
        XCTAssertFalse(draft.isDirty)

        draft.plugins[0].config["count"] = 8
        XCTAssertEqual(draft.pluginChanges, 1)
        draft.plugins.append(ProfileDraftPlugin(pluginName: "council", config: [:]))
        XCTAssertEqual(draft.pluginChanges, 2)
        draft.plugins.removeAll()
        XCTAssertEqual(draft.pluginChanges, 2, "both stored rows are gone")
        XCTAssertTrue(draft.isDirty)

        draft.revert()
        XCTAssertEqual(draft.plugins.map(\.pluginName), ["brave_search", "memory"])
        XCTAssertEqual(draft.plugins[0].config["count"] as? Int, 5)
        XCTAssertTrue(draft.plugins[1].disabled)
        XCTAssertEqual(draft.changeCount, 0)
    }

    func testANewProfileIsDirtyOnceNamedAndSavableOnlyWithAName() {
        let draft = ProfileDraft(profile: nil)
        XCTAssertTrue(draft.isNew)
        XCTAssertFalse(draft.isDirty)
        XCTAssertFalse(draft.canSave)
        draft.fields.favorite = true
        XCTAssertTrue(draft.isDirty)
        XCTAssertFalse(draft.canSave, "a profile with no name can't be created")
        draft.fields.name = "  "
        XCTAssertFalse(draft.canSave)
        draft.fields.name = "Scratch"
        XCTAssertTrue(draft.canSave)
        draft.saving = true
        XCTAssertFalse(draft.canSave)
    }

    func testDraftsAreKeptPerProfileUntilDiscarded() {
        let first = ProfileDraft.draft(for: SettingsBoard.coding)
        first.fields.name = "Coding, edited"
        XCTAssertTrue(ProfileDraft.draft(for: SettingsBoard.coding) === first, "backing out and returning lost the draft")
        XCTAssertFalse(ProfileDraft.draft(for: SettingsBoard.council) === first)
        ProfileDraft.discard(first)
        let again = ProfileDraft.draft(for: SettingsBoard.coding)
        XCTAssertFalse(again === first)
        XCTAssertEqual(again.fields.name, "Coding")
        ProfileDraft.discard(again)
        ProfileDraft.discard(ProfileDraft.draft(for: SettingsBoard.council))

        let new = ProfileDraft.draft(for: nil)
        XCTAssertTrue(ProfileDraft.draft(for: nil) === new)
        ProfileDraft.discard(new)
    }

    // MARK: Saving

    func testSavingAnExistingProfileSendsThePatchAndClearsEmptiedFields() async throws {
        let server = try FakePsmithd()
        server.on("ProfilesService/UpdateProfile", .message(Psmith_V1_UpdateProfileResponse.with { $0.profile = proto("p-demo-7", "Demo 2") }))
        let app = fakeApp(server)
        app.profiles.profiles = SettingsBoard.profiles
        let draft = ProfileDraft(profile: SettingsBoard.demo)
        draft.fields.name = "  Demo 2 "
        draft.fields.systemMessage = "  \n"
        draft.fields.parentProfileID = nil
        draft.fields.compressionProviderID = nil
        draft.fields.compressionModelID = nil
        draft.fields.titleGuide = " Short titles \n"
        draft.fields.favorite = true
        draft.fields.description = " for demos "

        let ok = await draft.save(app.profiles)

        XCTAssertTrue(ok)
        let req: Psmith_V1_UpdateProfileRequest = try XCTUnwrap(server.last("ProfilesService/UpdateProfile"))
        XCTAssertEqual(req.id, "p-demo-7")
        XCTAssertEqual(req.name, "Demo 2")
        XCTAssertFalse(req.hasSystemMessage, "an emptied prompt is cleared, not sent as whitespace")
        XCTAssertFalse(req.hasParentProfileID)
        XCTAssertEqual(req.titleGuide, "Short titles")
        XCTAssertEqual(req.description_p, "for demos")
        XCTAssertTrue(req.favorite)
        XCTAssertEqual(req.titleProviderID, "provider-anthropic")
        XCTAssertEqual(req.titleModelID, "claude-haiku-4-5")
        XCTAssertEqual(Set(req.clearFields_p), [
            "parent_profile_id", "system_message", "default_user_message", "compression_guide", "compression_mode",
            "compression_provider_id", "compression_model_id", "title_provider_kind", "welcome_message",
        ])
        // The defaults blob is replaced whole, so the call settings the
        // profile page doesn't edit ride along.
        XCTAssertEqual(req.defaultSettings.defaultModelID, "claude-opus-4-7")
        XCTAssertEqual(req.defaultSettings.callSettings.temperature, 0.4)
        XCTAssertEqual(req.defaultSettings.callSettings.maxOutputTokens, 4_096)

        XCTAssertEqual(server.count("ProfilesService/SetProfilePlugins"), 0, "plugins that never loaded must not be written")
        XCTAssertEqual(draft.changeCount, 0, "a saved draft has nothing unsaved")
        XCTAssertFalse(draft.saving)
        XCTAssertNil(draft.error)
        XCTAssertGreaterThanOrEqual(server.count("ProfilesService/ListProfiles"), 1, "the list reloads after a save")
    }

    func testSavingANewProfileCreatesItThenWritesItsPlugins() async throws {
        let server = try FakePsmithd()
        server.on("ProfilesService/CreateProfile", .message(Psmith_V1_CreateProfileResponse.with { $0.profile = proto("p-new", "Scratch") }))
        let app = fakeApp(server)
        let draft = ProfileDraft(profile: nil)
        draft.fields.name = "Scratch"
        draft.fields.parentProfileID = "p-chief-4"
        draft.fields.compressionMode = .append
        draft.fields.titleProviderKind = PsmithTitleProviderKind.appleFoundation
        draft.fields.welcomeMessage = "Hello."
        draft.plugins = [
            ProfileDraftPlugin(pluginName: "brave_search", config: ["count": 5]),
            ProfileDraftPlugin(pluginName: "memory", config: ["ignored": true], disabled: true),
        ]

        let ok = await draft.save(app.profiles)

        XCTAssertTrue(ok)
        let req: Psmith_V1_CreateProfileRequest = try XCTUnwrap(server.last("ProfilesService/CreateProfile"))
        XCTAssertEqual(req.name, "Scratch")
        XCTAssertEqual(req.parentProfileID, "p-chief-4")
        XCTAssertEqual(req.compressionMode, .append)
        XCTAssertEqual(req.titleProviderKind, PsmithTitleProviderKind.appleFoundation)
        XCTAssertEqual(req.welcomeMessage, "Hello.")
        XCTAssertFalse(req.hasSystemMessage)

        let plugins: Psmith_V1_SetProfilePluginsRequest = try XCTUnwrap(server.last("ProfilesService/SetProfilePlugins"))
        XCTAssertEqual(plugins.profileID, "p-new", "plugins go to the profile the create returned")
        XCTAssertEqual(plugins.plugins.map(\.pluginName), ["brave_search", "memory"])
        XCTAssertEqual(plugins.plugins.map(\.ordinal), [0, 1])
        XCTAssertEqual(plugins.plugins.map(\.disabled), [false, true])
        XCTAssertEqual(try JSONSerialization.jsonObject(with: plugins.plugins[0].config) as? [String: Int], ["count": 5])
        XCTAssertEqual(String(data: plugins.plugins[1].config, encoding: .utf8), "{}", "a disabled row carries no config")
        XCTAssertFalse(draft.isNew)
        XCTAssertEqual(draft.pluginChanges, 0)
    }

    /// The create landed but the plugin write failed: saving again must
    /// update that profile, not create a second one.
    func testARetriedSaveAfterAFailedPluginWriteUpdatesTheCreatedProfile() async throws {
        let server = try FakePsmithd()
        server.on("ProfilesService/CreateProfile", .message(Psmith_V1_CreateProfileResponse.with { $0.profile = proto("p-new", "Scratch") }))
        server.on("ProfilesService/SetProfilePlugins", .unavailable("plugins are down"))
        let app = fakeApp(server)
        let draft = ProfileDraft(profile: nil)
        draft.fields.name = "Scratch"
        draft.plugins = [ProfileDraftPlugin(pluginName: "memory", config: [:])]

        let first = await draft.save(app.profiles)
        XCTAssertFalse(first)
        XCTAssertTrue(try XCTUnwrap(draft.error).contains("plugins are down"), draft.error ?? "")
        XCTAssertFalse(draft.isNew)

        server.on("ProfilesService/SetProfilePlugins", .empty)
        server.on("ProfilesService/UpdateProfile", .message(Psmith_V1_UpdateProfileResponse.with { $0.profile = proto("p-new", "Scratch") }))
        let second = await draft.save(app.profiles)
        XCTAssertTrue(second)
        XCTAssertEqual(server.count("ProfilesService/CreateProfile"), 1, "the retry created a second profile")
        let update: Psmith_V1_UpdateProfileRequest = try XCTUnwrap(server.last("ProfilesService/UpdateProfile"))
        XCTAssertEqual(update.id, "p-new")
        XCTAssertNil(draft.error)
    }

    func testAFailedSaveKeepsTheDraftAndShowsWhy() async throws {
        let server = try FakePsmithd()
        server.on("ProfilesService/UpdateProfile", .failure(code: "invalid_argument", message: "name already taken"))
        let app = fakeApp(server)
        let draft = ProfileDraft(profile: SettingsBoard.demo)
        draft.fields.name = "Coding"
        let ok = await draft.save(app.profiles)
        XCTAssertFalse(ok)
        XCTAssertTrue(try XCTUnwrap(draft.error).contains("name already taken"), draft.error ?? "")
        XCTAssertEqual(draft.changeCount, 1)
        XCTAssertFalse(draft.saving)
    }

    func testANamelessDraftIsNotSent() async throws {
        let server = try FakePsmithd()
        let draft = ProfileDraft(profile: nil)
        let ok = await draft.save(fakeApp(server).profiles)
        XCTAssertFalse(ok)
        XCTAssertEqual(server.methods, [])
    }

    func testLoadPluginsSeedsOnceAndFlagsAFailure() async throws {
        let server = try FakePsmithd()
        server.on("ProfilesService/GetProfilePlugins", .message(Psmith_V1_GetProfilePluginsResponse.with {
            $0.plugins = [Psmith_V1_ProfilePlugin.with { $0.pluginName = "memory"; $0.config = Data("{}".utf8) }]
        }))
        let app = fakeApp(server)
        let draft = ProfileDraft(profile: SettingsBoard.demo)
        await draft.loadPlugins(app.profiles)
        XCTAssertTrue(draft.pluginsLoaded)
        XCTAssertEqual(draft.plugins.map(\.pluginName), ["memory"])
        XCTAssertEqual(server.count("ProfilesService/ListPluginTypes"), 1)

        draft.plugins.removeAll()
        await draft.loadPlugins(app.profiles)
        XCTAssertTrue(draft.plugins.isEmpty, "a second load overwrote an edit in progress")
        XCTAssertEqual(server.count("ProfilesService/GetProfilePlugins"), 1)

        let down = try FakePsmithd()
        down.on("ProfilesService/GetProfilePlugins", .unavailable())
        let failing = ProfileDraft(profile: SettingsBoard.coding)
        await failing.loadPlugins(fakeApp(down).profiles)
        XCTAssertTrue(failing.pluginsLoadFailed)
        XCTAssertFalse(failing.pluginsLoaded, "a failed load must leave the list read only")

        let new = ProfileDraft(profile: nil)
        await new.loadPlugins(app.profiles)
        XCTAssertTrue(new.pluginsLoaded, "a new profile has no plugins to fetch")
    }

    // MARK: Lookups

    func testAncestorsStopAtACycleAndAfterTenHops() {
        let a = SettingsBoard.profile("a", "A", parent: "b")
        let b = SettingsBoard.profile("b", "B", parent: "c")
        let c = SettingsBoard.profile("c", "C", parent: "a")
        XCTAssertEqual(ProfileLookup.ancestors(of: "b", in: [a, b, c]).map(\.id), ["b", "c", "a"])
        XCTAssertEqual(ProfileLookup.ancestors(of: nil, in: [a, b, c]).map(\.id), [])
        XCTAssertEqual(ProfileLookup.ancestors(of: "missing", in: [a, b, c]).map(\.id), [])

        let chain = (0..<15).map { SettingsBoard.profile("n\($0)", "N\($0)", parent: "n\($0 + 1)") }
        XCTAssertEqual(ProfileLookup.ancestors(of: "n0", in: chain).count, 10)
    }

    func testOverrideCountCountsBlocksThatSetSomething() {
        XCTAssertEqual(ProfileLookup.overrideCount(nil), 0)
        XCTAssertEqual(ProfileLookup.overrideCount(PsmithCallSettings()), 0)
        var cs = PsmithCallSettings(temperature: 0.2, topP: 0.9, maxOutputTokens: 10, stopSequences: ["x"], topK: 4,
                                    thinking: PsmithThinkingSettings(effort: .low), explicitCache: false)
        cs.anthropic = PsmithAnthropicExtras(cacheEnabled: true)
        cs.openai = PsmithOpenAIExtras(seed: 1)
        cs.google = PsmithGoogleExtras(candidateCount: 2)
        XCTAssertEqual(ProfileLookup.overrideCount(cs), 10)
        cs.openai = PsmithOpenAIExtras()
        cs.thinking = PsmithThinkingSettings()
        XCTAssertEqual(ProfileLookup.overrideCount(cs), 8, "an empty block overrides nothing")
    }

    func testModelNameFallsBackToTheID() {
        let app = SettingsBoard.app()
        XCTAssertEqual(ProfileLookup.modelName(app.profiles, provider: "provider-anthropic", model: "claude-haiku-4-5"),
                       "Claude Haiku 4.5")
        XCTAssertEqual(ProfileLookup.modelName(app.profiles, provider: "provider-anthropic", model: "retired"), "retired")
        XCTAssertNil(ProfileLookup.modelName(app.profiles, provider: nil, model: "claude-haiku-4-5"))
        XCTAssertNil(ProfileLookup.modelName(app.profiles, provider: "provider-anthropic", model: nil))
    }

    func testATemplateProfileIsGray() {
        XCTAssertEqual(ProfileLookup.color(SettingsBoard.shared, theme: .slate), IKS.parentGray)
        XCTAssertEqual(ProfileLookup.color(SettingsBoard.coding, theme: .slate),
                       ProfileColor.color(for: SettingsBoard.coding.id, theme: .slate))
    }

    /// Root first; a nearer profile overrides by name and a disabled row
    /// takes the plugin away.
    func testInheritedPluginsResolveRootFirst() {
        let app = SettingsBoard.app()
        let root = SettingsBoard.profile("root", "Root")
        let mid = SettingsBoard.profile("mid", "Mid", parent: "root")
        let leaf = SettingsBoard.profile("leaf", "Leaf", parent: "mid")
        app.profiles.profiles = [root, mid, leaf]
        func row(_ name: String, disabled: Bool = false) -> PsmithProfilePlugin {
            PsmithProfilePlugin(pluginName: name, ordinal: 0, config: Data("{}".utf8), disabled: disabled)
        }
        app.profiles.profilePlugins = [
            "root": [row("memory"), row("brave_search"), row("council")],
            "mid": [row("brave_search"), row("council", disabled: true), row("text_injector")],
        ]
        let got = ProfileInheritance.inherited(parentID: "mid", profiles: app.profiles)
        XCTAssertEqual(got.map(\.pluginName), ["memory", "brave_search", "text_injector"])
        XCTAssertEqual(got.map(\.from.id), ["root", "mid", "mid"])
        XCTAssertEqual(got.map(\.id), got.map(\.pluginName))
        XCTAssertTrue(ProfileInheritance.inherited(parentID: nil, profiles: app.profiles).isEmpty)
    }

    func testLoadChainFetchesOnlyAncestorsNotYetLoaded() async throws {
        let server = try FakePsmithd()
        let app = fakeApp(server)
        app.profiles.profiles = [SettingsBoard.profile("root", "Root"), SettingsBoard.profile("mid", "Mid", parent: "root")]
        app.profiles.profilePlugins = ["mid": []]
        await ProfileInheritance.loadChain(parentID: "mid", profiles: app.profiles)
        let asked = server.calls("ProfilesService/GetProfilePlugins").compactMap {
            try? Psmith_V1_GetProfilePluginsRequest(serializedBytes: $0).profileID
        }
        XCTAssertEqual(asked, ["root"])
    }

    // MARK: Plugin config encoding

    func testPluginConfigDecodesObjectsOnly() {
        XCTAssertEqual(decodePluginConfig(Data(#"{"a":1,"b":"x"}"#.utf8))["a"] as? Int, 1)
        XCTAssertTrue(decodePluginConfig(Data()).isEmpty)
        XCTAssertTrue(decodePluginConfig(Data("not json".utf8)).isEmpty)
        XCTAssertTrue(decodePluginConfig(Data("[1,2]".utf8)).isEmpty)
        XCTAssertTrue(decodePluginConfig(Data("3".utf8)).isEmpty)
    }

    func testPluginConfigEncodesWithoutNulls() throws {
        let data = encodePluginConfig(["keep": "yes", "drop": NSNull(), "n": 2])
        let back = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        XCTAssertEqual(Set(back.keys), ["keep", "n"])
        XCTAssertEqual(String(data: encodePluginConfig([:]), encoding: .utf8), "{}")
    }

    func testANewPluginStartsFromItsPerProfileDefaults() {
        func field(_ name: String, _ json: String, global: Bool = false) -> PsmithConfigField {
            PsmithConfigField(name: name, display: name, description: "", type: .text, defaultJSON: json,
                              options: [], required: false, global: global)
        }
        let type = PsmithPluginType(name: "t", displayName: "T", description: "", capabilities: .init(configurable: true),
                                    configFields: [field("count", "5"), field("on", "true"), field("label", #""hi""#),
                                                   field("none", ""), field("broken", "{"),
                                                   field("secret", #""x""#, global: true)])
        let initial = initialConfigFromDefaults(type)
        XCTAssertEqual(initial["count"] as? Int, 5)
        XCTAssertEqual(initial["on"] as? Bool, true)
        XCTAssertEqual(initial["label"] as? String, "hi")
        XCTAssertEqual(Set(initial.keys), ["count", "on", "label"], "global fields and blank or broken defaults are left out")
    }
}
