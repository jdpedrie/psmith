import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The conversation screen's container and the pages it pushes, mounted
/// over a fake psmithd.
@MainActor
final class ConversationFakeTests: FakeServerCase {
    private func conversation(_ id: String = "c-1", title: String = "Scroll review") -> Psmith_V1_Conversation {
        .with { $0.id = id; $0.profileID = "p-1"; $0.title = title; $0.activeContextID = "ctx-1" }
    }

    private func message(_ id: String, _ role: Psmith_V1_MessageRole, _ text: String, parent: String? = nil) -> Psmith_V1_Message {
        .with {
            $0.id = id
            $0.contextID = "ctx-1"
            $0.role = role
            $0.content = text
            $0.displayContent = text
            if let parent { $0.parentID = parent }
        }
    }

    private func serveConversation() {
        let conv = conversation()
        fake.on("ConversationsService/GetConversation", .message(Psmith_V1_GetConversationResponse.with {
            $0.conversation = conv
            $0.activeContext = .with { $0.id = "ctx-1"; $0.conversationID = "c-1"; $0.messageCount = 2 }
        }))
        fake.on("ConversationsService/ListMessages", .message(Psmith_V1_ListMessagesResponse.with {
            $0.messages = [message("m1", .user, "Why does the transcript jump?"),
                           message("m2", .assistant, "The row above the fold changed height.", parent: "m1")]
        }))
        fake.on("ConversationsService/ListContexts", .message(Psmith_V1_ListContextsResponse.with {
            $0.contexts = [.with { $0.id = "ctx-1"; $0.conversationID = "c-1"; $0.messageCount = 2 }]
        }))
    }

    // MARK: Opening a conversation

    func testOpeningAConversationLoadsItsMessagesContextsAndModels() async throws {
        serveConversation()
        let conv = PsmithConversation(from: conversation())
        mountStack(.conversation(conv), app: app, convos: convos)
        await waitFor("the screen never built its model") { !self.built.isEmpty }
        let vm = built[0].0
        await waitFor("the messages never loaded") { vm.messages.count == 2 }
        XCTAssertEqual(vm.messages.map(\.content), ["Why does the transcript jump?", "The row above the fold changed height."])
        await waitForCall("ConversationsService/ListContexts")
        await waitFor("the contexts never loaded") { vm.contexts.map(\.id) == ["ctx-1"] }

        let get: Psmith_V1_GetConversationRequest = try XCTUnwrap(fake.last("ConversationsService/GetConversation"))
        XCTAssertEqual(get.id, "c-1")
        let list: Psmith_V1_ListMessagesRequest = try XCTUnwrap(fake.last("ConversationsService/ListMessages"))
        XCTAssertEqual(list.contextID, "ctx-1")
        await waitForText("row above the fold")
        XCTAssertEqual(built.count, 1, "the screen rebuilt its model while loading")
        XCTAssertEqual(fake.count("ConversationsService/CreateConversation"), 0)
    }

    func testAConversationThatFailsToLoadSaysWhy() async throws {
        fake.on("ConversationsService/GetConversation", .unavailable("psmithd is restarting"))
        let conv = PsmithConversation(from: conversation())
        mountStack(.conversation(conv), app: app, convos: convos)
        await waitFor("the screen never built its model") { !self.built.isEmpty }
        let vm = built[0].0
        await waitFor("the failure never reached the model") { vm.loadError != nil }
        XCTAssertTrue(try XCTUnwrap(vm.loadError).contains("psmithd is restarting"), vm.loadError ?? "")
        XCTAssertTrue(vm.messages.isEmpty)
    }

    func testOnScreenAConversationIsMarkedViewedAndUnmarkedWhenItLeaves() async throws {
        serveConversation()
        let conv = PsmithConversation(from: conversation())
        mountStack(.conversation(conv), app: app, convos: convos)
        await waitFor("the screen never built its model") { !self.built.isEmpty }
        XCTAssertTrue(app.streamHub.viewingConversationIDs.contains("c-1"))
        window?.rootViewController = UIViewController()
        await waitFor("leaving didn't clear the viewing mark") { !self.app.streamHub.viewingConversationIDs.contains("c-1") }
    }

    /// Coming back online reloads the conversation: whatever happened
    /// while the phone was offline shows without leaving the screen.
    func testComingBackOnlineReloadsTheConversation() async throws {
        serveConversation()
        let conv = PsmithConversation(from: conversation())
        mountStack(.conversation(conv), app: app, convos: convos)
        await waitFor("the screen never built its model") { !self.built.isEmpty }
        let vm = built[0].0
        await waitFor("the messages never loaded") { vm.messages.count == 2 }

        fake.setHealthy(false)
        app.connectivity.probeNow()
        await waitFor("the monitor never noticed the server was gone") { self.app.connectivity.state == .offline }
        let before = fake.count("ConversationsService/GetConversation")
        fake.on("ConversationsService/ListMessages", .message(Psmith_V1_ListMessagesResponse.with {
            $0.messages = [message("m1", .user, "Why does the transcript jump?"),
                           message("m2", .assistant, "The row above the fold changed height.", parent: "m1"),
                           message("m3", .user, "Sent from the laptop meanwhile.", parent: "m2")]
        }))
        fake.setHealthy(true)
        app.connectivity.probeNow()
        await waitFor("the monitor never came back") { self.app.connectivity.state == .online }
        await waitFor("the conversation wasn't reloaded on reconnect") {
            self.fake.count("ConversationsService/GetConversation") > before
        }
        await waitFor("the message sent elsewhere never showed") { vm.messages.count == 3 }
        XCTAssertEqual(built.count, 1, "reconnecting rebuilt the screen's model")
    }

    private func transcriptScrollView() -> UIScrollView? {
        guard let window else { return nil }
        var best: UIScrollView?
        func walk(_ v: UIView) {
            if let s = v as? UIScrollView, !(s is UITextView), s.bounds.height > 300,
               s.contentSize.height > (best?.contentSize.height ?? 0) { best = s }
            v.subviews.forEach(walk)
        }
        walk(window)
        return best
    }

    /// A tap on the status bar jumps to the start of the context, and the
    /// pill brings the newest message back.
    func testJumpingToTheStartOfTheContextAndBackToTheLatest() async throws {
        let conv = conversation()
        fake.on("ConversationsService/GetConversation", .message(Psmith_V1_GetConversationResponse.with {
            $0.conversation = conv
            $0.activeContext = .with { $0.id = "ctx-1"; $0.conversationID = "c-1"; $0.messageCount = 60 }
        }))
        var chain: [Psmith_V1_Message] = []
        for i in 0..<60 {
            chain.append(message("m\(i)", i % 2 == 0 ? .user : .assistant,
                                 "Turn \(i). " + String(repeating: "The eager stack lays out every row. ", count: 4),
                                 parent: i == 0 ? nil : "m\(i - 1)"))
        }
        let all = chain
        fake.on("ConversationsService/ListMessages", .message(Psmith_V1_ListMessagesResponse.with { $0.messages = all }))
        mountStack(.conversation(PsmithConversation(from: conv)), app: app, convos: convos)
        await waitFor("the screen never built its model") { !self.built.isEmpty }
        let vm = built[0].0
        await waitFor("the messages never loaded") { vm.messages.count == 60 }
        await waitFor("the transcript never laid out") { (self.transcriptScrollView()?.contentSize.height ?? 0) > 2_000 }
        await spin(0.8)
        let scroll = try XCTUnwrap(transcriptScrollView())
        let rest = scroll.contentOffset.y
        XCTAssertLessThan(abs(rest), 100, "a conversation opens on its newest message (inverted, that is offset zero)")

        NotificationCenter.default.post(name: .psmithScrollToContextStart, object: "another-conversation")
        await spin(0.5)
        XCTAssertEqual(scroll.contentOffset.y, rest, accuracy: 2, "another conversation's jump moved this one")

        NotificationCenter.default.post(name: .psmithScrollToContextStart, object: "c-1")
        await waitFor("the transcript never jumped to its start") { scroll.contentOffset.y > scroll.contentSize.height / 2 }
        await waitForElement("Latest messages")
        await press("Latest messages")
        await waitFor("the pill didn't return to the newest message") { abs(scroll.contentOffset.y) < 100 }
    }

    // MARK: A new conversation

    func testANewConversationStartsOnTheDefaultProfileAndCreatesNothing() async throws {
        fake.on("ProfilesService/ListProfiles", .message(Psmith_V1_ListProfilesResponse.with {
            $0.profiles = [.with { $0.id = "p-other"; $0.name = "Other" },
                           .with { $0.id = "p-default"; $0.name = "Chief"; $0.isDefault = true }]
        }))
        await app.profiles.load()
        await convos.refresh()
        mountStack(.newConversation(UUID()), app: app, convos: convos)
        await waitFor("the draft never built its model") { !self.built.isEmpty }
        let vm = built[0].0
        XCTAssertTrue(vm.isDraft)
        await waitFor("the default profile wasn't chosen") { vm.draftProfile?.id == "p-default" }
        XCTAssertEqual(fake.count("ConversationsService/CreateConversation"), 0,
                       "nothing exists on the server until the first message is sent")
        XCTAssertEqual(fake.count("ConversationsService/GetConversation"), 0)
    }

    func testANewConversationWithNoDefaultProfileAsksWhichOne() async throws {
        fake.on("ProfilesService/ListProfiles", .message(Psmith_V1_ListProfilesResponse.with {
            $0.profiles = [.with { $0.id = "p-a"; $0.name = "Alpha" }, .with { $0.id = "p-t"; $0.name = "Template"; $0.isDefault = true; $0.parentOnly = true }]
        }))
        await app.profiles.load()
        await convos.refresh()
        mountStack(.newConversation(UUID()), app: app, convos: convos)
        await waitFor("the draft never built its model") { !self.built.isEmpty }
        let vm = built[0].0
        await spin(0.5)
        XCTAssertNil(vm.draftProfile, "a parent-only default must not start a chat")
        XCTAssertTrue(vm.isDraft)
    }

    // MARK: Plugin panel

    private func choice(_ items: [(String, String)]) -> Psmith_V1_UIFragment {
        let json = try! JSONSerialization.data(withJSONObject: ["items": items.map { ["label": $0.0, "action": $0.1] }])
        return .with { $0.component = "choice_list"; $0.props = json; $0.key = "choices" }
    }

    private func text(_ s: String) -> Psmith_V1_UIFragment {
        let json = try! JSONSerialization.data(withJSONObject: ["text": s])
        return .with { $0.component = "text"; $0.props = json; $0.key = "t-\(s.count)" }
    }

    func testPluginPanelLoadsItsFragmentsAndComposeGoesToTheComposer() async throws {
        fake.on("ConversationsService/GetPluginPanel", .message(Psmith_V1_GetPluginPanelResponse.with {
            $0.fragments = [text("Three notes saved."), choice([("Summarise", "compose:Summarise my notes")])]
        }))
        var composed: [String] = []
        page {
            PluginPanelPage(pluginName: "notes", panel: PsmithPluginPanel(title: "Notes", subtitle: "What I remember"),
                            conversationID: "c-1", client: app.client) { composed.append($0) }
        }
        await waitForLabel("Three notes saved.")
        await waitForLabel("What I remember")
        let req: Psmith_V1_GetPluginPanelRequest = try XCTUnwrap(fake.last("ConversationsService/GetPluginPanel"))
        XCTAssertEqual(req.conversationID, "c-1")
        XCTAssertEqual(req.pluginName, "notes")

        await press("Summarise")
        XCTAssertEqual(composed, ["Summarise my notes"])
        XCTAssertEqual(fake.count("ConversationsService/InvokePluginAction"), 0)
    }

    func testAPluginActionRerendersThePanelAndAFailureShowsItsError() async throws {
        fake.on("ConversationsService/GetPluginPanel", .message(Psmith_V1_GetPluginPanelResponse.with {
            $0.fragments = [choice([("Forget all", "plugin:forget?scope=all&confirm=yes")])]
        }))
        fake.on("ConversationsService/InvokePluginAction", .message(Psmith_V1_InvokePluginActionResponse.with {
            $0.fragments = [text("Nothing saved."), choice([("Forget all", "plugin:forget?scope=all")])]
        }))
        page {
            PluginPanelPage(pluginName: "notes", panel: PsmithPluginPanel(title: "Notes"), conversationID: "c-1",
                            client: app.client) { _ in XCTFail("a plugin action must not compose") }
        }
        await press("Forget all")
        await waitForLabel("Nothing saved.")
        let req: Psmith_V1_InvokePluginActionRequest = try XCTUnwrap(fake.last("ConversationsService/InvokePluginAction"))
        XCTAssertEqual(req.conversationID, "c-1")
        XCTAssertEqual(req.pluginName, "notes")
        XCTAssertEqual(req.action, "forget")
        XCTAssertEqual(req.params, ["scope": "all", "confirm": "yes"])

        fake.on("ConversationsService/InvokePluginAction", .failure(code: "failed_precondition", message: "notes are read only"))
        await press("Forget all")
        await waitForLabel("notes are read only")
        await waitForLabel("Nothing saved.")
    }

    func testAnEmptyPluginPanelAndOneThatFailsToLoad() async throws {
        page {
            PluginPanelPage(pluginName: "notes", panel: PsmithPluginPanel(title: "Notes"), conversationID: "c-1",
                            client: app.client) { _ in }
        }
        await waitForLabel("Nothing here yet.")

        fake.on("ConversationsService/GetPluginPanel", .unavailable("the plugin crashed"))
        page {
            PluginPanelPage(pluginName: "notes", panel: PsmithPluginPanel(title: "Notes"), conversationID: "c-1",
                            client: app.client) { _ in }
        }
        await waitForLabel("the plugin crashed")
    }

    // MARK: Info › the conversation's model in Settings

    func testModelSettingsFromInfoFindsTheStoredModel() async throws {
        fake.on("ModelProvidersService/ListUserModelProviders", .message(Psmith_V1_ListUserModelProvidersResponse.with {
            $0.providers = [.with { $0.id = "prov-1"; $0.label = "Anthropic"; $0.type = "anthropic" }]
        }))
        fake.on("ModelProvidersService/ListUserModels", .message(Psmith_V1_ListUserModelsResponse.with {
            $0.models = [.with { $0.userModelProviderID = "prov-1"; $0.modelID = "opus"; $0.displayName = "Claude Opus" }]
        }))
        page { ConversationModelSettingsScreen(providerID: "prov-1", modelID: "opus") }
        await waitFor("the model page never showed") { self.field(holding: "Claude Opus") != nil }
        let req: Psmith_V1_ListUserModelsRequest = try XCTUnwrap(fake.last("ModelProvidersService/ListUserModels"))
        XCTAssertEqual(req.userModelProviderID, "prov-1")
    }

    func testModelSettingsFromInfoSaysWhatIsMissing() async throws {
        page { ConversationModelSettingsScreen(providerID: "prov-gone", modelID: "opus") }
        await waitForLabel("This model’s provider is no longer set up.")

        fake.on("ModelProvidersService/ListUserModelProviders", .message(Psmith_V1_ListUserModelProvidersResponse.with {
            $0.providers = [.with { $0.id = "prov-1"; $0.label = "Anthropic"; $0.type = "anthropic" }]
        }))
        page { ConversationModelSettingsScreen(providerID: "prov-1", modelID: "retired") }
        await waitForLabel("This model is no longer turned on.")
    }

    // MARK: Info › plugins

    private func pluginsModel() -> ConversationViewModel {
        let vm = SnapshotStubs.makeConversationViewModel(conversation: PagesBoard.conversation, client: app.client,
                                                         messages: PagesBoard.path, contexts: PagesBoard.contexts,
                                                         availableModels: PagesBoard.models)
        vm.resolvedPluginPipeline = [
            PsmithResolvedPipelineEntry(pluginName: "memory", ordinal: 0, config: Data(), source: .profile),
            PsmithResolvedPipelineEntry(pluginName: "brave_search", ordinal: 1, config: Data(#"{"count":5}"#.utf8), source: .conversation),
        ]
        vm.conversationPluginOverrides = [
            PsmithConversationPlugin(pluginName: "brave_search", ordinal: 0, config: Data(#"{"count":5}"#.utf8), disabled: false),
            PsmithConversationPlugin(pluginName: "lettered_choices", ordinal: 1, config: Data(), disabled: true),
        ]
        vm.registeredPluginTypes = [PagesBoard.pluginType("memory", "Memory"), PagesBoard.pluginType("brave_search", "Brave search"),
                                    PagesBoard.pluginType("lettered_choices", "Lettered choices")]
        return vm
    }

    func testStagingListsThePipelineThenWhatIsSwitchedOffHere() {
        let vm = pluginsModel()
        let staging = PluginStaging()
        let rows = staging.rows(vm)
        XCTAssertEqual(rows.map(\.name), ["memory", "brave_search", "lettered_choices"])
        XCTAssertEqual(rows.map(\.disabled), [false, false, true])
        XCTAssertNil(rows[2].source, "a plugin switched off here isn't in the pipeline any more")
        XCTAssertEqual(vm.resolvedPipelineNames, ["memory", "brave_search"])
    }

    func testStagingKeepsOnlySwitchesThatDifferFromTheStoredState() {
        let vm = pluginsModel()
        let staging = PluginStaging()
        let rows = staging.rows(vm)
        staging.set(rows[0], on: false)
        XCTAssertEqual(staging.staged, ["memory": true])
        XCTAssertEqual(staging.pending(vm), ["memory"])
        staging.set(rows[0], on: true)
        XCTAssertEqual(staging.staged, [:], "switching back is not a change")

        staging.set(rows[2], on: true)
        staging.set(rows[1], on: false)
        XCTAssertEqual(staging.pending(vm), ["brave_search", "lettered_choices"])
        staging.revert()
        XCTAssertTrue(staging.pending(vm).isEmpty)
    }

    /// Without the overrides loaded, a write would replace the stored
    /// ones with whatever this screen happens to hold.
    func testStagedSwitchesAreNotSentBeforeTheOverridesLoad() async {
        let vm = pluginsModel()
        let staging = PluginStaging()
        staging.set(staging.rows(vm)[0], on: false)
        await staging.save(vm)
        XCTAssertEqual(fake.count("ConversationsService/SetConversationPlugins"), 0)
        XCTAssertNotNil(vm.settingsError)
        XCTAssertEqual(staging.staged, [:])
        XCTAssertFalse(staging.saving)
    }

    /// Switching an inherited plugin off writes a subtracting row;
    /// switching one back on drops its row. The rest ride along.
    func testSavingStagedSwitchesWritesTheOverrides() async throws {
        fake.on("ConversationsService/GetConversation", .message(Psmith_V1_GetConversationResponse.with {
            $0.conversation = .with { $0.id = "c-scroll"; $0.profileID = "p-1"; $0.activeContextID = "ctx-c-scroll" }
        }))
        fake.on("ConversationsService/GetConversationPlugins", .message(Psmith_V1_GetConversationPluginsResponse.with {
            $0.plugins = [.with { $0.pluginName = "brave_search"; $0.config = Data(#"{"count":5}"#.utf8) },
                          .with { $0.pluginName = "lettered_choices"; $0.ordinal = 1; $0.disabled = true }]
        }))
        fake.on("ConversationsService/ResolveConversationPipeline", .message(Psmith_V1_ResolveConversationPipelineResponse.with {
            $0.entries = [.with { $0.pluginName = "memory"; $0.source = .profile },
                          .with { $0.pluginName = "brave_search"; $0.ordinal = 1; $0.source = .conversation }]
        }))
        let vm = pluginsModel()
        await vm.prepareSettingsView()
        XCTAssertTrue(vm.pluginOverridesLoaded)
        let staging = PluginStaging()
        let rows = staging.rows(vm)
        XCTAssertEqual(rows.map(\.name), ["memory", "brave_search", "lettered_choices"])
        staging.set(rows[0], on: false)
        staging.set(rows[2], on: true)

        await staging.save(vm)

        XCTAssertEqual(fake.count("ConversationsService/SetConversationPlugins"), 2, "one write per staged switch")
        let last: Psmith_V1_SetConversationPluginsRequest = try XCTUnwrap(fake.last("ConversationsService/SetConversationPlugins"))
        XCTAssertEqual(last.conversationID, "c-scroll")
        XCTAssertEqual(last.plugins.map(\.pluginName), ["brave_search", "memory"])
        XCTAssertEqual(last.plugins.map(\.disabled), [false, true])
        XCTAssertEqual(String(data: last.plugins[0].config, encoding: .utf8), #"{"count":5}"#, "the untouched override keeps its settings")
        XCTAssertEqual(staging.staged, [:])
        XCTAssertNil(vm.settingsError)
    }

    func testClearingRemovingAndAddingAnOverride() async throws {
        fake.on("ConversationsService/GetConversation", .message(Psmith_V1_GetConversationResponse.with {
            $0.conversation = .with { $0.id = "c-scroll"; $0.profileID = "p-1"; $0.activeContextID = "ctx-c-scroll" }
        }))
        fake.on("ConversationsService/GetConversationPlugins", .message(Psmith_V1_GetConversationPluginsResponse.with {
            $0.plugins = [.with { $0.pluginName = "brave_search"; $0.config = Data(#"{"count":5}"#.utf8) }]
        }))
        let vm = pluginsModel()
        await vm.prepareSettingsView()
        vm.registeredPluginTypes = [PagesBoard.pluginType("memory", "Memory"), PagesBoard.pluginType("brave_search", "Brave search")]
        vm.resolvedPluginPipeline = [PsmithResolvedPipelineEntry(pluginName: "brave_search", ordinal: 0, config: Data(), source: .conversation)]
        let staging = PluginStaging()
        mount(PushedHost { ScrollView { InfoPluginsTab(model: vm, staging: staging) } }, app: app, convos: convos)
        await waitForLabel("This conversation")
        await waitForLabel("Add Plugin Override")
        await press(containing: "Clear All Conversation Overrides")
        await waitForLabel("Clear all conversation overrides?")
        XCTAssertEqual(fake.count("ConversationsService/SetConversationPlugins"), 0)
        await press("Cancel")
        await press(containing: "Clear All Conversation Overrides")
        await press("Clear")
        await waitForCall("ConversationsService/SetConversationPlugins")
        let cleared: Psmith_V1_SetConversationPluginsRequest = try XCTUnwrap(fake.last("ConversationsService/SetConversationPlugins"))
        XCTAssertTrue(cleared.plugins.isEmpty)
        await waitFor("the overrides stayed on the model") { vm.conversationPluginOverrides.isEmpty }

        await vm.upsertConversationPluginOverride(pluginName: "memory", config: Data(#"{"depth":3}"#.utf8))
        let added: Psmith_V1_SetConversationPluginsRequest = try XCTUnwrap(fake.last("ConversationsService/SetConversationPlugins"))
        XCTAssertEqual(added.plugins.map(\.pluginName), ["memory"])
        XCTAssertEqual(String(data: added.plugins[0].config, encoding: .utf8), #"{"depth":3}"#)
        await vm.removeConversationOverride(pluginName: "memory")
        let removed: Psmith_V1_SetConversationPluginsRequest = try XCTUnwrap(fake.last("ConversationsService/SetConversationPlugins"))
        XCTAssertTrue(removed.plugins.isEmpty)
    }

    func testPluginOverrideEditorHandsBackTheEditedDraft() async throws {
        let vm = pluginsModel()
        vm.registeredPluginTypes = [SettingsBoard.brave]
        var saved: [PluginOverrideDraft] = []
        let draft = PluginOverrideDraft(pluginName: "brave_search", config: ["count": 5], isNew: true)
        mount(PushedHost { PluginOverrideEditor(initial: draft, model: vm) { saved.append($0) } }, app: app, convos: convos)
        await waitForLabel("Gives the model a web_search tool")
        XCTAssertFalse(textFields().isEmpty, "no editor for the per-profile fields")
        await press("Add")
        XCTAssertEqual(saved.map(\.pluginName), ["brave_search"])
        XCTAssertEqual(saved.first?.config["count"] as? Int, 5)
        XCTAssertEqual(saved.first, draft, "the editor hands back the same draft, edited")

        mount(PushedHost { PluginOverrideEditor(initial: PluginOverrideDraft(pluginName: "memory", config: [:], isNew: false), model: vm) { _ in } },
              app: app, convos: convos)
        await waitForLabel("Plugin descriptor not loaded")
        await waitForElement("Save")
        vm.registeredPluginTypes = [SettingsBoard.memory]
        mount(PushedHost { PluginOverrideEditor(initial: PluginOverrideDraft(pluginName: "memory", config: [:], isNew: false), model: vm) { _ in } },
              app: app, convos: convos)
        await waitForLabel("This plugin has no per-profile fields.")
    }
}
