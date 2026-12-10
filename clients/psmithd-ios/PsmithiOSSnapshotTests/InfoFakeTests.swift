import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// A conversation's Info page over a fake psmithd: the contexts, the
/// conversation's own actions, the settings readout and the plugin
/// switches, each checked by the request it sends.
@MainActor
final class InfoFakeTests: FakeServerCase {
    private var popped = 0

    private func model() -> ConversationViewModel {
        let vm = SnapshotStubs.makeConversationViewModel(
            conversation: PagesBoard.conversation, client: app.client, messages: PagesBoard.path,
            contexts: PagesBoard.contexts, availableModels: PagesBoard.models, providerLabels: PagesBoard.labels,
            providerTypes: PagesBoard.types, selectedProviderID: PagesBoard.anthropic, selectedModelID: "claude-opus-4-7",
            tokenCount: 82_140, contextWindow: 200_000,
            conversationCallSettingsDraft: PsmithCallSettings(temperature: 0.7),
            settingsResolvedProfile: PagesBoard.demo)
        vm.activeContext = PagesBoard.contexts[0]
        vm.treeMessages = PagesBoard.tree
        return vm
    }

    private func serve(pinned: Bool = false, archived: Bool = false) {
        let conv = Psmith_V1_Conversation.with {
            $0.id = "c-scroll"; $0.profileID = PagesBoard.demo.id; $0.title = "Scroll architecture review"
            $0.activeContextID = "ctx-c-scroll"
            if pinned { $0.pinnedAt = .at(Date()) }
            if archived { $0.archivedAt = .at(Date()) }
        }
        fake.on("ConversationsService/GetConversation", .message(Psmith_V1_GetConversationResponse.with { $0.conversation = conv }))
        fake.on("ConversationsService/ListConversations") { body in
            let req = (try? Psmith_V1_ListConversationsRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_ListConversationsResponse.with { $0.conversations = req.archived == archived ? [conv] : [] })
        }
        fake.on("ConversationsService/ListContexts", .message(Psmith_V1_ListContextsResponse.with {
            $0.contexts = [
                .with { $0.id = "ctx-c-scroll"; $0.conversationID = "c-scroll"; $0.messageCount = 36; $0.createdAt = .at(Date()) },
                .with { $0.id = "ctx-c-scroll-1"; $0.conversationID = "c-scroll"; $0.messageCount = 92; $0.createdAt = .at(Date().addingTimeInterval(-86_400)) },
            ]
        }))
    }

    @discardableResult
    private func info(_ vm: ConversationViewModel, tab: ConversationInfoScreen.Tab = .context, autoload: Bool = true,
                      onCompress: @escaping () -> Void = {}) -> UIWindow {
        mount(PushedHost { ConversationInfoScreen(model: vm, tab: tab, autoload: autoload, onCompress: onCompress) }
            .environment(\.ikPopToRoot) { [weak self] in self?.popped += 1 },
              app: app, convos: convos)
    }

    // MARK: Loading

    func testInfoLoadsTheContextsAndTheLiveSettings() async throws {
        serve()
        let vm = model()
        vm.contexts = []
        info(vm)
        await waitForCall("ConversationsService/ListContexts")
        await waitFor("the contexts never reached the model") { vm.contexts.count == 2 }
        await waitForCall("ConversationsService/GetConversationPlugins")
        let asked: Psmith_V1_ListContextsRequest = try XCTUnwrap(fake.last("ConversationsService/ListContexts"))
        XCTAssertEqual(asked.conversationID, "c-scroll")
        await waitFor("the overrides never loaded") { vm.pluginOverridesLoaded }
        await waitForLabel("Context 2 · current")
        await waitForLabel("92 messages")
    }

    func testInfoShowsWhyTheSettingsCouldNotLoadAndDismissesIt() async throws {
        let vm = model()
        info(vm, autoload: false)
        await waitForLabel("Context 2 · current")
        vm.settingsError = "This conversation's plugin overrides didn't load."
        await waitForLabel("This conversation's plugin overrides didn't load.")
        await press("Dismiss")
        await waitFor("the banner stayed") { vm.settingsError == nil }
    }

    // MARK: Context tab

    func testTheGaugeAndThisContextReadOutTheConversation() async throws {
        let vm = model()
        info(vm, autoload: false)
        await waitForLabel("82,140")
        await waitForLabel("of 200,000 tokens")
        await waitForLabel("41%")
        await waitForLabel("91%")
        await waitForLabel("3 at message 14")
        await waitForLabel("$0.42 here")
    }

    func testCompressHandsTheAskBackToTheConversation() async throws {
        var asked = 0
        let vm = model()
        info(vm, autoload: false) { asked += 1 }
        await press(containing: "Compress into a New Context")
        XCTAssertEqual(asked, 1)
    }

    func testTappingAPastContextActivatesIt() async throws {
        serve()
        fake.on("ConversationsService/ActivateContext", .message(Psmith_V1_ActivateContextResponse.with {
            $0.context = .with { $0.id = "ctx-c-scroll-1"; $0.conversationID = "c-scroll"; $0.messageCount = 92 }
        }))
        // After the switch the conversation is read again, and reports the
        // context that is now active.
        fake.on("ConversationsService/GetConversation", .message(Psmith_V1_GetConversationResponse.with {
            $0.conversation = .with { $0.id = "c-scroll"; $0.profileID = PagesBoard.demo.id; $0.activeContextID = "ctx-c-scroll-1" }
            $0.activeContext = .with { $0.id = "ctx-c-scroll-1"; $0.conversationID = "c-scroll"; $0.messageCount = 92 }
        }))
        let vm = model()
        info(vm, autoload: false)
        await press(containing: "92 messages")
        await waitForCall("ConversationsService/ActivateContext")
        let req: Psmith_V1_ActivateContextRequest = try XCTUnwrap(fake.last("ConversationsService/ActivateContext"))
        XCTAssertEqual(req.contextID, "ctx-c-scroll-1")
        await waitFor("the model never switched context") { vm.activeContext?.id == "ctx-c-scroll-1" }
    }

    func testDeletingAPastContextAsksThenDeletesThatContext() async throws {
        serve()
        let vm = model()
        mount(PushedHost { ScrollView { InfoContextTab(model: vm, confirmingContextDelete: "ctx-c-scroll-1") } },
              app: app, convos: convos)
        await waitForLabel("Delete context 1?")
        await waitForLabel("Its 92 messages are deleted for good.")
        XCTAssertEqual(fake.count("ConversationsService/DeleteContext"), 0)
        await press("Cancel")
        await waitFor("Cancel left the card up") { !self.hasText("Delete context 1?") }
        XCTAssertEqual(fake.count("ConversationsService/DeleteContext"), 0)
    }

    func testConfirmingAContextDeleteSendsItsID() async throws {
        serve()
        let vm = model()
        mount(PushedHost { ScrollView { InfoContextTab(model: vm, confirmingContextDelete: "ctx-c-scroll-1") } },
              app: app, convos: convos)
        await press("Delete")
        await waitForCall("ConversationsService/DeleteContext")
        let req: Psmith_V1_DeleteContextRequest = try XCTUnwrap(fake.last("ConversationsService/DeleteContext"))
        XCTAssertEqual(req.contextID, "ctx-c-scroll-1")
    }

    func testTheContextRowsDeleteActionOnlyWorksOnAPastContext() async throws {
        let vm = model()
        info(vm, autoload: false)
        await waitForLabel("Context 2 · current")
        func row(_ part: String) -> NSObject? {
            elements().last { $0.isAccessibilityElement && ($0.accessibilityLabel ?? "").contains(part) }
        }
        let current = try XCTUnwrap(row("Context 2 · current"))
        _ = current.accessibilityCustomActions?.first { $0.name == "Delete" }.map { $0.actionHandler?($0) }
        await spin(0.3)
        XCTAssertFalse(hasText("Delete context 2?"), "the current context offered to delete itself")

        let past = try XCTUnwrap(row("92 messages"))
        let delete = try XCTUnwrap(past.accessibilityCustomActions?.first { $0.name == "Delete" }, "no Delete action on a past context")
        _ = delete.actionHandler?(delete)
        await waitForLabel("Delete context 1?")
    }

    // MARK: Conversation actions

    func testPinAndUnpin() async throws {
        serve()
        await convos.refresh()
        let vm = model()
        info(vm, autoload: false)
        await press("Pin")
        await waitForCall("ConversationsService/PinConversation")
        let pin: Psmith_V1_PinConversationRequest = try XCTUnwrap(fake.last("ConversationsService/PinConversation"))
        XCTAssertEqual(pin.id, "c-scroll")
        XCTAssertEqual(popped, 0, "pinning doesn't leave the conversation")

        serve(pinned: true)
        await convos.refresh()
        await waitForElement("Unpin")
        await press("Unpin")
        await waitForCall("ConversationsService/UnpinConversation")
    }

    func testArchiveLeavesTheConversation() async throws {
        serve()
        await convos.refresh()
        let vm = model()
        info(vm, autoload: false)
        await press("Archive")
        await waitForCall("ConversationsService/ArchiveConversation")
        let req: Psmith_V1_ArchiveConversationRequest = try XCTUnwrap(fake.last("ConversationsService/ArchiveConversation"))
        XCTAssertEqual(req.id, "c-scroll")
        XCTAssertEqual(popped, 1, "archiving leaves the conversation, not just the page")
    }

    func testAnArchivedConversationOffersUnarchiveInstead() async throws {
        serve(archived: true)
        await convos.loadArchived()
        let vm = model()
        info(vm, autoload: false)
        await waitForElement("Unarchive")
        XCTAssertFalse(has("Pin"), "an archived conversation can't be pinned")
        XCTAssertFalse(has("Archive"))
        await press("Unarchive")
        await waitForCall("ConversationsService/UnarchiveConversation")
        XCTAssertEqual(popped, 0)
    }

    func testDeleteAsksThenDeletesAndLeaves() async throws {
        serve()
        await convos.refresh()
        let vm = model()
        info(vm, autoload: false)
        await press("Delete Conversation")
        await waitForLabel("Delete this conversation?")
        XCTAssertEqual(fake.count("ConversationsService/DeleteConversation"), 0)
        await press("Cancel")
        await waitForElement("Delete Conversation")
        await press("Delete Conversation")
        await press("Delete")
        await waitForCall("ConversationsService/DeleteConversation")
        let req: Psmith_V1_DeleteConversationRequest = try XCTUnwrap(fake.last("ConversationsService/DeleteConversation"))
        XCTAssertEqual(req.id, "c-scroll")
        XCTAssertEqual(popped, 1)
    }

    // MARK: New context

    func testANewContextCarriesItsOpeningMessageAndMode() async throws {
        fake.on("ConversationsService/CreateContextManual", .message(Psmith_V1_CreateContextManualResponse.with {
            $0.context = .with { $0.id = "ctx-new"; $0.conversationID = "c-scroll" }
        }))
        var created = 0
        let vm = model()
        mount(PushedHost { NewContextScreen(model: vm) { created += 1 } }, app: app, convos: convos)
        await waitForLabel("The new context starts fresh, with no prior context message.")
        await press("Append")
        await waitForLabel("The new context keeps this conversation’s prior context message as it is.")
        await typeText("  Pick up from the scroll fix.\n", into: try XCTUnwrap(textViews().first, "no message box"))
        await press("Create Context")
        await waitForCall("ConversationsService/CreateContextManual")
        let req: Psmith_V1_CreateContextManualRequest = try XCTUnwrap(fake.last("ConversationsService/CreateContextManual"))
        XCTAssertEqual(req.conversationID, "c-scroll")
        XCTAssertEqual(req.initialUserMessage, "Pick up from the scroll fix.")
        XCTAssertEqual(req.mode, .append)
        await waitFor("the page never handed back") { created == 1 }
    }

    // MARK: Settings tab

    /// Each call setting shows the nearest layer that sets it, and says
    /// which layer that is.
    func testSettingsTabReadsEachValueFromTheLayerThatSetsIt() async throws {
        let vm = model()
        vm.providerDefaultSettings = [PagesBoard.anthropic: PsmithCallSettings(topK: 40)]
        info(vm, tab: .settings, autoload: false)
        await waitForLabel("Profile default")
        await waitForLabel("Stop sequences")
        let all = labels()
        // A row reads as its title, then its value, then where the value comes from.
        func row(_ title: String) -> String {
            guard let i = all.firstIndex(of: title) else { return "" }
            return all[i..<min(i + 3, all.count)].joined(separator: " | ")
        }
        XCTAssertTrue(row("Temperature").contains("0.70"), "\(all)")
        XCTAssertTrue(row("Temperature").contains("this conversation"))
        XCTAssertTrue(row("Top P").contains("0.95") && row("Top P").contains("inherited"), row("Top P"))
        XCTAssertTrue(row("Max output").contains("16,384"))
        XCTAssertTrue(row("Top K").contains("40") && row("Top K").contains("provider"), row("Top K"))
        XCTAssertTrue(row("Explicit cache").contains("Off") && row("Explicit cache").contains("model"), row("Explicit cache"))
        XCTAssertTrue(row("Stop sequences").contains("2"))
        XCTAssertTrue(row("Thinking").hasPrefix("Thinking | Default"), "nothing sets thinking, so it reads Default: \(row("Thinking"))")
    }

    func testSettingsTabSaysWhenTheConversationPinsItsModel() async throws {
        let pinned = PsmithConversation(from: .with {
            $0.id = "c-scroll"; $0.profileID = PagesBoard.demo.id; $0.activeContextID = "ctx-c-scroll"
            $0.settings = .with { $0.defaultProviderID = PagesBoard.openai; $0.defaultModelID = "gpt-5.1" }
        })
        let vm = SnapshotStubs.makeConversationViewModel(
            conversation: pinned, client: app.client, messages: PagesBoard.path, contexts: PagesBoard.contexts,
            availableModels: PagesBoard.models, providerLabels: PagesBoard.labels, providerTypes: PagesBoard.types,
            selectedProviderID: PagesBoard.openai, selectedModelID: "gpt-5.1", settingsResolvedProfile: PagesBoard.demo)
        info(vm, tab: .settings, autoload: false)
        await waitForLabel("This conversation")
        await waitForLabel("GPT-5.1")
    }

    // MARK: Plugins tab

    func testPluginSwitchesStageBehindTheSaveBarAndSaveWritesThem() async throws {
        serve()
        fake.on("ConversationsService/ResolveConversationPipeline", .message(Psmith_V1_ResolveConversationPipelineResponse.with {
            $0.entries = [.with { $0.pluginName = "memory"; $0.source = .profile }]
        }))
        fake.on("ProfilesService/ListPluginTypes", .message(Psmith_V1_ListPluginTypesResponse.with {
            $0.pluginTypes = [.with { $0.name = "memory"; $0.displayName = "Memory" }]
        }))
        let vm = model()
        info(vm, tab: .plugins)
        await waitFor("the overrides never loaded") { vm.pluginOverridesLoaded }
        await waitForLabel("Inherited")
        XCTAssertFalse(has("Save"))

        await press("Memory")
        await waitForLabel("1 unsaved change")
        await waitForLabel("Off here")
        XCTAssertEqual(fake.count("ConversationsService/SetConversationPlugins"), 0, "a switch stages; it doesn't write")
        await press("Revert")
        await waitFor("Revert left the bar up") { !self.has("Save") }
        await waitForLabel("Inherited")

        await press("Memory")
        await press("Save")
        await waitForCall("ConversationsService/SetConversationPlugins")
        let req: Psmith_V1_SetConversationPluginsRequest = try XCTUnwrap(fake.last("ConversationsService/SetConversationPlugins"))
        XCTAssertEqual(req.conversationID, "c-scroll")
        XCTAssertEqual(req.plugins.map(\.pluginName), ["memory"])
        XCTAssertEqual(req.plugins.map(\.disabled), [true])
        await waitFor("the bar stayed after a save") { !self.has("Save") }
    }

    func testNoPluginsReadsAsNone() async throws {
        let vm = model()
        vm.resolvedPluginPipeline = []
        vm.conversationPluginOverrides = []
        info(vm, tab: .plugins, autoload: false)
        await waitForLabel("No plugins are active here.")
        await waitForLabel("Inherited plugins come from Demo and the profiles it’s based on.")
        XCTAssertFalse(hasText("Clear All Conversation Overrides"))
    }

    func testContextTitlesReadLowercaseOnlyWhenTheyAreTheDefault() {
        XCTAssertEqual("Context 3".lowercasedFirst, "context 3")
        XCTAssertEqual("Scroll work".lowercasedFirst, "Scroll work")
    }
}
