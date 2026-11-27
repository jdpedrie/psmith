import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// Layer 1 tests for `EmbedderViewModel` — drafts, isDirty, save,
/// delete, test/listTypes-driven secondary state. Runs against a
/// fresh psmithd per case so the saved-snapshot shape is real, not
/// stubbed.
@Suite("EmbedderViewModel", .serialized)
@MainActor
struct EmbedderViewModelTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    @Test("load on fresh user populates defaults + availableTypes")
    func loadDefaults() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-load")
        let vm = EmbedderViewModel(client: client)
        await vm.load()

        #expect(vm.didLoad)
        // GetEmbedderConfig always returns a config (NotFound is
        // collapsed server-side into a default shape so the form
        // never has to special-case absence). saved reflects that.
        #expect(vm.saved?.apiKeySet == false)
        #expect(vm.saved?.enabled == false)
        #expect(vm.typeDraft == "openai")
        #expect(vm.baseURLDraft == "http://localhost:11434/v1")
        #expect(vm.modelDraft == "nomic-embed-text")
        #expect(vm.dimensionsDraft == 768)
        #expect(vm.enabledDraft == false)
        // listTypes fetched the registered driver set.
        #expect(vm.availableTypes.contains("openai"))
    }

    @Test("isDirty stays false at default state")
    func isDirtyAtDefaults() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-dirty-d")
        let vm = EmbedderViewModel(client: client)
        await vm.load()
        #expect(vm.isDirty == false)
    }

    @Test("isDirty flips true after editing a field")
    func isDirtyAfterEdit() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-dirty-e")
        let vm = EmbedderViewModel(client: client)
        await vm.load()
        vm.modelDraft = "text-embedding-3-small"
        #expect(vm.isDirty == true)
    }

    @Test("isDirty stays false after save matches new server state")
    func isDirtyClearsAfterSave() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-save")
        let vm = EmbedderViewModel(client: client)
        await vm.load()

        vm.baseURLDraft = "https://api.openai.com/v1"
        vm.modelDraft = "text-embedding-3-small"
        vm.dimensionsDraft = 768
        vm.apiKeyDraft = "sk-test"
        vm.enabledDraft = true
        #expect(vm.isDirty == true)

        let ok = await vm.save()
        #expect(ok == true)
        #expect(vm.isDirty == false)
        #expect(vm.apiKeyDraft.isEmpty) // write buffer clears after save
        #expect(vm.saved != nil)
        #expect(vm.saved?.apiKeySet == true)
        #expect(vm.saved?.enabled == true)
        #expect(vm.saved?.dimensions == 768)
    }

    @Test("discardChanges resets drafts to saved snapshot")
    func discardResetsToSaved() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-disc-s")
        let vm = EmbedderViewModel(client: client)
        await vm.load()
        vm.modelDraft = "text-embedding-3-small"
        vm.dimensionsDraft = 768
        vm.apiKeyDraft = "sk-test"
        _ = await vm.save()

        // Mutate again then discard.
        vm.modelDraft = "scrap"
        vm.dimensionsDraft = 9999
        vm.apiKeyDraft = "should-clear-on-discard"
        vm.discardChanges()

        #expect(vm.modelDraft == "text-embedding-3-small")
        #expect(vm.dimensionsDraft == 768)
        #expect(vm.apiKeyDraft.isEmpty)
        #expect(vm.isDirty == false)
    }

    @Test("discardChanges with no saved row resets to defaults")
    func discardWithoutSavedResetsToDefaults() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-disc-d")
        let vm = EmbedderViewModel(client: client)
        await vm.load()
        vm.modelDraft = "mucked-up"
        vm.dimensionsDraft = 4096
        vm.enabledDraft = true
        vm.discardChanges()
        #expect(vm.modelDraft == "nomic-embed-text")
        #expect(vm.dimensionsDraft == 768)
        #expect(vm.enabledDraft == false)
    }

    @Test("delete clears saved + drafts revert to defaults")
    func deleteClears() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-del")
        let vm = EmbedderViewModel(client: client)
        await vm.load()
        vm.apiKeyDraft = "sk-test"
        vm.enabledDraft = true
        let ok = await vm.save()
        #expect(ok == true, "save failed: \(vm.saveError ?? "<nil>")")
        #expect(vm.saved != nil)

        await vm.delete()
        #expect(vm.saved == nil)
        #expect(vm.modelDraft == "nomic-embed-text")
        #expect(vm.dimensionsDraft == 768)
        #expect(vm.apiKeyDraft.isEmpty)
        #expect(vm.enabledDraft == false)
    }

    @Test("save with empty apiKeyDraft preserves existing key (tri-state nil)")
    func saveEmptyKeyPreserves() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-tri")
        let vm = EmbedderViewModel(client: client)
        await vm.load()
        vm.apiKeyDraft = "sk-keep"
        _ = await vm.save()
        #expect(vm.saved?.apiKeySet == true)

        // Second save: change something else but leave apiKeyDraft empty.
        vm.modelDraft = "text-embedding-3-large"
        vm.dimensionsDraft = 3072
        #expect(vm.apiKeyDraft.isEmpty) // sanity
        _ = await vm.save()
        // Key should still be set on server (we sent nil).
        #expect(vm.saved?.apiKeySet == true)
        #expect(vm.saved?.model == "text-embedding-3-large")
        #expect(vm.saved?.dimensions == 3072)
    }

    @Test("save keeps the dimension the user picked")
    func saveAtAnotherDimension() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-dim")
        let vm = EmbedderViewModel(client: client)
        await vm.load()
        vm.baseURLDraft = "https://api.openai.com/v1"
        vm.modelDraft = "text-embedding-3-small"
        vm.dimensionsDraft = 1536
        let ok = await vm.save()
        #expect(ok, "save failed: \(vm.saveError ?? "<nil>")")
        #expect(vm.saved?.dimensions == 1536)

        // A second view model reads it back from the server.
        let reread = EmbedderViewModel(client: client)
        await reread.load()
        #expect(reread.dimensionsDraft == 1536)
    }

    @Test("save refuses a dimension out of range and says what the range is")
    func saveOutOfRangeDimension() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-range")
        let vm = EmbedderViewModel(client: client)
        await vm.load()
        vm.dimensionsDraft = 8193
        let ok = await vm.save()
        #expect(!ok)
        #expect(vm.saveError?.contains("between 1 and 8192") == true, "saveError: \(vm.saveError ?? "<nil>")")
        #expect(try await client.embedder.get().dimensions == 768)
    }

    // MARK: - Stored embeddings

    private func waitFor(
        deadlineSeconds: Double,
        _ predicate: @MainActor () async -> Bool
    ) async -> Bool {
        let limit = Date().addingTimeInterval(deadlineSeconds)
        while Date() < limit {
            if await predicate() { return true }
            try? await Task.sleep(nanoseconds: 200_000_000)
        }
        return false
    }

    /// A user with one finished turn (a user message and an assistant
    /// reply) and an embedder pointed at the same fake, saved before the
    /// turn so the worker never sets the user aside as unconfigured.
    private func embeddedTurn(prefix: String, dimensions: Int32) async throws -> (PsmithClient, EmbedderViewModel, FakeProvider) {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: prefix)
        let seeded = try await Fixtures.seedReadyToChat(client: client, replyText: "the tide turns at noon")
        seeded.fake.setEmbeddingDimensions(Int(dimensions))

        let vm = EmbedderViewModel(client: client)
        await vm.load()
        vm.baseURLDraft = seeded.fake.baseURL.absoluteString
        vm.modelDraft = "fake-embed"
        vm.dimensionsDraft = dimensions
        vm.enabledDraft = true
        let saved = await vm.save()
        #expect(saved, "save failed: \(vm.saveError ?? "<nil>")")

        let conv = try await client.conversations.create(profileID: seeded.profile.id)
        let chat = ConversationViewModel(conversation: conv, client: client, hub: StreamHub(subscriber: client.streams), onTerminal: { }, localTitler: nil)
        await chat.load()
        chat.draft = "when does the tide turn"
        await chat.send()
        _ = await waitFor(deadlineSeconds: 15) { chat.streamRunID == nil && !chat.sending }

        // The worker sleeps up to 10 seconds between idle polls.
        let embedded = await waitFor(deadlineSeconds: 60) {
            await vm.refreshStats()
            return (vm.stats?.embeddedCount ?? 0) >= 2 && vm.stats?.unembeddedCount == 0
        }
        #expect(embedded, "worker never embedded the turn: \(String(describing: vm.stats))")
        return (client, vm, seeded.fake)
    }

    @Test("stats report embeddedCount once the worker has stored vectors, at a dimension other than 768")
    func statsCountEmbedded() async throws {
        // `fake` is held to the end: its listener closes when it is released.
        let (client, vm, fake) = try await embeddedTurn(prefix: "emb-stats", dimensions: 1536)
        let stats = try await client.embedder.stats()
        #expect(stats.embeddedCount >= 2)
        #expect(stats.unembeddedCount == 0)
        #expect(stats.workerActive)
        #expect(vm.stats == stats)

        let test = try await client.embedder.test()
        #expect(test.ok, "test failed: \(test.errorMessage)")
        #expect(fake.embeddedInputCount() >= 3)
    }

    @Test("the embed test names both numbers when the model's length is not the configured one")
    func testReportsDimensionMismatch() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "emb-mismatch")
        let fake = FakeProvider()
        try fake.start()
        fake.setEmbeddingDimensions(1024)
        _ = try await client.embedder.update(
            baseURL: fake.baseURL.absoluteString, model: "fake-embed", dimensions: 768, enabled: false
        )
        let result = try await client.embedder.test()
        #expect(!result.ok)
        #expect(result.errorMessage.contains("1024") && result.errorMessage.contains("768"), "message: \(result.errorMessage)")
    }

    @Test("deleteStoredEmbeddings clears the vectors, keeps the config, and the worker embeds again")
    func deleteStoredEmbeddingsRepository() async throws {
        let (client, _, fake) = try await embeddedTurn(prefix: "emb-wipe", dimensions: 768)
        let before = try await client.embedder.stats().embeddedCount
        let embeddedBefore = fake.embeddedInputCount()

        let cleared = try await client.embedder.deleteStoredEmbeddings()
        #expect(cleared == before)

        let cfg = try await client.embedder.get()
        #expect(cfg.enabled)
        #expect(cfg.model == "fake-embed")

        // Still enabled, so everything is embedded a second time.
        let refilled = await waitFor(deadlineSeconds: 60) {
            guard let s = try? await client.embedder.stats() else { return false }
            return s.embeddedCount == before && s.unembeddedCount == 0
        }
        #expect(refilled)
        #expect(fake.embeddedInputCount() >= embeddedBefore + Int(before))
    }

    @Test("view model: disable, then deleteStoredEmbeddings leaves nothing stored")
    func deleteStoredEmbeddingsViewModel() async throws {
        let (client, vm, fake) = try await embeddedTurn(prefix: "emb-wipe-vm", dimensions: 1024)
        defer { withExtendedLifetime(fake) {} }
        let before = vm.stats?.embeddedCount ?? 0

        vm.enabledDraft = false
        let saved = await vm.save()
        #expect(saved)

        #expect(vm.storedEmbeddingsCleared == nil)
        let ok = await vm.deleteStoredEmbeddings()
        #expect(ok, "delete failed: \(vm.saveError ?? "<nil>")")
        #expect(vm.storedEmbeddingsCleared == before)
        #expect(vm.deletingStoredEmbeddings == false)
        #expect(vm.stats?.embeddedCount == 0)
        #expect(vm.stats?.unembeddedCount == before)
        #expect(vm.stats?.workerActive == false)
        #expect(vm.saved?.enabled == false)
        #expect(vm.saved?.model == "fake-embed")

        let again = try await client.embedder.deleteStoredEmbeddings()
        #expect(again == 0)
    }
}
