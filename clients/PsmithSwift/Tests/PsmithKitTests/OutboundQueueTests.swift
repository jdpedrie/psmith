import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// OutboundQueue: persistence, per-conversation views, and the drain
/// against a live psmithd.
@Suite("Outbound queue", .serialized)
@MainActor
struct OutboundQueueTests {
    let server: TestPsmithdServer
    let defaults: UserDefaults
    let suiteName: String

    init() throws {
        self.server = try TestPsmithdServer.shared()
        suiteName = "psmith-outbound-tests-\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suiteName)!
    }

    func cleanup() { defaults.removePersistentDomain(forName: suiteName) }

    func entry(_ conversationID: String, _ content: String, facts: [PsmithDeviceFact] = []) -> OutboundQueueEntry {
        OutboundQueueEntry(
            conversationID: conversationID, content: content,
            providerID: nil, modelID: nil, parentMessageID: nil,
            attachmentFileIDs: [], deviceFacts: facts
        )
    }

    @Test("enqueue and remove persist, notify, and survive a relaunch")
    func persistence() async throws {
        defer { cleanup() }
        let queue = OutboundQueue(userDefaults: defaults, storageKey: "q")
        #expect(queue.isEmpty)

        let notified = Flag()
        let token = NotificationCenter.default.addObserver(
            forName: OutboundQueue.didChangeNotification, object: queue, queue: nil
        ) { _ in notified.set() }
        defer { NotificationCenter.default.removeObserver(token) }

        let when = Date(timeIntervalSince1970: 1_767_323_045)
        let first = OutboundQueueEntry(
            id: "e1", conversationID: "c1", content: "one",
            providerID: "p", modelID: "m", parentMessageID: "parent",
            attachmentFileIDs: ["f1", "f2"],
            deviceFacts: [
                PsmithDeviceFact(key: .locale, value: "en_GB"),
                PsmithDeviceFact(key: .timezone, value: "Europe/London"),
                PsmithDeviceFact(key: .platform, value: "ios"),
                PsmithDeviceFact(key: .locationCity, value: "Leeds"),
                PsmithDeviceFact(key: .locationCoords, value: "53.8,-1.5"),
            ],
            queuedAt: when
        )
        queue.enqueue(first)
        queue.enqueue(entry("c2", "two"))
        queue.enqueue(entry("c1", "three"))
        #expect(notified.count == 3)
        #expect(!queue.isEmpty)
        #expect(queue.entries(forConversation: "c1").map(\.content) == ["one", "three"])
        #expect(queue.entries(forConversation: "nobody").isEmpty)

        let relaunched = OutboundQueue(userDefaults: defaults, storageKey: "q")
        // Dates are stored to the second, so compare identity and order.
        #expect(relaunched.entries.map(\.id) == queue.entries.map(\.id))
        #expect(relaunched.entries.first == first)
        #expect(relaunched.entries.first?.queuedAt == when)

        queue.remove(id: "e1")
        #expect(notified.count == 4)
        #expect(queue.entries.map(\.content) == ["two", "three"])
        #expect(OutboundQueue(userDefaults: defaults, storageKey: "q").entries.map(\.content) == ["two", "three"])

        #expect(OutboundQueue(userDefaults: defaults, storageKey: "another-key").isEmpty)
    }

    @Test("stored bytes that aren't a queue load as empty")
    func corruptStore() {
        defer { cleanup() }
        defaults.set(Data("not json".utf8), forKey: "q")
        #expect(OutboundQueue(userDefaults: defaults, storageKey: "q").isEmpty)
    }

    @Test("device facts encode under stable string keys and refuse unknown ones")
    func deviceFactCoding() throws {
        let expected: [(PsmithDeviceFactKey, String)] = [
            (.locale, "locale"), (.timezone, "timezone"), (.platform, "platform"),
            (.locationCity, "location_city"), (.locationCoords, "location_coords"),
        ]
        #expect(expected.count == PsmithDeviceFactKey.allCases.count)
        for (key, raw) in expected {
            #expect(key.rawString == raw)
            #expect(PsmithDeviceFactKey(rawString: raw) == key)
            let data = try JSONEncoder().encode(PsmithDeviceFact(key: key, value: "v"))
            let obj = try JSONSerialization.jsonObject(with: data) as? [String: String]
            #expect(obj == ["key": raw, "value": "v"])
            #expect(try JSONDecoder().decode(PsmithDeviceFact.self, from: data) == PsmithDeviceFact(key: key, value: "v"))
        }
        #expect(PsmithDeviceFactKey(rawString: "shoe_size") == nil)
        #expect(throws: DecodingError.self) {
            _ = try JSONDecoder().decode(PsmithDeviceFact.self, from: Data(#"{"key":"shoe_size","value":"9"}"#.utf8))
        }
    }

    @Test("drain sends in order, stops at the first failure and keeps the rest")
    func drain() async throws {
        defer { cleanup() }
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "oq-drain")
        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        let a = try await client.conversations.create(profileID: seeded.profile.id, title: "A")
        let b = try await client.conversations.create(profileID: seeded.profile.id, title: "B")

        let queue = OutboundQueue(userDefaults: defaults, storageKey: "q")
        queue.enqueue(entry(a.id, "queued for A", facts: [PsmithDeviceFact(key: .platform, value: "test")]))
        queue.enqueue(entry(UUID().uuidString, "nowhere to go"))
        queue.enqueue(entry(b.id, "queued for B"))

        let result = await queue.drain(client: client)
        #expect(result.sent.map(\.content) == ["queued for A"])
        #expect(result.failed?.content == "nowhere to go")
        #expect(queue.entries.map(\.content) == ["nowhere to go", "queued for B"])
        #expect(OutboundQueue(userDefaults: defaults, storageKey: "q").entries.map(\.content)
            == ["nowhere to go", "queued for B"])

        let (_, ctxA) = try await client.conversations.get(id: a.id)
        let inA = try await client.conversations.listMessages(contextID: ctxA.id)
        #expect(inA.contains { $0.role == .user && $0.content == "queued for A" })
        let (_, ctxB) = try await client.conversations.get(id: b.id)
        let inB = try await client.conversations.listMessages(contextID: ctxB.id)
        #expect(!inB.contains { $0.content == "queued for B" })

        // The user drops the stuck one; the rest drains.
        queue.remove(id: try #require(result.failed).id)
        let second = await queue.drain(client: client)
        #expect(second.sent.map(\.content) == ["queued for B"])
        #expect(second.failed == nil)
        #expect(queue.isEmpty)
        #expect(OutboundQueue(userDefaults: defaults, storageKey: "q").isEmpty)

        let empty = await queue.drain(client: client)
        #expect(empty.sent.isEmpty && empty.failed == nil)
    }

    @Test("a drain started while one is running does nothing")
    func overlappingDrains() async throws {
        defer { cleanup() }
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "oq-overlap")
        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        let a = try await client.conversations.create(profileID: seeded.profile.id, title: "A")

        let queue = OutboundQueue(userDefaults: defaults, storageKey: "q")
        queue.enqueue(entry(a.id, "only once"))

        async let first = queue.drain(client: client)
        async let second = queue.drain(client: client)
        let results = await [first, second]
        #expect(results.flatMap(\.sent).map(\.content) == ["only once"])
        #expect(results.allSatisfy { $0.failed == nil })

        let (_, ctx) = try await client.conversations.get(id: a.id)
        let messages = try await client.conversations.listMessages(contextID: ctx.id)
        #expect(messages.filter { $0.content == "only once" }.count == 1)
    }

    @Test("drain against an unreachable server fails the first entry and keeps everything")
    func drainOffline() async throws {
        defer { cleanup() }
        let port = try pickFreePort()
        let offline = PsmithClient(
            host: URL(string: "http://127.0.0.1:\(port)")!,
            tokenStore: InMemoryTokenStore(initial: "t"),
            authState: AuthState()
        )
        let queue = OutboundQueue(userDefaults: defaults, storageKey: "q")
        queue.enqueue(entry("c", "one"))
        queue.enqueue(entry("c", "two"))
        let result = await queue.drain(client: offline)
        #expect(result.sent.isEmpty)
        #expect(result.failed?.content == "one")
        #expect(queue.entries.map(\.content) == ["one", "two"])
    }
}
