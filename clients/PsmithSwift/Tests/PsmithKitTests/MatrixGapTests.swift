import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// Rows of the Layer 1 matrix in docs/testing-plan.md whose existing
/// tests stopped short of the behaviour the row names.
@Suite("Testing-plan matrix gaps", .serialized)
@MainActor
struct MatrixGapTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    @Test("login records the client label on the session")
    func loginClientLabel() async throws {
        let admin = try await TestSession.adminHandle(server: server)
        let username = "mx-label-\(UUID().uuidString.prefix(8))".lowercased()
        var req = Psmith_V1_CreateUserRequest()
        req.username = username
        req.password = "label-password"
        let created = await admin.rawAuthClient.createUser(request: req, headers: [:])
        if created.message == nil, let err = created.error { throw PsmithError.from(err) }

        let client = await TestSession.makeClient(server: server)
        let user = try await client.auth.login(username: username, password: "label-password", clientLabel: "Kitchen iPad")
        let plain = await TestSession.makeClient(server: server)
        _ = try await plain.auth.login(username: username, password: "label-password")

        let labels = try server.sql(
            "SELECT coalesce(client_label, '<none>') FROM sessions WHERE user_id = '\(user.id)' ORDER BY client_label NULLS LAST;")
        #expect(labels.contains("Kitchen iPad"))
        #expect(labels.contains("<none>"))
    }

    @Test("a provider and model override on send is what the reply records")
    func sendOverrideRecorded() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "mx-override")
        let second = try await Fixtures.seedFakeProvider(client: rig.client, label: "Second")
        defer { second.fake.stop() }
        _ = try await rig.client.modelProviders.enableModels(providerID: second.provider.id, modelIDs: ["fake-model-1"])

        let (_, run) = try await rig.client.conversations.sendMessage(
            conversationID: rig.conversation.id, content: "to the second",
            providerID: second.provider.id, modelID: "fake-model-1")
        for await event in rig.client.streams.subscribe(streamRunID: run.id) {
            if case .terminal = event { break }
        }
        let messages = try await rig.client.conversations.listMessages(contextID: rig.conversation.activeContextID)
        let reply = try #require(messages.last { $0.role == .assistant })
        #expect(reply.providerID == second.provider.id)
        #expect(reply.modelID == "fake-model-1")
        #expect(second.fake.recordedChatRequests().count == 1)
        #expect(rig.fake.recordedChatRequests().isEmpty)
    }

    @Test("a conversation's temperature override is the temperature sent upstream")
    func temperatureOnTheWire() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "mx-temp")
        _ = try await rig.client.modelProviders.updateProviderDefaultSettings(
            providerID: rig.provider.id, settings: PsmithCallSettings(temperature: 0.9, topP: 0.5))
        await rig.vm.load()
        await rig.send("provider default")
        func lastBody() throws -> [String: Any] {
            let data = try #require(rig.fake.lastChatRequest())
            return try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        }
        var body = try lastBody()
        #expect(body["temperature"] as? Double == 0.9)
        #expect(body["top_p"] as? Double == 0.5)

        await rig.vm.prepareSettingsView()
        rig.vm.conversationCallSettingsDraft = PsmithCallSettings(temperature: 0.25)
        await rig.vm.saveCallSettings()
        await rig.send("conversation override")
        body = try lastBody()
        #expect(body["temperature"] as? Double == 0.25)
        // The layer below still supplies what the override leaves unset.
        #expect(body["top_p"] as? Double == 0.5)
    }

    @Test("deleting a message alone keeps its replies; cascading takes them too")
    func deleteMessageDescendants() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "mx-delete")
        await rig.vm.load()
        await rig.send("one")
        await rig.send("two")
        let chain = try await rig.client.conversations.listMessages(contextID: rig.conversation.activeContextID)
        let users = chain.filter { $0.role == .user }
        let replies = chain.filter { $0.role == .assistant }
        try #require(users.count == 2 && replies.count == 2)

        try await rig.client.conversations.deleteMessage(id: users[1].id, cascade: false)
        var tree = try await rig.client.conversations.listMessages(contextID: rig.conversation.activeContextID, fullTree: true)
        #expect(!tree.contains { $0.id == users[1].id })
        #expect(tree.contains { $0.id == replies[1].id })
        #expect(tree.contains { $0.id == users[0].id })

        try await rig.client.conversations.deleteMessage(id: users[0].id, cascade: true)
        tree = try await rig.client.conversations.listMessages(contextID: rig.conversation.activeContextID, fullTree: true)
        #expect(!tree.contains { $0.id == users[0].id })
        #expect(!tree.contains { $0.id == replies[0].id })
        #expect(!tree.contains { $0.id == replies[1].id })
    }

    @Test("contexts list oldest first with each one's own running cost")
    func listContextsOrderAndCost() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "mx-contexts")
        try await Fixtures.priceModel(
            client: rig.client, providerID: rig.provider.id, modelID: rig.model.modelID,
            inputPerMillion: 1_000_000, outputPerMillion: 1_000_000)
        rig.fake.setUsage(promptTokens: 2, completionTokens: 1)
        await rig.vm.load()
        await rig.send("in the first")
        let first = try #require(rig.vm.activeContext?.id)
        await rig.vm.createContextManual(initialUserMessage: "start of the second", mode: .replace)
        let second = try #require(rig.vm.activeContext?.id)

        let contexts = try await rig.client.conversations.listContexts(conversationID: rig.conversation.id)
        #expect(Set(contexts.map(\.id)) == [first, second])
        #expect(contexts.sorted { $0.createdAt < $1.createdAt }.map(\.id) == [first, second])
        #expect(abs((contexts.first { $0.id == first }?.cumulativeCostUsd ?? 0) - 3) < 0.0001)
        #expect(contexts.first { $0.id == second }?.cumulativeCostUsd == 0)
        #expect(contexts.first { $0.id == second }?.parentContextID == nil || contexts.first { $0.id == second }?.parentContextID == first)
    }
}
