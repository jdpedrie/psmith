import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// What the per-view-model suites leave out: the failure branches (run
/// against a server that isn't there, and against rows that are gone),
/// profile sharing, the archive, preset bookkeeping and the capability
/// probe.
@Suite("View model gaps", .serialized)
@MainActor
struct ViewModelGapTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    func deadClient() throws -> PsmithClient {
        PsmithClient(
            host: URL(string: "http://127.0.0.1:\(try pickFreePort())")!,
            tokenStore: InMemoryTokenStore(initial: "t"), authState: AuthState())
    }

    // MARK: - With the server unreachable

    @Test("speech settings: every action reports the failure and keeps the drafts")
    func speechSettingsOffline() async throws {
        let vm = SpeechSettingsModel(client: try deadClient())
        #expect(!vm.isDirty)
        vm.kindDraft = "grok"
        vm.voiceDraft = "eve"
        #expect(vm.isDirty)
        #expect(!vm.isAppleLocalDraft)

        #expect(await vm.save() == false)
        #expect(vm.saveError != nil)
        #expect(vm.kindDraft == "grok" && vm.voiceDraft == "eve")
        #expect(vm.saved == nil)

        await vm.clearAPIKey()
        #expect(vm.saveError != nil)
        await vm.delete()
        #expect(vm.saveError != nil)
        #expect(!vm.deleting)

        await vm.test()
        #expect(vm.testResult?.ok == false)
        #expect(vm.testResult?.errorMessage.isEmpty == false)
        #expect(!vm.testing)

        vm.discardChanges()
        #expect(vm.kindDraft == PsmithSpeechConfig.kindAppleLocal)
        #expect(vm.voiceDraft.isEmpty && vm.speedDraft == 1.0 && vm.enabledDraft)
        #expect(!vm.isDirty)
        for change in [
            { (m: SpeechSettingsModel) in m.modelDraft = "tts-1" }, { $0.speedDraft = 1.5 },
            { $0.baseURLDraft = "http://x" }, { $0.apiKeyDraft = "k" }, { $0.providerRefDraft = "p" },
        ] {
            change(vm)
            #expect(vm.isDirty)
            vm.discardChanges()
        }
    }

    @Test("speech settings: clearing the key and testing a cloud config against the real server")
    func speechSettingsLive() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "gap-speech")
        let vm = SpeechSettingsModel(client: client)
        await vm.load()
        vm.kindDraft = "grok"
        vm.apiKeyDraft = "xai-secret"
        #expect(await vm.save())
        #expect(vm.saved?.apiKeySet == true)
        #expect(!vm.isDirty)

        vm.voiceDraft = "typed but not saved"
        vm.discardChanges()
        #expect(vm.voiceDraft == vm.saved?.voice)
        #expect(vm.kindDraft == "grok")

        await vm.clearAPIKey()
        #expect(vm.saveError == nil)
        #expect(vm.saved?.apiKeySet == false)
        #expect(try await client.speech.get().apiKeySet == false)
    }

    @Test("embedder: every action reports the failure; discard returns to the defaults")
    func embedderOffline() async throws {
        let vm = EmbedderViewModel(client: try deadClient())
        #expect(!vm.isDirty)
        vm.modelDraft = "other-model"
        vm.enabledDraft = true
        #expect(vm.isDirty)
        #expect(await vm.save() == false)
        #expect(vm.saveError != nil)

        await vm.test()
        #expect(vm.testResult?.ok == false)
        #expect(vm.testResult?.errorMessage.isEmpty == false)
        await vm.delete()
        #expect(vm.saveError != nil)
        #expect(vm.modelDraft == "other-model")
        #expect(await vm.deleteStoredEmbeddings() == false)
        #expect(vm.saveError != nil)
        #expect(!vm.deletingStoredEmbeddings)

        vm.discardChanges()
        #expect(vm.typeDraft == "openai" && vm.modelDraft == "nomic-embed-text")
        #expect(vm.baseURLDraft == "http://localhost:11434/v1" && vm.dimensionsDraft == 768)
        #expect(!vm.enabledDraft && vm.apiKeyDraft.isEmpty)
        #expect(!vm.isDirty)
        for change in [
            { (m: EmbedderViewModel) in m.typeDraft = "x" }, { $0.baseURLDraft = "http://y" },
            { $0.dimensionsDraft = 3 }, { $0.apiKeyDraft = "k" },
        ] {
            change(vm)
            #expect(vm.isDirty)
            vm.discardChanges()
        }
    }

    @Test("embedder: a preview seed loads the page without a server")
    func embedderSeed() throws {
        let vm = EmbedderViewModel(client: try deadClient())
        vm.typeDraft = "junk"
        vm.seedForPreview(saved: nil, stats: nil, availableTypes: ["openai", "voyage"])
        #expect(vm.didLoad)
        #expect(vm.availableTypes == ["openai", "voyage"])
        #expect(vm.typeDraft == "openai")
        #expect(vm.saved == nil && vm.stats == nil)
        #expect(!vm.isDirty)
    }

    @Test("langfuse: every action reports the failure; discard returns to the defaults")
    func langfuseOffline() async throws {
        let vm = LangfuseViewModel(client: try deadClient())
        #expect(!vm.isDirty)
        vm.publicKeyDraft = "pk"
        vm.secretKeyDraft = "sk"
        #expect(vm.isDirty)
        #expect(await vm.save() == false)
        #expect(vm.saveError != nil)
        #expect(vm.secretKeyDraft == "sk")

        await vm.test()
        #expect(vm.testResult?.ok == false)
        await vm.delete()
        #expect(vm.saveError != nil)
        #expect(vm.publicKeyDraft == "pk")

        vm.discardChanges()
        #expect(vm.hostDraft == "https://us.cloud.langfuse.com")
        #expect(vm.publicKeyDraft.isEmpty && vm.secretKeyDraft.isEmpty && !vm.enabledDraft)
        #expect(!vm.isDirty)
        vm.hostDraft = "https://eu.cloud.langfuse.com"
        #expect(vm.isDirty)
        vm.discardChanges()
        vm.enabledDraft = true
        #expect(vm.isDirty)
    }

    @Test("MCP servers: selection and add mode exclude each other; failures surface")
    func mcpServers() async throws {
        let vm = MCPServersViewModel(client: try deadClient())
        vm.servers = [
            PsmithMCPServer(id: "a", name: "A", transport: "stdio", command: "a"),
            PsmithMCPServer(id: "b", name: "B", transport: "http", url: "http://b"),
        ]
        #expect(vm.selected == nil)
        vm.select("b")
        #expect(vm.selected?.name == "B")
        #expect(!vm.isAddingNew)
        vm.startAdding()
        #expect(vm.isAddingNew)
        #expect(vm.selectedID == nil && vm.selected == nil)
        vm.select("gone")
        #expect(vm.selected == nil)
        #expect(!vm.isAddingNew)

        await vm.load()
        #expect(vm.error != nil)
        #expect(!vm.isLoading)
        #expect(vm.servers.count == 2)

        await vm.test(id: "a")
        guard case .result(let result) = vm.testStates["a"] else {
            Issue.record("expected a test result")
            return
        }
        #expect(!result.ok)
        #expect(!result.errorMessage.isEmpty)
        #expect(result.toolNames.isEmpty)

        #expect(await vm.delete(id: "a") == false)
        #expect(vm.servers.count == 2)
        #expect(vm.error != nil)
    }

    @Test("providers: preset bookkeeping, and failures that leave the list alone")
    func providersPresetsAndOffline() async throws {
        let vm = ProvidersViewModel(client: try deadClient())
        let groq = PsmithProviderTemplate(catalogProviderID: "groq", name: "Groq", driverType: "openai-compatible", presetID: "groq")
        let mistral = PsmithProviderTemplate(catalogProviderID: "mistral", name: "Mistral", driverType: "openai-compatible", presetID: "mistral")
        let anthropic = PsmithProviderTemplate(catalogProviderID: "anthropic", name: "Anthropic", driverType: "anthropic")
        let google = PsmithProviderTemplate(catalogProviderID: "google", name: "Google", driverType: "google", presetID: "")
        vm.templates = [groq, mistral, anthropic, google]
        #expect(vm.unconfiguredTemplates.map(\.id) == ["groq", "mistral", "anthropic", "google"])

        let now = Date()
        vm.providers = [
            PsmithUserModelProvider(id: "p1", type: "openai-compatible", label: "My Groq", createdAt: now, updatedAt: now, presetID: "groq"),
            PsmithUserModelProvider(id: "p2", type: "anthropic", label: "Claude", createdAt: now, updatedAt: now),
            // A custom openai-compatible provider doesn't use up any preset.
            PsmithUserModelProvider(id: "p3", type: "openai-compatible", label: "Local", createdAt: now, updatedAt: now),
        ]
        #expect(vm.unconfiguredTemplates.map(\.id) == ["mistral", "google"])

        vm.startAddingWithPreset(mistral)
        #expect(vm.pendingAddPreset == mistral)
        #expect(vm.detailMode == .adding)
        vm.detailMode = .viewing
        vm.startAddingCustom()
        #expect(vm.pendingAddPreset == nil)
        #expect(vm.detailMode == .adding)

        await #expect(throws: (any Error).self) {
            try await vm.updateProviderPartial(id: "p1", label: "Renamed", config: nil)
        }
        #expect(vm.providers.first?.label == "My Groq")

        await vm.probeModelCapabilities(providerID: "p1", modelID: "m")
        guard case .failure(let message) = vm.capabilityProbeStatus[ModelTestKey(providerID: "p1", modelID: "m")] else {
            Issue.record("expected a probe failure")
            return
        }
        #expect(!message.isEmpty)
    }

    // MARK: - Providers, live

    @Test("updateProviderPartial renames without touching credentials; a capability dry run reports and changes nothing")
    func providersLive() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "gap-prov")
        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        let vm = ProvidersViewModel(client: client)
        await vm.load()
        await vm.selectProvider(seeded.provider.id)
        #expect(vm.enabledModels.map(\.modelID) == ["fake-model-1"])

        try await vm.updateProviderPartial(id: seeded.provider.id, label: "Renamed", config: nil)
        #expect(vm.providers.first?.label == "Renamed")
        // The stored key and base URL still work: the provider still answers.
        await vm.testProvider(seeded.provider.id)
        #expect(vm.providerTestStatus[seeded.provider.id] != nil)
        let discovered = try await vm.discoverModels(providerID: seeded.provider.id)
        #expect(discovered.map(\.modelID).contains("fake-model-1"))

        // An id the list doesn't hold is updated on the server and skipped locally.
        try await vm.updateProviderPartial(id: seeded.provider.id, label: nil, config: nil)
        #expect(vm.providers.first?.label == "Renamed")

        let before = try await client.modelProviders.listModels(providerID: seeded.provider.id).first?.capabilities
        await vm.probeModelCapabilities(providerID: seeded.provider.id, modelID: "fake-model-1")
        let key = ModelTestKey(providerID: seeded.provider.id, modelID: "fake-model-1")
        guard case .done(let probe) = vm.capabilityProbeStatus[key] else {
            Issue.record("expected a finished probe, got \(String(describing: vm.capabilityProbeStatus[key]))")
            return
        }
        #expect(!probe.results.isEmpty)
        #expect(probe.results.contains { $0.capability == "streaming" })
        let after = try await client.modelProviders.listModels(providerID: seeded.provider.id).first?.capabilities
        #expect(after == before)

        // Applying refreshes the selected provider's models from the server.
        await vm.probeModelCapabilities(providerID: seeded.provider.id, modelID: "fake-model-1", apply: true)
        guard case .done(let applied) = vm.capabilityProbeStatus[key] else {
            Issue.record("expected a finished probe")
            return
        }
        let stored = try await client.modelProviders.listModels(providerID: seeded.provider.id).first?.capabilities
        #expect(stored == applied.capabilities)
        #expect(vm.enabledModels.first?.capabilities == stored)
    }

    // MARK: - Profiles

    @Test("picker order is favourites first, then by name ignoring case")
    func profilesSortedForPicker() throws {
        let vm = ProfilesViewModel(client: try deadClient())
        vm.profiles = [
            PsmithProfile(id: "1", name: "zebra"),
            PsmithProfile(id: "2", name: "Apple"),
            PsmithProfile(id: "3", name: "mango", favorite: true),
            PsmithProfile(id: "4", name: "banana"),
            PsmithProfile(id: "5", name: "Cherry", favorite: true),
        ]
        #expect(vm.sortedForPicker.map(\.name) == ["Cherry", "mango", "Apple", "banana", "zebra"])
    }

    @Test("profiles: failures surface in `error` and leave state alone")
    func profilesOffline() async throws {
        let vm = ProfilesViewModel(client: try deadClient())
        vm.profiles = [PsmithProfile(id: "1", name: "Kept")]
        vm.selectedID = "1"

        await vm.loadUserPluginSettings()
        #expect(vm.error != nil)
        #expect(!vm.userPluginSettingsLoaded)
        vm.error = nil
        await vm.loadPlugins(forProfileID: "1")
        #expect(vm.error != nil)
        #expect(vm.profilePlugins["1"] == nil)

        vm.error = nil
        await vm.exportProfile(id: "1")
        #expect(vm.error != nil)
        #expect(vm.pendingExport == nil)
        #expect(!vm.isSharing)

        vm.error = nil
        await vm.previewImport(payload: Data("{}".utf8))
        #expect(vm.error != nil)
        #expect(vm.pendingImport == nil && vm.pendingImportPayload == nil)

        // Nothing previewed: confirm does nothing at all.
        vm.error = nil
        await vm.confirmImport()
        #expect(vm.error == nil)

        await vm.deleteSelected()
        #expect(vm.error != nil)
        #expect(vm.profiles.map(\.id) == ["1"])
        #expect(vm.selectedID == "1")
        #expect(!vm.isDeleting)

        await #expect(throws: (any Error).self) {
            try await vm.upsertUserPluginSettings(pluginName: "imagegen", config: Data("{}".utf8))
        }
        #expect(vm.globalSettings(for: "imagegen").config.isEmpty)
        #expect(vm.globalSettings(for: "imagegen").pluginName == "imagegen")
    }

    @Test("export, preview, confirm: a profile travels to another account and lands selected")
    func profileSharingRoundTrip() async throws {
        let (source, _) = try await TestSession.freshUser(server: server, usernamePrefix: "gap-export")
        var patch = Fixtures.minimalProfilePatch(name: "Travelling profile")
        patch.systemMessage = "Be brief."
        let original = try await source.profiles.create(patch)
        let exporter = ProfilesViewModel(client: source)
        await exporter.exportProfile(id: original.id)
        #expect(exporter.error == nil)
        let export = try #require(exporter.pendingExport)
        #expect(!export.payload.isEmpty)
        #expect(!export.suggestedFilename.isEmpty)

        let (dest, _) = try await TestSession.freshUser(server: server, usernamePrefix: "gap-import")
        let importer = ProfilesViewModel(client: dest)
        await importer.load()
        let before = importer.profiles.count

        await importer.previewImport(payload: export.payload)
        #expect(importer.error == nil)
        #expect(importer.detailMode == .importing)
        #expect(importer.pendingImportPayload == export.payload)
        let preview = try #require(importer.pendingImport)
        #expect(preview.warnings.isEmpty)
        #expect(preview.renamed.isEmpty)
        // A preview writes nothing.
        #expect(try await dest.profiles.list().count == before)

        importer.cancelImport()
        #expect(importer.pendingImport == nil && importer.pendingImportPayload == nil)
        #expect(importer.detailMode == .viewing)
        await importer.confirmImport()
        #expect(try await dest.profiles.list().count == before)

        await importer.previewImport(payload: export.payload)
        await importer.confirmImport()
        #expect(importer.error == nil)
        #expect(importer.pendingImport == nil && importer.pendingImportPayload == nil)
        #expect(importer.detailMode == .viewing)
        let imported = try #require(importer.profiles.first { $0.name == "Travelling profile" })
        #expect(importer.selectedID == imported.id)
        #expect(imported.systemMessage == "Be brief.")
        #expect(try await dest.profiles.list().count == before + 1)
    }

    @Test("a payload that isn't a profile bundle is refused at preview, and confirm of a bad payload reports")
    func profileImportRefused() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "gap-import-bad")
        let vm = ProfilesViewModel(client: client)
        await vm.previewImport(payload: Data("not a bundle".utf8))
        #expect(vm.error != nil)
        #expect(vm.pendingImport == nil)
        #expect(vm.detailMode != .importing)

        vm.error = nil
        vm.pendingImportPayload = Data("not a bundle".utf8)
        await vm.confirmImport()
        #expect(vm.error != nil)
        #expect(!vm.isSharing)
    }

    @Test("global plugin settings save, read back, and default to empty for an unset plugin")
    func userPluginSettings() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "gap-plugset")
        let vm = ProfilesViewModel(client: client)
        await vm.loadPluginTypes()
        let withGlobal = try #require(vm.pluginTypes.first { !$0.globalConfigFields.isEmpty })
        #expect(withGlobal.profileScopedConfigFields.count + withGlobal.globalConfigFields.count == withGlobal.configFields.count)

        await vm.loadUserPluginSettings()
        #expect(vm.userPluginSettingsLoaded)
        #expect(vm.globalSettings(for: withGlobal.name).config.isEmpty)

        try await vm.upsertUserPluginSettings(pluginName: withGlobal.name, config: Data("{}".utf8))
        #expect(vm.userPluginSettings[withGlobal.name] != nil)
        let fresh = ProfilesViewModel(client: client)
        await fresh.loadUserPluginSettings()
        #expect(fresh.userPluginSettings[withGlobal.name]?.pluginName == withGlobal.name)

        await #expect(throws: (any Error).self) {
            try await vm.upsertUserPluginSettings(pluginName: "no_such_plugin", config: Data("{}".utf8))
        }
    }

    // MARK: - Conversations list

    @Test("rename updates the row in place; the archive loads, restores and deletes on its own list")
    func renameAndArchive() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "gap-convs")
        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        let keep = try await client.conversations.create(profileID: seeded.profile.id, title: "Keep")
        let stash = try await client.conversations.create(profileID: seeded.profile.id, title: "Stash")
        let doomed = try await client.conversations.create(profileID: seeded.profile.id, title: "Doomed")

        let model = ConversationsModel(client: client)
        #expect(model.clientRef === client)
        await model.refresh()
        #expect(Set(model.conversations.map(\.id)) == [keep.id, stash.id, doomed.id])

        await model.rename(id: keep.id, title: "Kept, renamed")
        #expect(model.conversations.first { $0.id == keep.id }?.title == "Kept, renamed")
        #expect(try await client.conversations.get(id: keep.id).0.title == "Kept, renamed")
        await model.rename(id: UUID().uuidString, title: "nobody")
        #expect(model.loadError != nil)
        model.loadError = nil

        await model.archive(stash.id)
        await model.archive(doomed.id)
        #expect(model.conversations.map(\.id) == [keep.id])
        #expect(model.archivedConversations.isEmpty)

        await model.loadArchived()
        #expect(!model.archivedLoading)
        #expect(Set(model.archivedConversations.map(\.id)) == [stash.id, doomed.id])
        #expect(model.archivedNextPageToken == nil)
        await model.loadMoreArchived()
        #expect(model.archivedConversations.count == 2)

        await model.unarchive(stash.id)
        #expect(model.archivedConversations.map(\.id) == [doomed.id])
        #expect(Set(model.conversations.map(\.id)) == [keep.id, stash.id])

        model.selectedID = doomed.id
        await model.deleteArchived(doomed.id)
        #expect(model.archivedConversations.isEmpty)
        #expect(model.selectedID == nil)
        await #expect(throws: PsmithError.self) { _ = try await client.conversations.get(id: doomed.id) }

        await model.unarchive(UUID().uuidString)
        #expect(model.loadError != nil)
        model.loadError = nil
        await model.deleteArchived(UUID().uuidString)
        #expect(model.loadError != nil)
    }

    @Test("the archive pages: load more appends the next page without repeats")
    func archivePaging() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "gap-archpage")
        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        var ids: Set<String> = []
        for i in 0..<53 {
            let c = try await client.conversations.create(profileID: seeded.profile.id, title: "A\(i)")
            try await client.conversations.archive(id: c.id)
            ids.insert(c.id)
        }
        let model = ConversationsModel(client: client)
        await model.loadArchived()
        #expect(model.archivedConversations.count == 50)
        #expect(model.archivedNextPageToken != nil)
        await model.loadMoreArchived()
        #expect(model.archivedConversations.count == 53)
        #expect(Set(model.archivedConversations.map(\.id)) == ids)
        #expect(model.archivedNextPageToken == nil)
    }

    @Test("refreshSoon coalesces a burst into one refresh a beat later")
    func refreshSoon() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "gap-soon")
        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        let model = ConversationsModel(client: client)
        await model.refresh()
        #expect(model.conversations.isEmpty)

        let made = try await client.conversations.create(profileID: seeded.profile.id, title: "Arrived by push")
        model.refreshSoon()
        model.refreshSoon()
        model.refreshSoon()
        // Debounced: nothing yet.
        #expect(model.conversations.isEmpty)
        await waitUntil { model.conversations.map(\.id) == [made.id] }
        #expect(model.conversations.map(\.id) == [made.id])

        // The debounce slot is free again for the next burst.
        let second = try await client.conversations.create(profileID: seeded.profile.id, title: "Second")
        model.refreshSoon()
        await waitUntil { model.conversations.count == 2 }
        #expect(Set(model.conversations.map(\.id)) == [made.id, second.id])
    }

    @Test("conversations list: an unreachable server reports on load, archive load and rename")
    func conversationsOffline() async throws {
        let model = ConversationsModel(client: try deadClient())
        await model.loadArchived()
        #expect(model.loadError != nil)
        #expect(!model.archivedLoading)
        model.loadError = nil
        await model.loadMoreArchived()
        #expect(model.loadError == nil)
        await model.rename(id: "x", title: "y")
        #expect(model.loadError != nil)
    }
}
