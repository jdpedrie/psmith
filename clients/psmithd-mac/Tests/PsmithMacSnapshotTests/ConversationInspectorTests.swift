import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The inspector beside the reading pane, on a fake server: what each tab
/// reads from the conversation, and what its rows and switches send.
@Suite(.serialized)
@MainActor
struct ConversationInspectorTests {
    @MainActor
    @Observable
    final class Tab {
        var tab: InspectorTab
        init(_ tab: InspectorTab) { self.tab = tab }
    }

    private struct Host: View {
        let model: ConversationViewModel
        @Bindable var tab: Tab
        var body: some View {
            ConversationInspector(model: model, tab: $tab.tab)
                .frame(width: MK.inspectorWidth)
                .background(MKWell())
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
    }

    @MainActor
    struct Scene {
        let fake: ConversationFake
        let model: ConversationViewModel
        let world: BenchWorld
        let bench: Bench
        let tab: Tab
        func close() {
            bench.close()
            fake.stop()
        }
    }

    private func mount(_ tab: InspectorTab, messages: [PsmithMessage] = ConversationInspectorTests.metered(), tree: [PsmithMessage]? = nil,
                       height: CGFloat = 1_000, warning: Int32 = 100_000,
                       prepare: (ConversationFake, ConversationViewModel, BenchWorld) -> Void = { _, _, _ in }) async throws -> Scene {
        let fake = try ConversationFake(messages: messages, tree: tree)
        var prefs = Psmith_V1_GetPreferencesResponse()
        prefs.preferences.contextWarningTokens = warning
        prefs.preferences.costWarningSharePercent = 10
        fake.backend.stub("PreferencesService/GetPreferences", prefs)
        let model = fake.model(messages: messages, tree: tree)
        let world = BenchWorld(backend: fake.backend, connectivity: .online)
        world.convos.profiles = [SnapshotFixtures.profile()]
        await world.app.preferences.load()
        prepare(fake, model, world)
        let state = Tab(tab)
        let bench = await world.mount(Host(model: model, tab: state), size: CGSize(width: MK.inspectorWidth, height: height), settle: 0.9)
        return Scene(fake: fake, model: model, world: world, bench: bench, tab: state)
    }

    private static func usage(input: Int32 = 12_480, read: Int32? = 11_731, out: Int32 = 214, cost: Double? = 0.045) -> PsmithMessageUsage {
        PsmithMessageUsage(inputTokens: input, outputTokens: out, cacheReadTokens: read, cacheWriteTokens: read == nil ? nil : 0, totalCostUsd: cost)
    }

    /// Two metered turns, both well cached.
    nonisolated static func metered() -> [PsmithMessage] {
        [ConversationFake.user("m1", "Why does the stream jump?"),
         ConversationFake.reply("m2", parent: "m1", "Because of the swap.",
                                usage: PsmithMessageUsage(inputTokens: 12_480, outputTokens: 214, cacheReadTokens: 0, cacheWriteTokens: 12_000, totalCostUsd: 0.045)),
         ConversationFake.user("m3", parent: "m2", "And the summary card?"),
         ConversationFake.reply("m4", parent: "m3", "Worse there.",
                                usage: PsmithMessageUsage(inputTokens: 13_000, outputTokens: 300, cacheReadTokens: 12_220, cacheWriteTokens: 0, totalCostUsd: 0.045))]
    }

    /// The value drawn after a row's label.
    private func after(_ label: String, in bench: Bench) -> String? {
        let labels = bench.labels()
        guard let i = labels.firstIndex(of: label), i + 1 < labels.count else { return nil }
        return labels[i + 1]
    }

    // MARK: Samples

    @Test
    func turnSamplesCountThePromptOnceAndNeverCallTheFirstReplyAMiss() {
        let messages = [
            ConversationFake.user("u", "q"),
            // No cache read on the first reply: expected, not a miss.
            ConversationFake.reply("a", parent: "u", "x", usage: Self.usage(read: 0)),
            ConversationFake.reply("b", parent: "a", "x", usage: Self.usage(read: 0)),
            ConversationFake.reply("c", parent: "b", "x", usage: Self.usage()),
            // Cached tokens reported apart from input: the prompt is their sum.
            ConversationFake.reply("d", parent: "c", "x", usage: Self.usage(input: 1_000, read: 9_000, out: 100, cost: nil)),
            // Under the size where providers cache at all.
            ConversationFake.reply("e", parent: "d", "x", usage: Self.usage(input: 2_000, read: 0)),
            // A provider that reports no cache fields.
            ConversationFake.reply("f", parent: "e", "x", usage: Self.usage(read: nil)),
            ConversationFake.reply("g", parent: "f", "no usage at all"),
            ConversationFake.reply("h", parent: "g", "x", usage: PsmithMessageUsage(outputTokens: 5)),
        ]
        let samples = TurnSample.samples(from: messages)
        #expect(samples.map(\.id) == ["a", "b", "c", "d", "e", "f"], "replies with no input count aren't samples")
        #expect(samples.map(\.index) == [1, 2, 3, 4, 5, 6])
        #expect(samples.map(\.cacheMiss) == [false, true, false, false, false, false])
        #expect(samples[0].contextTokens == 12_480 + 214)
        #expect(samples[3].contextTokens == 10_000 + 100)
        #expect(samples[3].cost == nil)
        #expect(samples[1].cost == 0.045)
    }

    // MARK: Context tab

    @Test
    func theContextTabSizesTheConversationAgainstItsWindowAndWarning() async throws {
        let s = try await mount(.context)
        defer { s.close() }
        #expect(s.bench.has("82,140 tokens"))
        #expect(s.bench.has("82,140 of 200,000 tokens"), "the bar reads as a fraction of the window")
        #expect(s.bench.has(containing: "Your warning: 100k"))
        #expect(s.bench.has("Window: 200k"))
        // The context's own running total, not a sum of what is on screen.
        #expect(after("Cost", in: s.bench) == "$0.4183")
        #expect(after("Replies", in: s.bench) == "2")
        #expect(after("Model changes", in: s.bench) == "0")
        #expect(s.bench.has("94% hit"))
        #expect(s.bench.has("Context over this run"))
        #expect(s.bench.has("Context size by reply, from 13k to 13k tokens"), "the chart reads as one sentence")
        #expect(s.bench.has("Cost per reply"))
        #expect(!s.bench.has("Orange replies missed the cache on a large prompt."))
        #expect(!s.bench.has("Branches"), "no forks, no group")
        #expect(!s.bench.has(containing: "No pricing for"))
        s.bench.snapshot("context")

        s.world.navigator.settingsCategory = .models
        await s.bench.click(try #require(s.bench.control(containing: "Your warning: 100k")))
        #expect(s.world.navigator.settingsCategory == .general, "the size is set in Settings, so the line leads there")
    }

    @Test
    func withNoWarningSetTheLineSaysSoAndWithNoContextRowCostIsSummedFromReplies() async throws {
        let s = try await mount(.context, warning: 0) { fake, model, _ in
            fake.state.value.contexts = []
            model.contexts = []
            model.activeContext = nil
        }
        defer { s.close() }
        #expect(s.bench.has(containing: "No warning set"))
        #expect(s.bench.has("$0.0900"), "two replies at $0.045")
        #expect(!s.bench.has("Contexts"), "no context rows, no list")
    }

    @Test
    func missedCachesUnpricedModelsAndForksEachGetTheirLine() async throws {
        let messages = [
            ConversationFake.user("m1", "Why does the stream jump?"),
            ConversationFake.reply("m2", parent: "m1", "Because of the swap.", usage: Self.usage(read: 0)),
            ConversationFake.user("m3", parent: "m2", "And the summary card?"),
            ConversationFake.reply("m4", parent: "m3", "Worse there.", usage: Self.usage(read: 0)),
            ConversationFake.user("m5", parent: "m4", "And on Haiku?"),
            ConversationFake.reply("m6", parent: "m5", "Same.", usage: Self.usage(read: 1_000, cost: nil), modelID: "claude-haiku-4-5"),
            ConversationFake.reply("m7", parent: "m6", "And again.", usage: Self.usage(read: 1_000, cost: nil), modelID: "unlisted-model"),
        ]
        let tree = messages + [ConversationFake.reply("m2b", parent: "m1", "A second answer.")]
        let s = try await mount(.context, messages: messages, tree: tree, height: 1_200) { _, model, _ in
            model.availableModels = [SnapshotFixtures.userModel(), SnapshotFixtures.userModel(modelID: "claude-haiku-4-5", displayName: "Claude Haiku 4.5")]
        }
        defer { s.close() }
        await s.bench.waitForLabel("Orange replies missed the cache on a large prompt.")
        #expect(s.bench.has("No pricing for Claude Haiku 4.5, unlisted-model, so the cost leaves those turns out."))
        #expect(s.bench.has("8% hit"), "the last reply's own figure")
        #expect(s.bench.has("Branches"))
        #expect(after("Message 2", in: s.bench) == "1 of 2")
        // Opus, then Haiku, then the unlisted one.
        #expect(after("Model changes", in: s.bench) == "2")
        s.bench.snapshot("context-signals")
    }

    @Test
    func compressOpensTheCardAndIsOffWithNothingToCompress() async throws {
        var s = try await mount(.context)
        await s.bench.click("Compress into a New Context…")
        #expect(s.model.showingCompactView)
        s.close()

        s = try await mount(.context, messages: [])
        #expect(!s.bench.isEnabled("Compress into a New Context…"))
        s.close()
    }

    @Test
    func aContextRowSwitchesOnAClickAndDeletesAfterAskingInTheRow() async throws {
        let s = try await mount(.context) { fake, model, _ in
            fake.state.value.contexts = [ConversationFake.context("pane-ctx-1", title: "Initial discussion", messages: 92, tokens: 151_000, cost: 1.92),
                                         ConversationFake.context(ConversationFake.contextID, messages: 36)]
            model.contexts = [SnapshotFixtures.context(id: "pane-ctx-1", conversationID: ConversationFake.conversationID, title: "Initial discussion",
                                                       messageCount: 92, lastMessageTotalTokens: 151_000, cumulativeCostUsd: 1.92),
                              SnapshotFixtures.context(id: ConversationFake.contextID, conversationID: ConversationFake.conversationID,
                                                       messageCount: 36, lastMessageTotalTokens: 82_140, cumulativeCostUsd: 0.4183)]
            model.activeContext = model.contexts[1]
            fake.backend.on("ConversationsService/DeleteContext") { (req: Psmith_V1_DeleteContextRequest) in
                fake.state.value.contexts.removeAll { $0.id == req.contextID }
                return Psmith_V1_DeleteContextResponse()
            }
            fake.backend.on("ConversationsService/ActivateContext") { (req: Psmith_V1_ActivateContextRequest) in
                var out = Psmith_V1_ActivateContextResponse()
                fake.state.value.conversation.activeContextID = req.contextID
                out.context = fake.state.value.contexts.first { $0.id == req.contextID } ?? Psmith_V1_Context()
                return out
            }
        }
        defer { s.close() }
        let old = try #require(s.bench.control(containing: "Initial discussion"))
        #expect(MacE2E.name(old).contains("92 messages · 151k · $1.92"))
        let active = try #require(s.bench.control(containing: "Context 2"))
        #expect(MacE2E.name(active).contains("active"))
        #expect(s.bench.actions(active).isEmpty, "the context you're in can't be deleted")
        s.bench.snapshot("contexts")

        // Clicking the context you're in asks for nothing.
        await s.bench.click(active)
        #expect(s.fake.backend.count("ConversationsService/ActivateContext") == 0)

        await s.bench.runAction("Delete Context…", on: old)
        await s.bench.waitForLabel("Delete Initial discussion?")
        #expect(s.bench.has("Its 92 messages are removed. The other contexts are unchanged."))
        s.bench.snapshot("context-delete-confirm")
        await s.bench.click("Cancel")
        await s.bench.waitFor("the row never came back") { s.bench.control(containing: "Initial discussion, 92 messages") != nil }
        #expect(s.fake.backend.count("ConversationsService/DeleteContext") == 0)

        // Switch to it.
        await s.bench.click(try #require(s.bench.control(containing: "Initial discussion")))
        await s.bench.waitFor("the switch never reached the server") { s.fake.backend.count("ConversationsService/ActivateContext") == 1 }
        #expect(s.fake.backend.requests("ConversationsService/ActivateContext", as: Psmith_V1_ActivateContextRequest.self).first?.contextID == "pane-ctx-1")
        await s.bench.waitFor("the model did not move") { s.model.activeContext?.id == "pane-ctx-1" }

        // Now the other one is deletable.
        let second = try #require(s.bench.control(containing: "Context 2"))
        await s.bench.runAction("Delete Context…", on: second)
        await s.bench.waitForLabel("Delete Context 2?")
        await s.bench.click("Delete Context")
        await s.bench.waitFor("the delete never reached the server") { s.fake.backend.count("ConversationsService/DeleteContext") == 1 }
        #expect(s.fake.backend.requests("ConversationsService/DeleteContext", as: Psmith_V1_DeleteContextRequest.self).first?.contextID == ConversationFake.contextID)
        await s.bench.waitFor("the deleted context is still listed") { s.bench.control(containing: "Context 2") == nil && s.model.contexts.count == 1 }
    }

    // MARK: Settings tab

    @Test
    func theSettingsTabSaysWhereEachCallSettingComesFrom() async throws {
        let s = try await mount(.settings) { fake, _, _ in
            fake.state.value.conversation.settings.callSettings.temperature = 0.7
            fake.backend.on("ProfilesService/GetProfile") { (req: Psmith_V1_GetProfileRequest) in
                var out = Psmith_V1_GetProfileResponse()
                out.profile.id = req.id
                out.profile.name = "Default"
                out.resolved = out.profile
                out.resolved.defaultSettings.callSettings.topP = 0.9
                out.resolved.defaultSettings.callSettings.maxOutputTokens = 4_096
                out.resolved.defaultSettings.callSettings.stopSequences = ["END", "STOP"]
                return out
            }
        }
        defer { s.close() }
        await s.bench.waitFor("the settings never loaded") { s.model.resolvedCallSettings != nil && !s.model.preparingSettingsView }
        func row(_ name: String) -> [String] {
            let labels = s.bench.labels()
            guard let i = labels.firstIndex(of: name) else { return [] }
            return Array(labels[(i + 1)...].prefix(2))
        }
        #expect(row("Temperature") == ["0.7", "this conversation"])
        #expect(row("Top P") == ["0.9", "inherited"])
        #expect(row("Max output") == ["4,096", "inherited"])
        #expect(row("Top K") == ["Default", "model"])
        #expect(row("Stop sequences") == ["2", "inherited"])
        #expect(s.bench.has(containing: "Set on this conversation"), "this conversation pins its model")
        s.bench.snapshot("settings")

        await s.bench.click("Edit Call Settings")
        #expect(s.world.navigator.page == .callSettings)
        await s.bench.click(try #require(s.bench.control(containing: "Set on this conversation")))
        #expect(s.world.navigator.page == .models)
    }

    @Test
    func aConversationThatFollowsItsProfileSaysWhichAndItsOwnStopsWin() async throws {
        let fake = try ConversationFake(messages: Self.metered(), pinsModel: false)
        defer { fake.stop() }
        fake.state.value.conversation.settings.callSettings.stopSequences = ["HALT"]
        let model = fake.model(messages: Self.metered())
        let world = BenchWorld(backend: fake.backend, connectivity: .online)
        world.convos.profiles = [SnapshotFixtures.profile()]
        let bench = await world.mount(Host(model: model, tab: Tab(.settings)), size: CGSize(width: MK.inspectorWidth, height: 900), settle: 0.9)
        defer { bench.close() }
        await bench.waitFor("the settings never loaded") { model.resolvedCallSettings != nil && !model.preparingSettingsView }
        await bench.waitForLabel(containing: "From Default")
        let labels = bench.labels()
        let i = try #require(labels.firstIndex(of: "Stop sequences"))
        #expect(Array(labels[(i + 1)...].prefix(2)) == ["1", "this conversation"])
    }

    @Test
    func whenTheSettingsCannotLoadTheTabSaysSoAndEditIsOff() async throws {
        let s = try await mount(.settings) { fake, _, _ in
            fake.backend.fail("ConversationsService/GetConversation", code: "unavailable", "the server is restarting")
        }
        defer { s.close() }
        await s.bench.waitForLabel(containing: "Couldn’t load the call settings")
        #expect(s.bench.has(containing: "the server is restarting"))
        #expect(!s.bench.isEnabled("Edit Call Settings"), "nothing to edit from")
        s.bench.snapshot("settings-error")
    }

    // MARK: Plugins tab

    nonisolated private static func entry(_ name: String, _ source: Psmith_V1_ResolvedPipelineSource) -> Psmith_V1_ResolvedPipelineEntry {
        var e = Psmith_V1_ResolvedPipelineEntry()
        e.pluginName = name
        e.source = source
        return e
    }

    nonisolated private static func override(_ name: String, disabled: Bool) -> Psmith_V1_ConversationPlugin {
        var p = Psmith_V1_ConversationPlugin()
        p.pluginName = name
        p.disabled = disabled
        return p
    }

    private func servePlugins(_ fake: ConversationFake) {
        var pipeline = Psmith_V1_ResolveConversationPipelineResponse()
        pipeline.entries = [Self.entry("basic_grounding", .profile), Self.entry("web_search", .conversation), Self.entry("mystery", .unspecified)]
        fake.backend.stub("ConversationsService/ResolveConversationPipeline", pipeline)
        var overrides = Psmith_V1_GetConversationPluginsResponse()
        overrides.plugins = [Self.override("web_search", disabled: false), Self.override("lettered_choices", disabled: true)]
        fake.backend.stub("ConversationsService/GetConversationPlugins", overrides)
        var types = Psmith_V1_ListPluginTypesResponse()
        types.pluginTypes = [("basic_grounding", "Basic Grounding"), ("web_search", "Web Search"), ("lettered_choices", "")].map { name, display in
            var t = Psmith_V1_PluginType()
            t.name = name
            t.displayName = display
            return t
        }
        fake.backend.stub("ProfilesService/ListPluginTypes", types)
        fake.backend.on("ConversationsService/SetConversationPlugins") { (req: Psmith_V1_SetConversationPluginsRequest) in
            var out = Psmith_V1_SetConversationPluginsResponse()
            out.plugins = req.plugins
            return out
        }
    }

    private func sets(_ fake: ConversationFake) -> [Psmith_V1_SetConversationPluginsRequest] {
        fake.backend.requests("ConversationsService/SetConversationPlugins", as: Psmith_V1_SetConversationPluginsRequest.self)
    }

    @Test
    func thePluginsTabListsWhatRunsAndWhereItCameFrom() async throws {
        let s = try await mount(.plugins) { fake, _, _ in servePlugins(fake) }
        defer { s.close() }
        await s.bench.waitForLabel("Basic Grounding")
        #expect(s.bench.has("Profile"))
        #expect(s.bench.has("This conversation"))
        #expect(s.bench.has("Unknown"), "a source this client doesn't know is shown, not hidden")
        #expect(s.bench.value("Basic Grounding") == "1")
        #expect(s.bench.value("Web Search") == "1")
        // Turned off here, so the profile's copy no longer runs: listed, switched off, by its raw name.
        #expect(s.bench.value("lettered_choices") == "0")
        #expect(s.bench.control("mystery") == nil, "nothing to switch on a row of unknown origin")
        #expect(s.bench.has("Turning one off here leaves the profile alone."))
        s.bench.snapshot("plugins")
    }

    @Test
    func switchingAProfilesPluginOffAddsADisabledOverride() async throws {
        let s = try await mount(.plugins) { fake, _, _ in servePlugins(fake) }
        defer { s.close() }
        await s.bench.waitForLabel("Basic Grounding")
        await s.bench.click("Basic Grounding")
        await s.bench.waitFor("nothing was sent") { sets(s.fake).count == 1 }
        let sent = try #require(sets(s.fake).first)
        #expect(sent.conversationID == ConversationFake.conversationID)
        #expect(sent.plugins.map(\.pluginName) == ["web_search", "lettered_choices", "basic_grounding"])
        #expect(sent.plugins.last?.disabled == true)
        #expect(s.model.conversationPluginOverrides.count == 3)
    }

    @Test
    func switchingAConversationsOwnPluginOffRemovesItsOverride() async throws {
        let s = try await mount(.plugins) { fake, _, _ in servePlugins(fake) }
        defer { s.close() }
        await s.bench.waitForLabel("Web Search")
        await s.bench.click("Web Search")
        await s.bench.waitFor("nothing was sent") { sets(s.fake).count == 1 }
        #expect(sets(s.fake).first?.plugins.map(\.pluginName) == ["lettered_choices"])
    }

    @Test
    func switchingASubtractedPluginBackOnDropsTheDisabledOverride() async throws {
        let s = try await mount(.plugins) { fake, _, _ in servePlugins(fake) }
        defer { s.close() }
        await s.bench.waitForLabel("lettered_choices")
        await s.bench.click("lettered_choices")
        await s.bench.waitFor("nothing was sent") { sets(s.fake).count == 1 }
        #expect(sets(s.fake).first?.plugins.map(\.pluginName) == ["web_search"])
    }

    @Test
    func clearConversationChangesSendsAnEmptyListAndTheButtonGoes() async throws {
        let s = try await mount(.plugins) { fake, _, _ in servePlugins(fake) }
        defer { s.close() }
        await s.bench.click("Clear Conversation Changes")
        await s.bench.waitFor("nothing was sent") { sets(s.fake).count == 1 }
        #expect(sets(s.fake).first?.plugins.isEmpty == true)
        await s.bench.waitFor("the button stayed with nothing to clear") { s.bench.control("Clear Conversation Changes") == nil }
    }

    @Test
    func withNoPluginsTheTabSaysSo() async throws {
        let s = try await mount(.plugins, height: 400)
        defer { s.close() }
        await s.bench.waitFor("the tab never settled") { !s.model.preparingSettingsView }
        #expect(s.bench.has("No plugins are running for this conversation."))
        #expect(s.bench.control("Clear Conversation Changes") == nil)
        s.bench.snapshot("plugins-empty")
    }

    @Test
    func theTabsSwitchWhatTheInspectorShows() async throws {
        let s = try await mount(.context)
        defer { s.close() }
        await s.bench.click("Plugins")
        #expect(s.tab.tab == .plugins)
        await s.bench.waitForLabel("Running for this conversation")
        await s.bench.click("Settings")
        #expect(s.tab.tab == .settings)
        await s.bench.waitForLabel("Call settings")
        await s.bench.click("Context")
        #expect(s.tab.tab == .context)
        await s.bench.waitForLabel("Context size")
    }
}
