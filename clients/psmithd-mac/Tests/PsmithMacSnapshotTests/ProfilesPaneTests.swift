import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The Profiles pane on a fake server: the list, a profile's five tabs
/// under one save bar, a plugin's per-profile page, new profiles, import
/// and export. What a click or typed text sends is read off the requests
/// the server received.
@Suite(.serialized)
@MainActor
struct ProfilesPaneTests {
    static let size = CGSize(width: 1052, height: 900)

    private func mount(_ fake: ProfilesSettingsFake, select id: String? = nil, tab: SettingsProfileTab = .general,
                       height: CGFloat = 900) async -> (Bench, BenchWorld) {
        let world = BenchWorld(profiles: fake)
        world.navigator.settingsProfileTab = tab
        world.app.profiles.selectedID = id
        let bench = await world.mount(ProfilesPane(model: world.app.profiles), size: CGSize(width: Self.size.width, height: height))
        await bench.waitFor("the profiles never loaded") { bench.has("Add profile…") && !world.app.profiles.profiles.isEmpty }
        await bench.pump(0.4)
        return (bench, world)
    }

    // MARK: The list

    @Test
    func theListShowsEachProfilesParentsAndMarksAndAClickOpensIt() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        #expect(bench.has("Shared Defaults, Parent only"))
        #expect(bench.has("Coding, Shared Defaults, Default"))
        #expect(bench.has("Code Review, Coding ‹ Shared Defaults"), "nearest parent first")
        #expect(bench.has("Writing"))
        // The first profile in the server's order opens by itself.
        #expect(world.app.profiles.selectedID == "p-shared")
        #expect(bench.field("Name")?.stringValue == "Shared Defaults")
        #expect(bench.has("Standalone profile"))
        bench.snapshot("general")

        let review = try #require(bench.control(containing: "Code Review"))
        await bench.click(review)
        await bench.waitFor("Code Review never opened") { bench.field("Name")?.stringValue == "Code Review" }
        #expect(bench.has("Inherits from Coding"))
        #expect(world.app.profiles.selectedID == "p-review")
    }

    @Test
    func theFilterMatchesNamesAndDescriptions() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        await bench.fill("Filter profiles", "DRAFT")
        await bench.waitFor("the filter never applied") { !bench.has("Shared Defaults, Parent only") }
        #expect(bench.control("Writing") != nil, "matched on its description")
        #expect(bench.control("Code Review, Coding ‹ Shared Defaults") == nil)
        await bench.fill("Filter profiles", "cod")
        await bench.waitFor("the name filter never applied") { bench.control("Code Review, Coding ‹ Shared Defaults") != nil }
        #expect(bench.has("Coding, Shared Defaults, Default"))
        #expect(bench.control("Writing") == nil)
    }

    @Test
    func withNoProfilesThePaneSaysSo() async throws {
        let fake = try ProfilesSettingsFake(profiles: [])
        defer { fake.stop() }
        let world = BenchWorld(profiles: fake)
        let bench = await world.mount(ProfilesPane(model: world.app.profiles), size: Self.size)
        defer { bench.close() }
        await bench.waitForLabel("No profiles yet")
        #expect(bench.has("Add one from the list."))
        bench.snapshot("empty")
    }

    // MARK: General

    @Test
    func aRenameIsDiscardedThenSavedWithOnlyTheBlanksCleared() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-writing")
        defer { bench.close() }
        #expect(bench.field("Name")?.stringValue == "Writing")
        #expect(!bench.has("Save"), "nothing to save until something changes")

        await bench.fill("Name", "Essays")
        await bench.waitForLabel("Name changed", timeout: 3)
        await bench.click("Discard")
        await bench.waitForNoLabel("Save")
        #expect(bench.field("Name")?.stringValue == "Writing")
        #expect(fake.updates.isEmpty)

        await bench.fill("Name", "  Essays ")
        await bench.fill("Description", "Long reads.")
        #expect(bench.value("Parent only") == "0")
        await bench.click("Parent only")
        await bench.waitForLabel("Name and 2 more changed", timeout: 3)
        bench.snapshot("unsaved")
        await bench.click("Save")
        guard await bench.waitFor("the save never reached the server", { fake.updates.count == 1 }) else { return }
        let sent = try #require(fake.updates.first)
        #expect(sent.id == "p-writing")
        #expect(sent.name == "Essays", "the name is trimmed")
        #expect(sent.description_p == "Long reads.")
        #expect(sent.hasParentOnly && sent.parentOnly)
        #expect(sent.systemMessage == "Write plainly.")
        #expect(sent.defaultSettings.defaultModelID == "gpt-large")
        // Blank fields are named so the server reverts them to inherit;
        // the ones this profile sets are not.
        #expect(sent.clearFields_p.contains("parent_profile_id"))
        #expect(sent.clearFields_p.contains("welcome_message"))
        #expect(sent.clearFields_p.contains("compression_mode"))
        #expect(!sent.clearFields_p.contains("system_message"))
        #expect(!sent.clearFields_p.contains("default_settings"))
        await bench.waitForNoLabel("Save")
        #expect(bench.has("Essays, Parent only"), "the list follows the rename and the switch")
        #expect(bench.value("Parent only") == "1")
    }

    @Test
    func aSaveTheServerRefusesKeepsTheEditAndSaysWhy() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-writing")
        defer { bench.close() }
        fake.backend.fail("ProfilesService/UpdateProfile", code: "already_exists", "a profile named Coding exists")
        await bench.fill("Name", "Coding")
        await bench.click("Save")
        await bench.waitForLabel("Couldn't save")
        #expect(bench.has(containing: "a profile named Coding exists"))
        #expect(bench.field("Name")?.stringValue == "Coding")
        #expect(bench.has("Save"), "still unsaved")
        bench.snapshot("save-failed")
    }

    @Test
    func theParentCardsLeaveOutTheProfileAndItsDescendantsAndAPickSaves() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-coding")
        defer { bench.close() }
        #expect(bench.has("Inherits from Shared Defaults"))
        #expect(bench.has("None, Standalone"))
        #expect(bench.has("Shared Defaults, Parent only"))
        #expect(bench.has("Writing, Long-form drafts."))
        #expect(!bench.has("Coding, Reviews and refactors."), "a profile can't be its own parent")
        #expect(!bench.has("Code Review, Reads a diff line by line."), "nor inherit from its own child")
        #expect(Bench.isSelected(bench.control("Shared Defaults, Parent only", index: 1) ?? bench.control("Shared Defaults, Parent only")))

        await bench.click("Writing, Long-form drafts.")
        await bench.waitForLabel("Parent changed", timeout: 3)
        #expect(bench.has("Inherits from Writing"), "the head follows the draft")
        await bench.click("Save")
        guard await bench.waitFor("the parent never reached the server", { fake.updates.count == 1 }) else { return }
        #expect(fake.updates[0].parentProfileID == "p-writing")
        #expect(!fake.updates[0].clearFields_p.contains("parent_profile_id"))
        await bench.waitForNoLabel("Save")
        #expect(bench.has("Coding, Writing, Default"), "the list shows the new parent")

        await bench.click("None, Standalone")
        await bench.waitForLabel("Parent changed", timeout: 3)
        await bench.click("Save")
        guard await bench.waitFor("clearing the parent never reached the server", { fake.updates.count == 2 }) else { return }
        #expect(!fake.updates[1].hasParentProfileID)
        #expect(fake.updates[1].clearFields_p.contains("parent_profile_id"))
        await bench.waitForLabel("Standalone profile")
    }

    @Test
    func theFavoriteAndDefaultSwitchesSaveAtOnce() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-writing")
        defer { bench.close() }
        #expect(bench.value("Favorite") == "1")
        #expect(bench.value("Default") == "0")
        #expect(bench.has("Coding is the default now."))

        await bench.click("Favorite")
        guard await bench.waitFor("the favorite never reached the server", { fake.updates.count == 1 }) else { return }
        #expect(fake.updates[0].hasFavorite && !fake.updates[0].favorite)
        #expect(!fake.updates[0].hasName, "only the flag is sent")
        await bench.waitFor("the switch didn't follow") { bench.value("Favorite") == "0" }
        #expect(!bench.has("Save"), "a switch that saves at once leaves nothing unsaved")

        await bench.click("Default")
        guard await bench.waitFor("the default never reached the server", { fake.backend.count("ProfilesService/SetDefaultProfile") == 1 }) else { return }
        let set: [Psmith_V1_SetDefaultProfileRequest] = fake.backend.requests("ProfilesService/SetDefaultProfile")
        #expect(set.first?.profileID == "p-writing")
        await bench.waitForLabel("New conversations start with this profile.")
        #expect(bench.value("Default") == "1")
        #expect(bench.has("Writing, Default"))
        #expect(bench.has("Coding, Shared Defaults"), "the old default loses its chip")

        await bench.click("Default")
        await bench.waitForLabel("New conversations ask which profile to use.")
        let cleared: [Psmith_V1_SetDefaultProfileRequest] = fake.backend.requests("ProfilesService/SetDefaultProfile")
        #expect(cleared.count == 2 && cleared[1].profileID.isEmpty, "off clears the account's default")
    }

    @Test
    func deleteAsksInItsRowAndAParentWithChildrenCant() async throws {
        var profiles = ProfilesSettingsFake.family()
        profiles.append(ProfilesSettingsFake.profile("p-notes", "Notes", parent: "p-shared"))
        let fake = try ProfilesSettingsFake(profiles: profiles)
        defer { fake.stop() }
        let (bench, world) = await mount(fake, select: "p-shared")
        defer { bench.close() }
        #expect(bench.has("Coding, Notes inherit from this one. Change or delete them first."))
        #expect(!bench.isEnabled("Delete…"))

        let coding = try #require(bench.control("Coding, Shared Defaults, Default"))
        await bench.click(coding)
        await bench.waitForLabel("Code Review inherits from this one. Change or delete it first.")
        #expect(!bench.isEnabled("Delete…"))

        let review = try #require(bench.control("Code Review, Coding ‹ Shared Defaults"))
        await bench.click(review)
        await bench.waitForLabel("This can’t be undone. A profile that conversations use can’t be deleted.")
        await bench.click("Delete…")
        await bench.waitForLabel("Delete Code Review?")
        bench.snapshot("confirm-delete")
        await bench.click("Cancel")
        await bench.waitForLabel("Delete…")
        #expect(fake.backend.count("ProfilesService/DeleteProfile") == 0)

        await bench.click("Delete…")
        await bench.click("Delete Profile")
        guard await bench.waitFor("the delete never reached the server", { fake.backend.count("ProfilesService/DeleteProfile") == 1 }) else { return }
        let sent: [Psmith_V1_DeleteProfileRequest] = fake.backend.requests("ProfilesService/DeleteProfile")
        #expect(sent.first?.id == "p-review")
        await bench.waitFor("the list still shows it") { bench.control("Code Review, Coding ‹ Shared Defaults") == nil }
        #expect(world.app.profiles.selectedID == "p-shared", "the first profile takes its place")
        await bench.waitFor("the first profile never opened") { bench.field("Name")?.stringValue == "Shared Defaults" }
    }

    // MARK: New profile

    @Test
    func aNewProfileIsCreatedWithItsParentPromptAndPlugin() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, world) = await mount(fake, tab: .model)
        defer { bench.close() }
        await bench.click("Add profile…")
        await bench.waitForLabel("New profile")
        #expect(world.navigator.settingsProfileTab == .general, "a new profile starts on General")
        #expect(!bench.isEnabled("Create Profile"), "no name yet")
        #expect(!bench.isEnabled("Favorite"), "nothing to mark until it exists")
        #expect(!bench.has("Export…"))
        #expect(!bench.has("Delete…"))
        bench.snapshot("new-profile")

        await bench.click("Cancel")
        await bench.waitForNoLabel("New profile")
        #expect(world.app.profiles.detailMode == .viewing)
        #expect(fake.creates.isEmpty)

        await bench.click("Add profile…")
        await bench.fill("Name", "Research")
        await bench.fill("Description", "Reads papers.")
        await bench.click("Coding, Reviews and refactors.")
        await bench.click("Prompt")
        await bench.waitFor("no prompt editors") { bench.editors().count == 3 }
        await bench.type("Cite every claim.", into: bench.editors()[0])
        await bench.click("Plugins")
        await bench.waitForLabel("Add a plugin")
        await bench.click("Add", after: "Clock")
        #expect(bench.isEnabled("Create Profile"))
        await bench.click("Create Profile")
        guard await bench.waitFor("the profile never reached the server", { fake.creates.count == 1 }) else { return }
        let sent = try #require(fake.creates.first)
        #expect(sent.name == "Research")
        #expect(sent.description_p == "Reads papers.")
        #expect(sent.parentProfileID == "p-coding")
        #expect(sent.systemMessage == "Cite every claim.")
        #expect(!sent.hasDefaultSettings)
        guard await bench.waitFor("the plugin never reached the server", { fake.pluginSaves.count == 1 }) else { return }
        #expect(fake.pluginSaves[0].profileID == "profile-new-5")
        #expect(fake.pluginSaves[0].plugins.map(\.pluginName) == ["clock"])
        await bench.waitForNoLabel("New profile")
        #expect(world.app.profiles.selectedID == "profile-new-5")
        #expect(bench.has("Research, Coding ‹ Shared Defaults"))
        #expect(bench.has("Inherits from Coding"))
    }

    @Test
    func aRefusedCreateSaysWhyAndKeepsTheForm() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        fake.backend.fail("ProfilesService/CreateProfile", code: "already_exists", "a profile named Coding exists")
        await bench.click("Add profile…")
        await bench.fill("Name", "Coding")
        await bench.click("Create Profile")
        await bench.waitForLabel("Couldn't create the profile")
        #expect(bench.has(containing: "a profile named Coding exists"))
        #expect(world.app.profiles.detailMode == .adding)
        #expect(bench.field("Name")?.stringValue == "Coding")
    }

    // MARK: Prompt

    @Test
    func thePromptTabSavesItsThreeTextsAndABlankOneGoesBackToInheriting() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-review", tab: .prompt)
        defer { bench.close() }
        await bench.waitFor("no prompt editors") { bench.editors().count == 3 }
        #expect(bench.has("Sent at the top of every request. Blank inherits Coding's."))
        #expect(bench.has("Put in the composer, not sent until you send it. Blank inherits Coding's."))
        bench.snapshot("prompt-inheriting")

        let prefill = "Paste the diff.\n\nSay what it is for."
        await bench.type("Review like a maintainer.", into: bench.editors()[0])
        await bench.type(prefill, into: bench.editors()[1])
        await bench.type("Ready when you are.", into: bench.editors()[2])
        await bench.waitForLabel("System message and 2 more changed", timeout: 3)
        await bench.click("Save")
        guard await bench.waitFor("the prompt never reached the server", { fake.updates.count == 1 }) else { return }
        #expect(fake.updates[0].systemMessage == "Review like a maintainer.")
        #expect(fake.updates[0].defaultUserMessage == prefill)
        #expect(fake.updates[0].welcomeMessage == "Ready when you are.")
        await bench.waitForNoLabel("Save")

        await bench.type("  \n", into: bench.editors()[0])
        await bench.waitForLabel("System message changed", timeout: 3)
        await bench.click("Save")
        guard await bench.waitFor("the blank never reached the server", { fake.updates.count == 2 }) else { return }
        #expect(!fake.updates[1].hasSystemMessage)
        #expect(fake.updates[1].clearFields_p.contains("system_message"))
        #expect(!fake.updates[1].clearFields_p.contains("welcome_message"))
    }

    @Test
    func aStandaloneProfilesPromptTabDoesNotTalkOfInheriting() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-writing", tab: .prompt)
        defer { bench.close() }
        await bench.waitFor("no prompt editors") { bench.editors().count == 3 }
        #expect(bench.has("Sent at the top of every request."))
        #expect(bench.has("Shown as the assistant's first message. Not sent to the model."))
        #expect(bench.editors()[0].string == "Write plainly.")
    }

    // MARK: Model

    @Test
    func theModelTabShowsWhatIsInheritedAndAPickSwitchesTheDriver() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-review", tab: .model, height: 1_500)
        defer { bench.close() }
        await bench.waitForLabel("Model: Inherit")
        #expect(bench.has("Above the model's and provider's, below a conversation's. Blue text is inherited from Claude Opus and Anthropic."))
        #expect(bench.has(containing: "Inherits 0.50 from Claude Opus and Anthropic"), "the provider's temperature")
        #expect(bench.has("Prompt caching"), "the inherited model runs on Anthropic")
        bench.snapshot("model-inheriting")

        await bench.click("Model: Inherit")
        await bench.waitForLabel("Inherit: Claude Opus from Shared Defaults")
        #expect(bench.has(containing: "Claude Haiku"))
        bench.snapshot("model-list-open")
        await bench.fill("Filter models", "large")
        await bench.waitFor("the model filter never applied") { !bench.has(containing: "Claude Haiku") }
        let large = try #require(bench.control(containing: "GPT Large"))
        await bench.click(large)
        await bench.waitForLabel("Model: GPT Large")
        #expect(!bench.has("Inherit: Claude Opus from Shared Defaults"), "a pick closes the list")
        await bench.waitForLabel("Default model changed", timeout: 3)
        await bench.waitForLabel("Seed")
        #expect(!bench.has("Prompt caching"), "the settings follow the picked model's provider")
        #expect(bench.has("Above the model's and provider's, below a conversation's. Blue text is inherited from GPT Large and OpenAI."))

        await bench.click("Save")
        guard await bench.waitFor("the model never reached the server", { fake.updates.count == 1 }) else { return }
        #expect(fake.updates[0].defaultSettings.defaultProviderID == "prov-openai")
        #expect(fake.updates[0].defaultSettings.defaultModelID == "gpt-large")
        await bench.waitForNoLabel("Save")

        await bench.click("Model: GPT Large")
        await bench.click("Inherit: Claude Opus from Shared Defaults")
        await bench.waitForLabel("Model: Inherit")
        await bench.click("Save")
        guard await bench.waitFor("the inherit never reached the server", { fake.updates.count == 2 }) else { return }
        #expect(!fake.updates[1].hasDefaultSettings)
        #expect(fake.updates[1].clearFields_p.contains("default_settings"))
    }

    @Test
    func aCallSettingOnTheModelTabSavesAndIncludeThinkingRidesAlong() async throws {
        var profiles = ProfilesSettingsFake.family()
        profiles[3].defaultSettings.includeThinkingInHistory = true
        let fake = try ProfilesSettingsFake(profiles: profiles)
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-writing", tab: .model, height: 1_500)
        defer { bench.close() }
        await bench.waitForLabel("Model: GPT Large")
        // Max output tokens is the first stepper on the page.
        await bench.click("Increase", index: 0)
        await bench.waitForLabel("Max output tokens changed", timeout: 3)
        await bench.click("Save")
        guard await bench.waitFor("the setting never reached the server", { fake.updates.count == 1 }) else { return }
        let sent = fake.updates[0].defaultSettings
        #expect(sent.callSettings.maxOutputTokens == 1)
        #expect(sent.defaultModelID == "gpt-large")
        #expect(sent.hasIncludeThinkingInHistory && sent.includeThinkingInHistory,
                "this page doesn't edit include-thinking, and the server replaces the whole blob")
    }

    @Test
    func theInheritedSettingsAreTheModelsOwnOverItsProviders() async throws {
        var models = ProfilesSettingsFake.models()
        models[0].defaultSettings.topP = 0.9
        models[0].defaultSettings.temperature = 0.2
        models[0].defaultSettings.maxOutputTokens = 2_048
        models[0].defaultSettings.topK = 40
        models[0].defaultSettings.stopSequences = ["END"]
        models[0].defaultSettings.thinking.effort = .high
        models[0].defaultSettings.explicitCache = true
        let fake = try ProfilesSettingsFake(models: models)
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-review", tab: .model, height: 1_500)
        defer { bench.close() }
        await bench.waitForLabel("Model: Inherit")
        #expect(bench.has(containing: "Inherits 0.20 from Claude Opus and Anthropic"), "the model's temperature wins over the provider's 0.50")
        #expect(bench.has("Inherits 0.90 from Claude Opus and Anthropic"))
        #expect(bench.has("Inherits 2,048 from Claude Opus and Anthropic"))
        #expect(bench.has(containing: "Inherits 40 from Claude Opus and Anthropic"))
        #expect(bench.has("Inherits 1 from Claude Opus and Anthropic"))
        #expect(bench.has("Inherits High from Claude Opus and Anthropic"))
        #expect(bench.has(containing: "Inherits on from Claude Opus and Anthropic"))
    }

    @Test
    func aProfileWithNoModelAnywhereSaysInheritNone() async throws {
        let fake = try ProfilesSettingsFake(profiles: [ProfilesSettingsFake.profile("p-bare", "Bare")])
        defer { fake.stop() }
        let (bench, _) = await mount(fake, tab: .model, height: 1_500)
        defer { bench.close() }
        await bench.click("Model: Inherit")
        await bench.waitForLabel("Inherit: none")
        #expect(bench.has("Above the model's and provider's, below a conversation's."))
    }

    // MARK: Plugins

    private func pluginFamily() throws -> ProfilesSettingsFake {
        try ProfilesSettingsFake(plugins: [
            "p-shared": [ProfilesSettingsFake.attached("clock", 0)],
            "p-coding": [ProfilesSettingsFake.attached("lettered_choices", 0)],
            "p-review": [ProfilesSettingsFake.attached("brave_search", 0), ProfilesSettingsFake.attached("clock", 1, disabled: true)],
        ])
    }

    @Test
    func thePluginsTabListsInheritedOnesFirstAndLeavesOutASwitchedOffOne() async throws {
        let fake = try pluginFamily()
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-review", tab: .plugins, height: 1_100)
        defer { bench.close() }
        await bench.waitForLabel("Inherited from Coding")
        #expect(!bench.has("Inherited from Shared Defaults"), "this profile switches the clock off")
        #expect(bench.has("Needs api key"), "the shared key isn't set")
        #expect(bench.has("Drag to reorder. Plugins inherited from Coding run first and change in Coding."))
        #expect(!bench.has("No plugins yet. Add one below."))
        bench.snapshot("plugins")
    }

    @Test
    func aPluginAnAncestorSwitchedOffIsNotInheritedFurtherDown() async throws {
        let fake = try ProfilesSettingsFake(plugins: [
            "p-shared": [ProfilesSettingsFake.attached("clock", 0), ProfilesSettingsFake.attached("lettered_choices", 1)],
            "p-coding": [ProfilesSettingsFake.attached("clock", 0, disabled: true)],
        ])
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-review", tab: .plugins, height: 1_100)
        defer { bench.close() }
        await bench.waitForLabel("Inherited from Shared Defaults")
        #expect(bench.all("Inherited from Shared Defaults", text: true).count == 1, "Lettered Choices comes down; the clock stops at Coding")
        #expect(!bench.has("No plugins yet. Add one below."), "an inherited plugin counts as one")
    }

    @Test
    func addingAPluginWithSettingsOpensItsPageAndSavesWithTheProfile() async throws {
        let fake = try pluginFamily()
        defer { fake.stop() }
        let (bench, world) = await mount(fake, select: "p-review", tab: .plugins, height: 1_100)
        defer { bench.close() }
        await bench.waitForLabel("Add a plugin")
        await bench.fill("Filter plugins", "inj")
        await bench.waitFor("the add filter never applied") { !bench.has(containing: "Tells the model the time.") }
        await bench.click("Add", after: "Text Injector")
        await bench.waitForLabel("Settings on Code Review. Shared settings live in the Plugins pane.")
        #expect(bench.has("Plugins changed"))
        #expect(bench.has("Saves with the profile"))
        #expect(bench.has("Snippets"))

        // One row in the list field, then back out through the breadcrumb.
        await bench.profilesClickAboveCentre("Add")
        await bench.fill("Title", "House style")
        bench.snapshot("plugin-page")
        await bench.click("Plugins")
        await bench.waitForLabel("Add a plugin")
        #expect(world.navigator.settingsProfileTab == .plugins)
        #expect(!bench.has("Saves with the profile"))

        await bench.click("Save")
        guard await bench.waitFor("the plugins never reached the server", { fake.pluginSaves.count == 1 }) else { return }
        let sent = fake.pluginSaves[0]
        #expect(sent.profileID == "p-review")
        #expect(sent.plugins.map(\.pluginName) == ["brave_search", "text_injector", "clock"])
        #expect(sent.plugins.map(\.ordinal) == [0, 1, 2])
        try #require(sent.plugins.count == 3)
        #expect(sent.plugins[2].disabled, "the switched-off clock rides along, or the save would turn it back on")
        #expect(!sent.plugins[1].disabled)
        let rows = try #require(ProfilesSettingsFake.json(sent.plugins[1].config)["snippets"] as? [[String: Any]])
        try #require(rows.count == 1)
        #expect(rows[0]["title"] as? String == "House style")
        #expect((rows[0]["id"] as? String)?.isEmpty == false, "a new row gets its id")
        #expect(fake.updates.count == 1, "the profile itself saves in the same pass")
        await bench.waitForNoLabel("Save")
    }

    @Test
    func aPluginsDefaultsAreFilledInAndItsPageLeadsToTheSharedSettings() async throws {
        let fake = try pluginFamily()
        defer { fake.stop() }
        let (bench, world) = await mount(fake, select: "p-writing", tab: .plugins, height: 1_100)
        defer { bench.close() }
        await bench.waitForLabel("No plugins yet. Add one below.")
        #expect(bench.has("Drag to reorder."))
        await bench.click("Add", after: "Lettered Choices")
        await bench.waitForLabel("Settings on Writing. Shared settings live in the Plugins pane.")
        #expect(bench.field("Keep last N")?.stringValue == "1")
        #expect(bench.value("Allow freeform") == "1")
        #expect(bench.has(containing: "Adds to the parent's instead of replacing it."))

        // The first crumb goes back to the profile's General tab.
        await bench.click("Writing", index: 1)
        await bench.waitFor("the crumb didn't leave the plugin page") { bench.field("Name")?.stringValue == "Writing" }
        #expect(world.navigator.settingsProfileTab == .general)
        await bench.click("Plugins")
        await bench.waitForLabel("4 settings")

        await bench.click("Settings")
        await bench.waitForLabel("Open in Plugins")
        await bench.click("Open in Plugins")
        #expect(world.navigator.settingsCategory == .plugins)
        #expect(world.app.profiles.selectedPluginID == "lettered_choices")

        await bench.click("Save")
        guard await bench.waitFor("the plugin never reached the server", { fake.pluginSaves.count == 1 }) else { return }
        let config = ProfilesSettingsFake.json(try #require(fake.pluginSaves[0].plugins.first).config)
        #expect(config["keep_last_n"] as? Int == 1)
        #expect(config["freeform"] as? Bool == true)
        #expect(config["instruction"] == nil, "no default, so nothing is stored")
    }

    @Test
    func removingAPluginAsksInItsRowAndDiscardBringsItBack() async throws {
        let fake = try ProfilesSettingsFake(plugins: ["p-writing": [
            ProfilesSettingsFake.attached("brave_search", 0), ProfilesSettingsFake.attached("clock", 1),
        ]], settings: ["brave_search": Data(#"{"api_key":"k"}"#.utf8)])
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-writing", tab: .plugins, height: 1_100)
        defer { bench.close() }
        await bench.waitForLabel("1 required")
        #expect(!bench.has("Needs api key"), "the shared key is set, so the row counts what the profile still owes")

        await bench.click("Remove", after: "Brave Search")
        await bench.waitForLabel("Remove Brave Search from this profile?")
        bench.snapshot("confirm-remove")
        await bench.click("Cancel")
        await bench.waitForNoLabel("Remove Brave Search from this profile?")
        #expect(!bench.has("Save"))

        await bench.click("Remove", after: "Brave Search")
        await bench.click("Remove", after: "Remove Brave Search from this profile?")
        await bench.waitForLabel("Plugins changed", timeout: 3)
        #expect(!bench.has("1 required"))
        await bench.click("Discard")
        await bench.waitForLabel("1 required")
        #expect(!bench.has("Save"))

        await bench.click("Remove", after: "Brave Search")
        await bench.click("Remove", after: "Remove Brave Search from this profile?")
        await bench.click("Save")
        guard await bench.waitFor("the removal never reached the server", { fake.pluginSaves.count == 1 }) else { return }
        #expect(fake.pluginSaves[0].plugins.map(\.pluginName) == ["clock"])
        #expect(fake.pluginSaves[0].plugins.map(\.ordinal) == [0])
    }

    // MARK: Automation

    @Test
    func automationSavesCompressionAndACloudTitler() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-writing", tab: .automation, height: 1_300)
        defer { bench.close() }
        await bench.waitForLabel("Replace")
        #expect(Bench.isSelected(bench.control("Inherit, No titles.")))
        #expect(!bench.has("Title model"))

        await bench.click("Replace")
        await bench.waitForLabel("Compression changed", timeout: 3)
        await bench.click("Model: Inherit")
        await bench.waitForLabel("Inherit: none, so no compression")
        let haiku = try #require(bench.control(containing: "Claude Haiku"))
        await bench.click(haiku)
        await bench.waitForLabel("Model: Claude Haiku")
        await bench.waitFor("no guide editors") { bench.editors().count == 2 }
        await bench.type("Keep decisions and open questions.", into: bench.editors()[0])

        await bench.click("A cloud model, Pick one below.")
        await bench.waitForLabel("Model: Choose")
        #expect(bench.has("Used for every title in this profile's conversations."))
        #expect(!Bench.isSelected(bench.control("Inherit, No titles.")), "the open list means a choice is being made")
        let large = try #require(bench.control(containing: "GPT Large"))
        await bench.click(large)
        await bench.waitForLabel("Model: GPT Large")
        #expect(Bench.isSelected(bench.control(containing: "A cloud model")))
        await bench.type("Five words at most.", into: bench.editors()[1])
        await bench.waitForLabel("Compression and 1 more changed", timeout: 3)
        bench.snapshot("automation-set")

        await bench.click("Save")
        guard await bench.waitFor("automation never reached the server", { fake.updates.count == 1 }) else { return }
        let sent = fake.updates[0]
        #expect(sent.compressionMode == .replace)
        #expect(sent.compressionProviderID == "prov-anthropic")
        #expect(sent.compressionModelID == "claude-haiku")
        #expect(sent.compressionGuide == "Keep decisions and open questions.")
        #expect(sent.titleProviderID == "prov-openai")
        #expect(sent.titleModelID == "gpt-large")
        #expect(sent.titleGuide == "Five words at most.")
        #expect(!sent.hasTitleProviderKind)
        #expect(sent.clearFields_p.contains("title_provider_kind"))
        await bench.waitForNoLabel("Save")

        await bench.click("Inherit, No titles.")
        await bench.waitForLabel("Titles changed", timeout: 3)
        #expect(!bench.has("Title model"))
        await bench.click("Append")
        await bench.click("Save")
        guard await bench.waitFor("the second save never reached the server", { fake.updates.count == 2 }) else { return }
        #expect(fake.updates[1].compressionMode == .append)
        #expect(!fake.updates[1].hasTitleModelID)
        #expect(fake.updates[1].clearFields_p.contains("title_model_id"))
        #expect(fake.updates[1].clearFields_p.contains("title_provider_id"))
    }

    @Test
    func anOnDeviceTitlerIsKeptThroughASaveAndAChildNamesItsParentsTitler() async throws {
        var profiles = ProfilesSettingsFake.family()
        profiles[1].titleProviderKind = PsmithTitleProviderKind.appleFoundation
        let fake = try ProfilesSettingsFake(profiles: profiles)
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-coding", tab: .automation, height: 1_300)
        defer { bench.close() }
        await bench.waitForLabel("Replace")
        #expect(Bench.isSelected(bench.control(containing: "On this Mac")))
        #expect(bench.has("Inherit, Shared Defaults's titler."))
        #expect(!Bench.isSelected(bench.control("Inherit, Shared Defaults's titler.")))
        await bench.waitFor("no guide editors") { bench.editors().count == 2 }
        await bench.type("Name the file touched.", into: bench.editors()[1])
        await bench.waitForLabel("Titles changed", timeout: 3)
        await bench.click("Save")
        guard await bench.waitFor("the save never reached the server", { fake.updates.count == 1 }) else { return }
        #expect(fake.updates[0].titleProviderKind == PsmithTitleProviderKind.appleFoundation)
        #expect(!fake.updates[0].hasTitleProviderID && !fake.updates[0].hasTitleModelID,
                "the on-device titler and a cloud model are exclusive on the server")
        #expect(!fake.updates[0].clearFields_p.contains("title_provider_kind"))

        await bench.click("Model: Inherit")
        await bench.waitForLabel("Inherit: Shared Defaults's")
    }

    @Test
    func aStoredCloudTitlerShowsItsModelOnTheCard() async throws {
        var profiles = ProfilesSettingsFake.family()
        profiles[3].titleProviderID = "prov-anthropic"
        profiles[3].titleModelID = "claude-haiku"
        let fake = try ProfilesSettingsFake(profiles: profiles)
        defer { fake.stop() }
        let (bench, _) = await mount(fake, select: "p-writing", tab: .automation, height: 1_300)
        defer { bench.close() }
        await bench.waitForLabel("Model: Claude Haiku")
        #expect(Bench.isSelected(bench.control(containing: "A cloud model")))
        #expect(bench.control(containing: "A cloud model").map { MacE2E.name($0).contains("Claude Haiku") } == true)
        #expect(bench.has("Title model"))
        #expect(!bench.has("Save"), "a stored titler is not a change")
    }

    // MARK: Export and import

    @Test
    func exportWritesTheFileBesideANumberWhenTheNameIsTaken() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-export-\(UUID().uuidString.prefix(6))", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let original = profileExportDirectory
        profileExportDirectory = { dir }
        defer {
            profileExportDirectory = original
            try? FileManager.default.removeItem(at: dir)
        }
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        var export = Psmith_V1_ExportProfileResponse()
        export.payload = Data("bundle-bytes".utf8)
        export.suggestedFilename = "Writing.psmithprofile"
        export.notices = ["Provider API keys.", "MCP server secrets."]
        fake.backend.stub("ProfilesService/ExportProfile", export)
        let (bench, _) = await mount(fake, select: "p-writing")
        defer { bench.close() }

        await bench.click("Export…")
        await bench.waitForLabel("Exported to Downloads as Writing.psmithprofile")
        #expect(bench.has("Not included: Provider API keys. MCP server secrets."))
        #expect(bench.has("Show in Finder"))
        let sent: [Psmith_V1_ExportProfileRequest] = fake.backend.requests("ProfilesService/ExportProfile")
        #expect(sent.first?.profileID == "p-writing")
        #expect(try Data(contentsOf: dir.appendingPathComponent("Writing.psmithprofile")) == Data("bundle-bytes".utf8))
        bench.snapshot("exported")

        await bench.click("Export…")
        await bench.waitForLabel("Exported to Downloads as Writing 2.psmithprofile")
        #expect(FileManager.default.fileExists(atPath: dir.appendingPathComponent("Writing 2.psmithprofile").path))

        // The folder goes away under it: the write fails and says so.
        try FileManager.default.removeItem(at: dir)
        await bench.click("Export…")
        await bench.waitForLabel("Couldn't save")
        #expect(bench.has(containing: "Couldn't save the export"))
    }

    nonisolated private static func importPreview() -> Psmith_V1_ImportProfileResponse {
        var out = Psmith_V1_ImportProfileResponse()
        out.profiles = [
            ProfilesSettingsFake.profile("imp-1", "Shared Defaults (2)", parentOnly: true),
            ProfilesSettingsFake.profile("imp-2", "Translator", parent: "imp-1"),
        ]
        out.renamed = ["Shared Defaults (2)"]
        var provider = Psmith_V1_ImportWarning()
        provider.kind = .providerMissing
        provider.message = "No provider for Mistral. Translator falls back to its parent's model."
        var server = Psmith_V1_ImportWarning()
        server.kind = .mcpServerMissing
        server.message = "The Glossary server isn't registered here."
        var plugin = Psmith_V1_ImportWarning()
        plugin.kind = .pluginUnknown
        plugin.message = "This server doesn't have the dice plugin."
        var renamed = Psmith_V1_ImportWarning()
        renamed.kind = .renamed
        renamed.message = "Shared Defaults was renamed."
        out.warnings = [provider, server, plugin, renamed]
        return out
    }

    private func bundleFile(_ name: String = "Translator.psmithprofile") throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-import-\(UUID().uuidString.prefix(6))", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let url = dir.appendingPathComponent(name)
        try Data("bundle-bytes".utf8).write(to: url)
        return url
    }

    // The open panel and a drop both end in `previewImport(_:into:)`; the
    // tests start there, since neither can be driven without a real panel
    // or drag session.
    @Test
    func anImportIsPreviewedThenCreatedOnConfirm() async throws {
        let before = importedFileName
        defer { importedFileName = before }
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let created = Locked(false)
        fake.backend.on("ProfilesService/ImportProfile") { (req: Psmith_V1_ImportProfileRequest) in
            if !req.dryRun {
                fake.profiles.value.append(contentsOf: Self.importPreview().profiles)
                created.value = true
            }
            return Self.importPreview()
        }
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        let url = try bundleFile()
        defer { try? FileManager.default.removeItem(at: url.deletingLastPathComponent()) }

        previewImport(url, into: world.app.profiles)
        await bench.waitForLabel("Import a profile")
        #expect(bench.has("Translator.psmithprofile"))
        #expect(bench.has("Nothing is created until you import."))
        let dry: [Psmith_V1_ImportProfileRequest] = fake.backend.requests("ProfilesService/ImportProfile")
        #expect(dry.count == 1 && dry[0].dryRun && dry[0].payload == Data("bundle-bytes".utf8))
        #expect(bench.has("You already have one with this name, so this one is renamed."))
        #expect(bench.has("Renamed"))
        #expect(bench.has("Inherits from Shared Defaults (2)"))
        #expect(bench.has("New"))
        #expect(bench.has("No provider for Mistral. Translator falls back to its parent's model."))
        #expect(bench.has("This server doesn't have the dice plugin."))
        #expect(!bench.has("Shared Defaults was renamed."), "a rename is shown on its row, not as a warning")
        bench.snapshot("import-preview")
        #expect(!created.value)

        await bench.click("Import 2 Profiles")
        guard await bench.waitFor("the import never reached the server", { created.value }) else { return }
        await bench.waitForNoLabel("Import a profile")
        #expect(world.app.profiles.selectedID == "imp-1", "the first imported profile opens")
        await bench.waitFor("the imported profile isn't shown") { bench.field("Name")?.stringValue == "Shared Defaults (2)" }
        #expect(bench.has("Translator, Shared Defaults (2)"))
    }

    @Test
    func anImportsWarningsLeadToWhereTheyAreFixedAndCancelCreatesNothing() async throws {
        let before = importedFileName
        defer { importedFileName = before }
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        var one = Self.importPreview()
        one.profiles = [one.profiles[1]]
        one.renamed = []
        fake.backend.stub("ProfilesService/ImportProfile", one)
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        let url = try bundleFile()
        defer { try? FileManager.default.removeItem(at: url.deletingLastPathComponent()) }

        previewImport(url, into: world.app.profiles)
        await bench.waitForLabel("Import 1 Profile")
        await bench.click("Add Server")
        #expect(world.navigator.settingsCategory == .servers)
        await bench.click("Add Provider")
        #expect(world.navigator.settingsCategory == .models)
        #expect(world.app.providers.detailMode == .adding)

        await bench.click("Cancel")
        await bench.waitForNoLabel("Import a profile")
        #expect(world.app.profiles.pendingImport == nil)
        #expect(fake.backend.count("ProfilesService/ImportProfile") == 1, "only the preview was asked for")
    }

    @Test
    func aFileThatCantBeReadOrImportedSaysSo() async throws {
        let before = importedFileName
        defer { importedFileName = before }
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        let missing = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-no-such-\(UUID().uuidString.prefix(6)).psmithprofile")
        previewImport(missing, into: world.app.profiles)
        #expect(world.app.profiles.error?.hasPrefix("Couldn't read that file:") == true)
        #expect(fake.backend.count("ProfilesService/ImportProfile") == 0)

        // A preview that worked, then an import the server refuses.
        fake.backend.stub("ProfilesService/ImportProfile", Self.importPreview())
        let url = try bundleFile()
        defer { try? FileManager.default.removeItem(at: url.deletingLastPathComponent()) }
        previewImport(url, into: world.app.profiles)
        await bench.waitForLabel("Import 2 Profiles")
        fake.backend.fail("ProfilesService/ImportProfile", code: "invalid_argument", "bundle version 9 is newer than this server")
        await bench.click("Import 2 Profiles")
        await bench.waitForLabel("Couldn't import")
        #expect(bench.has(containing: "bundle version 9 is newer than this server"))
        #expect(bench.has("Import 2 Profiles"), "the preview stays so it can be tried again")
        bench.snapshot("import-failed")
    }
}
