import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The main window's building blocks, the message editor, and the pages
/// that open in the reading column, each driven on its own: clicks and
/// keys go in, and what the fake server was sent comes out.
@Suite(.serialized)
@MainActor
struct MainKitTests {
    // MARK: Kit parts

    private struct Counter: View {
        @State var log: [String] = []
        let content: (@escaping (String) -> Void) -> AnyView
        var body: some View {
            VStack(alignment: .leading, spacing: 12) {
                content { log.append($0) }
                Color.clear.frame(height: 1).accessibilityElement().accessibilityLabel("log " + log.joined(separator: ","))
            }
            .padding(20)
            .shellStage()
        }
    }

    @Test
    func aConfirmCardRunsOnlyTheButtonThatWasClickedAndEscapeCancels() async {
        let bench = await BenchWorld().mount(Counter { note in
            AnyView(MKConfirmCard(question: "Delete “Trip to Lisbon”?", detail: "Every message goes. This can’t be undone.",
                                  confirmLabel: "Delete", onCancel: { note("cancel") }, onConfirm: { note("confirm") })
                .frame(width: 262))
        }, size: CGSize(width: 302, height: 150))
        defer { bench.close() }
        #expect(bench.has("Delete “Trip to Lisbon”?"))
        #expect(bench.has("Every message goes. This can’t be undone."))
        bench.snapshot("confirm-card")
        await bench.click("Cancel")
        #expect(bench.has("log cancel"))
        await bench.click("Delete")
        #expect(bench.has("log cancel,confirm"))
        await bench.escape()
        #expect(bench.has("log cancel,confirm,cancel"), "Escape is Cancel")
    }

    @Test
    func aBannerDismissesOnlyWhenItCanBeDismissed() async {
        let bench = await BenchWorld().mount(Counter { note in
            AnyView(VStack(spacing: 8) {
                MKInlineBanner(systemImage: "exclamationmark.triangle", text: "Compression failed: the model can’t fit 82,140 tokens") { note("dismissed") }
                MKInlineBanner(systemImage: "wifi.exclamationmark", text: "Server unreachable. Messages wait here and send when it’s back.")
            })
        }, size: CGSize(width: 640, height: 130))
        defer { bench.close() }
        #expect(bench.all("Close").count == 1, "a state the user can't clear has no close button")
        bench.snapshot("banners")
        await bench.click("Close")
        #expect(bench.has("log dismissed"))
    }

    @Test
    func aStripLaysItsLeadDetailAndButtonsOnOneLine() async {
        let bench = await BenchWorld().mount(Counter { note in
            AnyView(VStack(spacing: 8) {
                MKStrip(systemImage: "exclamationmark.triangle", lead: "Delete this message?", detail: "The replies after it stay.") {
                    Button("Cancel") { note("cancel") }.skButton(small: true)
                    Button("Delete") { note("delete") }.skButton(.destructiveFilled, small: true)
                }
                MKStrip(systemImage: "arrow.triangle.branch", lead: "Send “And the welcome reveal?” from this earlier reply?",
                        detail: "It starts a new branch.", tint: SK.orange, fill: SK.orange.opacity(0.10), ring: SK.orange.opacity(0.35)) {
                    Button("Send") { note("send") }.skButton(.primary, small: true)
                }
            })
        }, size: CGSize(width: 720, height: 140))
        defer { bench.close() }
        #expect(bench.has(containing: "Delete this message?"))
        #expect(bench.has(containing: "The replies after it stay."))
        bench.snapshot("strips")
        await bench.click("Delete")
        await bench.click("Send")
        await bench.click("Cancel")
        #expect(bench.has("log delete,send,cancel"))
    }

    @Test
    func pillsIconButtonsAndCapsulesDrawTheirStates() async {
        let bench = await BenchWorld().mount(Counter { note in
            AnyView(VStack(alignment: .leading, spacing: 10) {
                HStack(spacing: 8) {
                    MKPill(systemImage: "brain", label: "Thought for 6.2s")
                    MKPill(systemImage: "brain", label: "Thinking 3.2s", chevron: .open)
                    MKPill(systemImage: "wrench.and.screwdriver", label: "grep, read_file", color: SK.orange, chevron: .none)
                }
                HStack(spacing: 8) {
                    MKIconButton(systemImage: "sidebar.trailing", label: "Show the inspector") { note("off") }
                    MKIconButton(systemImage: "sidebar.trailing", label: "Hide the inspector", active: true) { note("on") }
                    MKCapsule {
                        Text("Claude Opus 4.7").sk(12.5).padding(.horizontal, 10)
                        MKCapsuleDivider()
                        Text("82k").sk(12.5).padding(.horizontal, 10)
                    }
                    MKModelLabel(name: "Claude Opus 4.7", slug: "anthropic")
                    MKModelLabel(name: "Llama", slug: nil, size: 11, color: SK.secondary, weight: .semibold)
                    MKAvatar(name: "ada")
                    MKAvatar(name: "john", size: 32)
                    MKSpinner(size: 16)
                }
            })
        }, size: CGSize(width: 720, height: 120))
        defer { bench.close() }
        #expect(bench.has("Thought for 6.2s") && bench.has("Thinking 3.2s") && bench.has("grep, read_file"))
        #expect(bench.has("A") && bench.has("J"), "an avatar is the name's first letter, capitalised")
        #expect(bench.has("In progress"))
        await bench.click("Show the inspector")
        await bench.click("Hide the inspector")
        #expect(bench.has("log off,on"))
    }

    // MARK: Model marks and the compress card's opening

    @Test
    func aProvidersMarkComesFromItsTypeAndPreset() {
        let model = SnapshotStubs.makeConversationViewModel(
            providerTypes: ["p-a": "anthropic", "p-g": "google", "p-groq": "openai-compatible", "p-gpt": "openai-compatible", "p-own": "openai-compatible"])
        model.providerPresetIDs = ["p-groq": "groq", "p-gpt": "chatgpt"]
        #expect(model.logoSlug(providerID: nil) == nil)
        #expect(model.logoSlug(providerID: "p-a") == "anthropic")
        #expect(model.logoSlug(providerID: "p-groq") == "groq")
        #expect(model.logoSlug(providerID: "p-gpt") == "openai", "ChatGPT plan usage wears OpenAI's mark")
        #expect(model.logoSlug(providerID: "p-own") == nil, "a custom endpoint has none")
        #expect(model.logoSlug(providerID: "p-unknown") == nil)
        model.providerTypes["p-cc"] = "claude-code-subprocess"
        model.providerTypes["p-cx"] = "codex-app-server"
        model.providerPresetIDs["p-q"] = "qwen"
        model.providerTypes["p-q"] = "openai-compatible"
        #expect(model.logoSlug(providerID: "p-cc") == "anthropic", "a harness wears its vendor's mark")
        #expect(model.logoSlug(providerID: "p-cx") == "openai")
        #expect(model.logoSlug(providerID: "p-q") == "qwen-color")
        for id in ["p-cc", "p-cx", "p-q"] { model.providerTypes[id] = nil }
        model.providerPresetIDs["p-q"] = nil
        #expect(model.providerLogoSlugs == ["p-a": "anthropic", "p-g": "google", "p-groq": "groq", "p-gpt": "openai"])

        let profiles = SnapshotStubs.makeProfilesModel()
        profiles.providerTypes = ["p-a": "anthropic", "p-groq": "openai-compatible"]
        profiles.providerPresetIDs = ["p-groq": "groq"]
        #expect(profiles.providerLogoSlugs == ["p-a": "anthropic", "p-groq": "groq"])
    }

    @Test
    func openingTheCompressCardFillsItFromTheProfileOnce() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var resolved = Psmith_V1_GetProfileResponse()
        resolved.profile.id = "profile-default"
        resolved.resolved.id = "profile-default"
        resolved.resolved.compressionGuide = "Keep decisions, names and numbers."
        resolved.resolved.compressionProviderID = "provider-anthropic"
        resolved.resolved.compressionModelID = "claude-haiku-4-5"
        backend.stub("ProfilesService/GetProfile", resolved)
        let world = BenchWorld(backend: backend)
        let model = SnapshotStubs.makeConversationViewModel(client: world.app.client)

        model.openCompressCard(profiles: world.app.profiles)
        #expect(model.showingCompactView, "the card is up before anything loads")
        let end = Date().addingTimeInterval(5)
        while model.compactPromptDraft.isEmpty && Date() < end { try await Task.sleep(for: .milliseconds(20)) }
        #expect(model.compactPromptDraft == "Keep decisions, names and numbers.")
        #expect(model.compactProviderID == "provider-anthropic")
        #expect(model.compactModelID == "claude-haiku-4-5")
        let sent = try #require(backend.requests("ProfilesService/GetProfile", as: Psmith_V1_GetProfileRequest.self).first)
        #expect(sent.id == "profile-default" && sent.resolve, "the guide comes from the whole profile chain")
        #expect(backend.count("ModelProvidersService/ListUserModelProviders") == 1, "the model menu’s list is loaded with it")

        // Asked again while it is up: what the user typed is left alone.
        model.compactPromptDraft = "Mine."
        model.openCompressCard(profiles: world.app.profiles)
        try await Task.sleep(for: .milliseconds(400))
        #expect(model.compactPromptDraft == "Mine.")
        #expect(backend.count("ProfilesService/GetProfile") == 1)
    }

    // MARK: The message editor

    private func mountEditor(_ backend: FakeBackend, _ message: PsmithMessage) async -> (Bench, ConversationViewModel) {
        let world = BenchWorld(backend: backend)
        let model = SnapshotStubs.makeConversationViewModel(client: world.app.client, editingMessage: message)
        let bench = await world.mount(MessageEditorPage(message: message, model: model), size: CGSize(width: 800, height: 420))
        return (bench, model)
    }

    private func area(_ bench: Bench) throws -> MKNSTextView { try #require(bench.views(MKNSTextView.self).first) }

    private func edits(_ backend: FakeBackend) -> [Psmith_V1_EditMessageRequest] {
        backend.requests("ConversationsService/EditMessage", as: Psmith_V1_EditMessageRequest.self)
    }

    @Test
    func savingAUserMessageSendsTheTrimmedTextWithItsRoleAndClosesTheEditor() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, model) = await mountEditor(backend, SnapshotFixtures.userMessage())
        defer { bench.close() }
        let text = try area(bench)
        #expect(text.string == "What's a good way to test SwiftUI views?")
        #expect(bench.window.firstResponder === text, "the editor opens with the keyboard in the text")
        #expect(bench.has("Editing · 40 characters"))
        #expect(bench.has("Return for a new line · ⌘Return to save and resend · Escape to cancel"))
        bench.snapshot("editor-user")

        await bench.type("  How do I test a SwiftUI view?\n", into: text)
        #expect(bench.has("Editing · 32 characters"))
        await bench.click("Save")
        await bench.waitFor("the edit never reached the server") { self.edits(backend).count == 1 }
        let sent = try #require(edits(backend).first)
        #expect(sent.id == "msg-user-1")
        #expect(sent.content == "How do I test a SwiftUI view?")
        #expect(sent.hasRole && sent.role == .user)
        #expect(model.editingMessage == nil)
        #expect(backend.count("ConversationsService/SendMessage") == 0, "Save alone sends nothing to the model")
    }

    @Test
    func anEmptiedMessageCantBeSavedAndEscapeLeavesItAsItWas() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let message = SnapshotFixtures.userMessage()
        let (bench, model) = await mountEditor(backend, message)
        defer { bench.close() }
        let text = try area(bench)
        await bench.type("   \n ", into: text)
        #expect(!bench.isEnabled("Save"))
        #expect(!bench.isEnabled("Save and Resend"))
        // ⌘Return is the resend, which an empty message can't do.
        await bench.key(36, "\r", modifiers: .command)
        #expect(model.editingMessage == message)
        #expect(bench.has("Editing · 5 characters"))
        await bench.type("x", into: text)
        #expect(bench.has("Editing · 1 character"))

        bench.window.makeFirstResponder(text)
        await bench.escape()
        #expect(model.editingMessage == nil)
        #expect(edits(backend).isEmpty)
    }

    @Test
    func flippingAReplyToAssistantAndResendingSavesItThenAsksForANewReplyAfterIt() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, model) = await mountEditor(backend, SnapshotFixtures.userMessage())
        defer { bench.close() }
        await bench.click("Assistant")
        await bench.type("Snapshot it.", into: try area(bench))
        await bench.click("Save and Resend")
        await bench.waitFor("the regenerate never reached the server") { backend.count("ConversationsService/SendMessage") == 1 }
        let edit = try #require(edits(backend).first)
        #expect(edit.content == "Snapshot it.")
        #expect(edit.role == .assistant, "the flipped role rides with the edit")
        let send = try #require(backend.requests("ConversationsService/SendMessage", as: Psmith_V1_SendMessageRequest.self).first)
        #expect(send.regenerate)
        #expect(send.parentMessageID == "msg-user-1", "the new reply chains after the edited turn")
        #expect(model.editingMessage == nil)
    }

    @Test
    func aFramingMessageSavesItsTextAloneAndCommandReturnSaves() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, model) = await mountEditor(backend, SnapshotFixtures.systemMessage())
        defer { bench.close() }
        #expect(bench.has("System message"))
        #expect(!bench.has("Save and Resend"), "there is no turn to resend")
        #expect(!bench.has("Assistant"), "and no role to flip")
        #expect(bench.has("Return for a new line · ⌘Return to save · Escape to cancel"))
        bench.snapshot("editor-system")
        let text = try area(bench)
        await bench.type("You are a careful reviewer.", into: text)
        await bench.key(36, "\r", modifiers: .command)
        await bench.waitFor("⌘Return never saved") { self.edits(backend).count == 1 }
        let sent = try #require(edits(backend).first)
        #expect(sent.content == "You are a careful reviewer.")
        #expect(!sent.hasRole, "the server refuses a role on a framing row, even the same one")
        #expect(model.editingMessage == nil)
    }

    @Test
    func theEditorNamesSummariesAndContextRowsAndEveryReturnIsARealNewline() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (summary, _) = await mountEditor(backend, SnapshotFixtures.compressionSummaryMessage())
        #expect(summary.has("Compression summary"))
        summary.close()
        let (context, _) = await mountEditor(backend, PsmithMessage(id: "msg-ctx", contextID: "context-conv-1-1", parentID: nil, role: .context, content: "Today is Tuesday."))
        #expect(context.has("Context message"))
        context.close()

        let (bench, _) = await mountEditor(backend, SnapshotFixtures.userMessage(content: "ab"))
        defer { bench.close() }
        let text = try area(bench)
        bench.window.makeFirstResponder(text)
        text.setSelectedRange(NSRange(location: 1, length: 0))
        await bench.returnKey()
        await bench.key(36, "\r", modifiers: .control)
        await bench.key(36, "\r", modifiers: .option)
        #expect(text.string == "a\n\n\nb", "no U+2028 line separator travels to the model")
        #expect(bench.has("Editing · 5 characters"))
    }

    // MARK: Pages in the reading column

    private func mountPage(_ backend: FakeBackend, _ page: ConversationPage,
                           conversation: PsmithConversation = SnapshotFixtures.conversation(title: "Trip to Lisbon"),
                           setup: (ConversationViewModel) -> Void = { _ in }) async -> (Bench, BenchWorld, ConversationViewModel) {
        let world = BenchWorld(backend: backend)
        world.convos.conversations = [SnapshotFixtures.conversation(title: "Trip to Lisbon")]
        world.convos.profiles = [SnapshotFixtures.profile()]
        let model = SnapshotStubs.makeConversationViewModel(
            conversation: conversation, client: world.app.client,
            availableModels: [SnapshotFixtures.userModel(),
                              SnapshotFixtures.userModel(providerID: "provider-google", modelID: "gemini-2.5-pro", displayName: "Gemini 2.5 Pro", favorite: false)],
            providerLabels: ["provider-anthropic": "Anthropic", "provider-google": "Google AI"],
            providerTypes: ["provider-anthropic": "anthropic", "provider-google": "google"])
        setup(model)
        world.navigator.page = page
        let bench = await world.mount(ConversationPageView(page: page, model: model), size: CGSize(width: 800, height: 640))
        return (bench, world, model)
    }

    @Test
    func pickingAModelOnItsPagePinsItToTheConversationAndGoesBack() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, world, _) = await mountPage(backend, .models)
        defer { bench.close() }
        #expect(bench.has("Model for this conversation"))
        #expect(bench.has("Replies from here on use it. Earlier replies keep theirs."))
        let row = try #require(bench.control(containing: "Gemini 2.5 Pro"), "\(bench.labels())")
        await bench.click(row)
        #expect(world.navigator.page == nil, "the page closes on the pick")
        await bench.waitFor("the pick never reached the server") { backend.count("ConversationsService/UpdateConversation") == 1 }
        let sent = try #require(backend.requests("ConversationsService/UpdateConversation", as: Psmith_V1_UpdateConversationRequest.self).first)
        #expect(sent.id == "conv-1")
        #expect(sent.settings.defaultProviderID == "provider-google")
        #expect(sent.settings.defaultModelID == "gemini-2.5-pro")
    }

    @Test
    func theProfilesModelRowUnpinsTheConversation() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var held = Psmith_V1_GetConversationResponse()
        held.conversation.id = "conv-1"
        held.conversation.profileID = "profile-default"
        held.conversation.settings.defaultProviderID = "provider-google"
        held.conversation.settings.defaultModelID = "gemini-2.5-pro"
        backend.stub("ConversationsService/GetConversation", held)
        let at = SnapshotFixtures.referenceDate
        let pinned = PsmithConversation(
            id: "conv-1", profileID: "profile-default", title: "Trip to Lisbon", activeContextID: "context-conv-1-1",
            ownerUserID: "user-fixed-1", createdAt: at, updatedAt: at,
            settings: PsmithConversationSettings(defaultProviderID: "provider-google", defaultModelID: "gemini-2.5-pro"))
        let (bench, world, model) = await mountPage(backend, .models, conversation: pinned) { model in
            model.selectedProviderID = "provider-google"
            model.selectedModelID = "gemini-2.5-pro"
        }
        defer { bench.close() }
        #expect(model.pinsModel)
        let row = try #require(bench.control(containing: "Use the profile’s model"), "\(bench.labels())")
        await bench.click(row)
        #expect(world.navigator.page == nil)
        await bench.waitFor("the unpin never reached the server") { backend.count("ConversationsService/UpdateConversation") == 1 }
        let sent = try #require(backend.requests("ConversationsService/UpdateConversation", as: Psmith_V1_UpdateConversationRequest.self).first)
        #expect(!sent.settings.hasDefaultModelID && !sent.settings.hasDefaultProviderID, "the conversation follows its profile again")
    }

    @Test
    func changedCallSettingsWaitInASaveBarAndDiscardPutsThemBack() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var held = Psmith_V1_GetConversationResponse()
        held.conversation.id = "conv-1"
        held.conversation.profileID = "profile-default"
        backend.stub("ConversationsService/GetConversation", held)
        let (bench, _, model) = await mountPage(backend, .callSettings)
        defer { bench.close() }
        await bench.waitForLabel("Call settings")
        #expect(bench.has(containing: "For this conversation."))
        await bench.waitFor("the page never finished loading") { !model.preparingSettingsView }
        await bench.pump(0.3)
        #expect(!bench.has("Call settings changed"), "nothing to save until something changes")

        // The form's own controls belong to the settings form's tests;
        // here the draft is changed directly and the bar is driven.
        model.conversationCallSettingsDraft.temperature = 0.3
        await bench.waitForLabel("Call settings changed")
        bench.snapshot("call-settings-unsaved")
        await bench.click("Discard")
        #expect(model.conversationCallSettingsDraft.temperature == nil)
        await bench.waitForNoLabel("Call settings changed")
        #expect(backend.count("ConversationsService/UpdateConversation") == 0)

        model.conversationCallSettingsDraft.temperature = 0.3
        await bench.waitForLabel("Call settings changed")
        await bench.click("Save")
        await bench.waitFor("the save never reached the server") { backend.count("ConversationsService/UpdateConversation") == 1 }
        let sent = try #require(backend.requests("ConversationsService/UpdateConversation", as: Psmith_V1_UpdateConversationRequest.self).first)
        #expect(abs(sent.settings.callSettings.temperature - 0.3) < 0.0001)
        await bench.waitForNoLabel("Call settings changed")
        #expect(model.conversationCallSettingsDraft.temperature == 0.3, "what was saved is the new baseline")
    }

    @Test
    func theBreadcrumbAndEscapeLeadBackFromAPage() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let text = "The eager stack makes every offset exact."
        let (bench, world, _) = await mountPage(backend, .fullText(title: "Full text", markdown: text))
        defer { bench.close() }
        #expect(bench.has("Full text"))
        #expect(bench.has("41 bytes"), "the page says how much text it holds")
        #expect(bench.has(containing: "The eager stack makes every offset exact."))
        #expect(bench.isEnabled("Copy"))
        await bench.click("Trip to Lisbon")
        #expect(world.navigator.page == nil)

        world.navigator.page = .fullText(title: "Full text", markdown: text)
        await bench.escape()
        #expect(world.navigator.page == nil)
    }

    @Test
    func anUntitledConversationAndADraftNameTheirBreadcrumbs() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let world = BenchWorld(backend: backend)
        let untitled = SnapshotStubs.makeConversationViewModel(conversation: SnapshotFixtures.conversation(id: "conv-x", title: nil), client: world.app.client)
        let a = await world.mount(ConversationPageView(page: .fullText(title: "Full text", markdown: "x"), model: untitled), size: CGSize(width: 800, height: 300))
        #expect(a.has("Untitled"))
        a.close()

        let draft = ConversationViewModel.draft(client: world.app.client, hub: world.app.streamHub, onTerminal: {})
        let b = await world.mount(ConversationPageView(page: .fullText(title: "Full text", markdown: "x"), model: draft), size: CGSize(width: 800, height: 300))
        defer { b.close() }
        #expect(b.has("New Conversation"))
    }
}
