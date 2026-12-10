import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// Offline reads from the on-device cache, the cost rollup, and the
/// last few ConversationViewModel branches: fork landing, failed
/// forks and saves, fragment actions, odd attachments.
@Suite("Cache fallbacks, costs and remaining view-model branches", .serialized)
@MainActor
struct FinalGapTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    // MARK: - Offline reads

    @Test("with the server gone, profiles, the conversation list and a transcript come from the cache")
    func offlineReadsFromCache() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "final-cache", withCache: true)
        await rig.vm.load()
        await rig.send("remember this")
        let cache = try #require(rig.client.cache)

        // Online reads fill the cache.
        let profiles = try await rig.client.profiles.list()
        let page = try await rig.client.conversations.list()
        let transcript = try await rig.client.conversations.listMessages(contextID: rig.conversation.activeContextID)
        #expect(transcript.contains { $0.content == "remember this" })

        let offline = PsmithClient(
            host: URL(string: "http://127.0.0.1:\(try pickFreePort())")!,
            tokenStore: InMemoryTokenStore(initial: "t"), authState: AuthState(), cache: cache)
        #expect(try await offline.profiles.list().map(\.id) == profiles.map(\.id))
        #expect(try await offline.conversations.listMessages(contextID: rig.conversation.activeContextID).map(\.id)
            == transcript.map(\.id))
        #expect(await offline.conversations.cachedList()?.map(\.id) == page.items.map(\.id))
        #expect(await offline.conversations.cachedMessages(contextID: rig.conversation.activeContextID)?.count == transcript.count)

        // Shapes that are never cached still fail: a full tree, a specific leaf, an unknown context.
        await #expect(throws: PsmithError.self) {
            _ = try await offline.conversations.listMessages(contextID: rig.conversation.activeContextID, fullTree: true)
        }
        await #expect(throws: PsmithError.self) {
            _ = try await offline.conversations.listMessages(contextID: UUID().uuidString)
        }

        // A view model opened offline shows the cached transcript.
        let vm = ConversationViewModel(
            conversation: rig.conversation, client: offline,
            hub: StreamHub(subscriber: offline.streams, defaults: UserDefaults(suiteName: UUID().uuidString)!),
            onTerminal: {})
        await vm.hydrateFromCache()
        #expect(vm.messages.map(\.id) == transcript.map(\.id))
        await vm.loadTree()
        #expect(vm.treeMessages.isEmpty)
        #expect(vm.branchInfo(for: transcript.last?.id ?? "") == nil)
    }

    @Test("without a cache, the same reads fail")
    func offlineReadsWithoutCache() async throws {
        let offline = PsmithClient(
            host: URL(string: "http://127.0.0.1:\(try pickFreePort())")!,
            tokenStore: InMemoryTokenStore(initial: "t"), authState: AuthState())
        await #expect(throws: PsmithError.self) { _ = try await offline.profiles.list() }
        await #expect(throws: PsmithError.self) { _ = try await offline.conversations.listMessages(contextID: "c") }
        #expect(await offline.conversations.cachedList() == nil)
    }

    // MARK: - Costs

    @Test("the provider cost rollup counts priced turns inside the window")
    func providerCosts() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "final-costs")
        try await Fixtures.priceModel(
            client: rig.client, providerID: rig.provider.id, modelID: rig.model.modelID,
            inputPerMillion: 1_000_000, outputPerMillion: 2_000_000)
        rig.fake.setUsage(promptTokens: 3, completionTokens: 2)
        await rig.vm.load()

        let before = try await rig.client.modelProviders.listProviderCosts()
        #expect(before.grandTotal == 0)
        #expect(before.providers.first { $0.providerID == rig.provider.id }?.eventCount ?? 0 == 0)

        await rig.send("bill me")
        let after = try await rig.client.modelProviders.listProviderCosts()
        let row = try #require(after.providers.first { $0.providerID == rig.provider.id })
        #expect(row.id == rig.provider.id)
        #expect(row.providerLabel == "Fake")
        #expect(row.providerType == "openai-compatible")
        #expect(row.eventCount == 1)
        // 3 input tokens at $1 each and 2 output tokens at $2 each.
        #expect(abs(row.totalCostUsd - 7) < 0.0001)
        #expect(abs(after.grandTotal - 7) < 0.0001)
        #expect(abs(rig.vm.costToDate - 7) < 0.0001)
        await rig.vm.loadContexts()
        #expect(abs(rig.vm.conversationCost - 7) < 0.0001)

        let future = try await rig.client.modelProviders.listProviderCosts(since: Date().addingTimeInterval(3600))
        #expect(future.grandTotal == 0)
        let past = try await rig.client.modelProviders.listProviderCosts(
            since: Date().addingTimeInterval(-7200), until: Date().addingTimeInterval(-3600))
        #expect(past.grandTotal == 0)
        let around = try await rig.client.modelProviders.listProviderCosts(
            since: Date().addingTimeInterval(-3600), until: Date().addingTimeInterval(3600))
        #expect(abs(around.grandTotal - 7) < 0.0001)

        let anonymous = await TestSession.makeClient(server: server)
        await #expect(throws: PsmithError.self) { _ = try await anonymous.modelProviders.listProviderCosts() }
    }

    @Test("a single plugin's global settings read back by name")
    func userPluginSettingsByName() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "final-plugset")
        let types = try await client.profiles.listPluginTypes()
        let plugin = try #require(types.first { !$0.globalConfigFields.isEmpty })
        _ = try await client.profiles.upsertUserPluginSettings(pluginName: plugin.name, config: Data("{}".utf8))
        let got = try await client.profiles.getUserPluginSettings(pluginName: plugin.name)
        #expect(got.pluginName == plugin.name)
        #expect(try await client.profiles.listUserPluginSettings().map(\.pluginName) == [plugin.name])
    }

    // MARK: - View model branches

    @Test("switching to a message with two replies lands on the newer one; picking a reply lands on it")
    func switchToBranchAtFork() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "final-fork")
        await rig.vm.load()
        await rig.send("q")
        let user = try #require(rig.vm.messages.last { $0.role == .user })
        let first = try #require(rig.vm.messages.last)
        await rig.vm.regenerateAssistant(parentMessageID: user.id)
        await waitUntil { rig.vm.streamRunID == nil && rig.vm.descendantCount(of: user.id) == 2 }
        let second = try #require(rig.vm.messages.last)
        #expect(second.id != first.id)

        await rig.vm.switchToBranch(siblingID: first.id)
        #expect(rig.vm.messages.last?.id == first.id)
        #expect(rig.vm.loadError == nil)

        await rig.vm.switchToBranch(siblingID: user.id)
        #expect(rig.vm.messages.last?.id == second.id)
    }

    @Test("a fork or a settings save on a conversation that's gone reports and sends nothing")
    func forkAndSaveFailures() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "final-gone")
        await rig.vm.load()
        await rig.send("q")
        let user = try #require(rig.vm.messages.last { $0.role == .user })
        await rig.vm.prepareSettingsView()
        let upstream = rig.fake.recordedChatRequests().count
        try await rig.client.conversations.delete(id: rig.conversation.id)

        await rig.vm.sendForking(content: "again", parentMessageID: user.parentID)
        #expect(rig.vm.loadError != nil)
        #expect(rig.vm.pendingUserText == nil)
        #expect(!rig.vm.sending)
        #expect(rig.vm.streamRunID == nil)

        rig.vm.loadError = nil
        await rig.vm.sendForking(content: "   ", parentMessageID: nil)
        #expect(rig.vm.loadError == nil)

        rig.vm.conversationCallSettingsDraft = PsmithCallSettings(temperature: 0.3)
        await rig.vm.saveCallSettings()
        #expect(rig.vm.loadError != nil)

        rig.vm.loadError = nil
        await rig.vm.regenerateAssistant(parentMessageID: user.id)
        #expect(rig.vm.loadError != nil)
        #expect(rig.fake.recordedChatRequests().count == upstream)
    }

    @Test("saving untouched call settings writes nothing; a change is stored and survives a model pick")
    func saveCallSettingsNoOpAndChange() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "final-settings")
        await rig.vm.load()
        await rig.vm.prepareSettingsView()
        let stamp = try await rig.client.conversations.get(id: rig.conversation.id).0.updatedAt

        await rig.vm.saveCallSettings()
        #expect(try await rig.client.conversations.get(id: rig.conversation.id).0.updatedAt == stamp)

        rig.vm.conversationCallSettingsDraft = PsmithCallSettings(temperature: 0.3, topP: 0.8)
        await rig.vm.saveCallSettings()
        #expect(rig.vm.loadError == nil)
        #expect(rig.vm.conversation.settings?.callSettings?.temperature == 0.3)

        await rig.vm.selectModel(providerID: rig.provider.id, modelID: rig.model.modelID)
        let stored = try await rig.client.conversations.get(id: rig.conversation.id).0.settings
        #expect(stored?.callSettings?.temperature == 0.3)
        #expect(stored?.callSettings?.topP == 0.8)
        #expect(stored?.defaultModelID == rig.model.modelID)
        #expect(rig.vm.pinsModel)

        // Clearing the draft removes the overrides and keeps the model pick.
        rig.vm.conversationCallSettingsDraft = PsmithCallSettings()
        await rig.vm.saveCallSettings()
        let cleared = try await rig.client.conversations.get(id: rig.conversation.id).0.settings
        #expect(cleared?.callSettings == nil)
        #expect(cleared?.defaultModelID == rig.model.modelID)
    }

    @Test("a fragment action reaches its plugin and the transcript reloads; an unknown plugin throws")
    func invokeFragmentAction() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "final-fragment")
        let packs = Data(#"{"packs":[{"id":"runbook","name":"Deploy runbook","description":"Release steps","body":"RUNBOOK BODY"}]}"#.utf8)
        _ = try await rig.client.profiles.setProfilePlugins(
            profileID: rig.profile.id,
            plugins: [PsmithProfilePlugin(pluginName: "context_packs", ordinal: 0, config: packs, disabled: false)])
        await rig.vm.load()
        let before = try await rig.client.conversations.pluginPanel(conversationID: rig.conversation.id, pluginName: "context_packs")

        try await rig.vm.invokeFragmentAction(plugin: "context_packs", action: "arm", params: ["id": "runbook"])
        let after = try await rig.client.conversations.pluginPanel(conversationID: rig.conversation.id, pluginName: "context_packs")
        #expect(after != before)
        #expect(rig.vm.loadError == nil)

        await #expect(throws: PsmithError.self) {
            try await rig.vm.invokeFragmentAction(plugin: "no_such_plugin", action: "x", params: [:])
        }
    }

    @Test("a file with no known type uploads as a generic binary or is refused cleanly, never half-attached")
    func attachUnknownType() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "final-oddfile")
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-odd-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let odd = dir.appendingPathComponent("blob.psmithunknownext")
        try Data([0, 1, 2, 3]).write(to: odd)

        await rig.vm.attachFile(from: odd)
        if let chip = rig.vm.pendingAttachments.first {
            #expect(chip.mimeType == "application/octet-stream")
            #expect(chip.originalFilename == "blob.psmithunknownext")
            #expect(rig.vm.loadError == nil)
        } else {
            #expect(rig.vm.loadError != nil)
            #expect(try await rig.client.files.list().isEmpty)
        }
        #expect(rig.vm.attachmentUploadCount == 0)

        let wav = dir.appendingPathComponent("clip.wav")
        try Data("RIFF".utf8).write(to: wav)
        rig.vm.loadError = nil
        await rig.vm.attachFile(from: wav)
        if let chip = rig.vm.pendingAttachments.first(where: { $0.originalFilename == "clip.wav" }) {
            #expect(chip.mimeType.hasPrefix("audio/"))
        } else {
            #expect(rig.vm.loadError != nil)
        }
    }

    @Test("an unbound conversation offers every model and no harness notice")
    func unboundConversation() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "final-unbound")
        await rig.vm.load()
        await rig.vm.loadAvailableModels()
        #expect(rig.vm.harness == nil)
        #expect(rig.vm.canAttachFiles && rig.vm.canChangeProvider && !rig.vm.systemPromptIsFrozen)
        #expect(rig.vm.selectableModels == rig.vm.availableModels)
        #expect(rig.vm.selectableModels.map(\.modelID) == ["fake-model-1"])
        #expect(rig.vm.harnessNotice == nil)
        #expect(rig.vm.streamingText == "" && rig.vm.streamingThinking == "")
        #expect(rig.vm.streamingThinkingStartedAt == nil && rig.vm.streamingThinkingFinishedAt == nil)
        #expect(rig.vm.streamingToolCalls.isEmpty)
    }
}
