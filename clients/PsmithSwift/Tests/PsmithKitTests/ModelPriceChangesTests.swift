import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// The price-change notes (ADR-0023) against a live server. The server's
/// refresher writes the rows on a 12-hour schedule; here they are put in
/// place with SQL, which is the only way to have one on demand.
@Suite("Model price changes", .serialized)
@MainActor
struct ModelPriceChangesTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    /// One change for `user`'s provider: input 15 to 12, output 75 to 60,
    /// cache prices untouched.
    func insertChange(userID: String, providerID: String, model: String = "claude-opus", name: String = "Claude Opus") throws {
        try server.sql("""
            INSERT INTO model_price_changes (id, user_id, user_model_provider_id, model_id, display_name,
                old_input_per_million, old_output_per_million, old_cache_read_per_million,
                new_input_per_million, new_output_per_million, new_cache_read_per_million)
            VALUES (gen_random_uuid(), '\(userID)', '\(providerID)', '\(model)', '\(name)', 15, 75, 1.5, 12, 60, 1.5);
            """)
    }

    @Test("the repository lists the caller's changes and a dismissal removes one for good")
    func listAndDismiss() async throws {
        let (client, user) = try await TestSession.freshUser(server: server, usernamePrefix: "price")
        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        #expect(try await client.modelProviders.listModelPriceChanges().isEmpty)

        try insertChange(userID: user.id, providerID: seeded.provider.id)
        let changes = try await client.modelProviders.listModelPriceChanges()
        #expect(changes.count == 1)
        let c = try #require(changes.first)
        #expect(c.displayName == "Claude Opus")
        #expect(c.modelID == "claude-opus")
        #expect(c.providerID == seeded.provider.id)
        #expect(c.oldPricing.inputPerMillion == 15)
        #expect(c.newPricing.inputPerMillion == 12)
        #expect(c.newPricing.cacheWritePerMillion == nil)
        #expect(c.lines == ["Input $15 → $12 per 1M tokens", "Output $75 → $60 per 1M tokens"])

        try await client.modelProviders.dismissModelPriceChange(id: c.id)
        #expect(try await client.modelProviders.listModelPriceChanges().isEmpty)
        // Already dismissed is an error the caller sees, not a silent success.
        await #expect(throws: PsmithError.self) {
            try await client.modelProviders.dismissModelPriceChange(id: c.id)
        }
    }

    @Test("one user's changes are invisible to another, who can't dismiss them")
    func perUser() async throws {
        let (alice, aliceUser) = try await TestSession.freshUser(server: server, usernamePrefix: "price-a")
        let seeded = try await Fixtures.seedReadyToChat(client: alice)
        defer { seeded.fake.stop() }
        let (bob, _) = try await TestSession.freshUser(server: server, usernamePrefix: "price-b")
        try insertChange(userID: aliceUser.id, providerID: seeded.provider.id)
        let id = try #require(try await alice.modelProviders.listModelPriceChanges().first?.id)

        #expect(try await bob.modelProviders.listModelPriceChanges().isEmpty)
        await #expect(throws: PsmithError.self) {
            try await bob.modelProviders.dismissModelPriceChange(id: id)
        }
        #expect(try await alice.modelProviders.listModelPriceChanges().count == 1)
    }

    @Test("the model loads the notes, drops a dismissed one at once, and tells the server")
    func modelLoadsAndDismisses() async throws {
        let (client, user) = try await TestSession.freshUser(server: server, usernamePrefix: "price-m")
        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        try insertChange(userID: user.id, providerID: seeded.provider.id, model: "one", name: "Model One")
        try insertChange(userID: user.id, providerID: seeded.provider.id, model: "two", name: "Model Two")

        let model = ModelPriceChangesModel(repository: client.modelProviders)
        #expect(model.changes.isEmpty)
        await model.load()
        #expect(Set(model.changes.map(\.displayName)) == ["Model One", "Model Two"])
        #expect(model.loadError == nil)

        let one = try #require(model.changes.first { $0.modelID == "one" })
        await model.dismiss(one)
        #expect(model.changes.map(\.modelID) == ["two"])
        #expect(try await client.modelProviders.listModelPriceChanges().map(\.modelID) == ["two"])
    }

    @Test("a dismissal the server refuses puts the note back and says why")
    func dismissFailureRestores() async throws {
        let (client, user) = try await TestSession.freshUser(server: server, usernamePrefix: "price-f")
        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        try insertChange(userID: user.id, providerID: seeded.provider.id)
        let model = ModelPriceChangesModel(repository: client.modelProviders)
        await model.load()
        let note = try #require(model.changes.first)
        // Gone on the server before this device hears of it.
        try server.sql("DELETE FROM model_price_changes WHERE id = '\(note.id)';")
        await model.dismiss(note)
        #expect(model.changes.map(\.id) == [note.id])
        #expect(model.dismissError != nil)
        // The next load is the truth.
        await model.load()
        #expect(model.changes.isEmpty)
    }
}

@Suite("Model price change wording")
struct ModelPriceChangeWordingTests {
    func change(old: PsmithModelPricing, new: PsmithModelPricing) -> PsmithModelPriceChange {
        PsmithModelPriceChange(id: "c", providerID: "p", modelID: "m", displayName: "M", oldPricing: old, newPricing: new, changedAt: .distantPast)
    }

    func price(_ i: Double?, _ o: Double?, _ r: Double? = nil, _ w: Double? = nil) -> PsmithModelPricing {
        PsmithModelPricing(inputPerMillion: i, outputPerMillion: o, cacheReadPerMillion: r, cacheWritePerMillion: w)
    }

    @Test("only the prices that moved get a line, in a fixed order")
    func onlyWhatMoved() {
        #expect(change(old: price(3, 15, 0.3, 3.75), new: price(3, 12, 0.3, 3)).lines
            == ["Output $15 → $12 per 1M tokens", "Cache write $3.75 → $3 per 1M tokens"])
        #expect(change(old: price(3, 15), new: price(3, 15)).lines.isEmpty)
    }

    @Test("cents show when they matter, and a price that appears or goes away says so")
    func amounts() {
        #expect(change(old: price(0.25, 1.25), new: price(0.3, 1.5)).lines
            == ["Input $0.25 → $0.30 per 1M tokens", "Output $1.25 → $1.50 per 1M tokens"])
        #expect(change(old: price(nil, 15), new: price(3, 15)).lines == ["Input none → $3 per 1M tokens"])
        #expect(change(old: price(3, 15, 0.3), new: price(3, 15, nil)).lines == ["Cache read $0.30 → none per 1M tokens"])
        #expect(change(old: price(0.075, 1), new: price(0.0375, 1)).lines == ["Input $0.075 → $0.0375 per 1M tokens"])
    }
}
