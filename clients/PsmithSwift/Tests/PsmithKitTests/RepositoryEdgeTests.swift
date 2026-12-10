import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// Repository paths the per-repository suites don't reach: the plain
/// HTTP elicitation reply, file uploads and URLs, and the on-disk
/// token store.
@Suite("Repository edges", .serialized)
@MainActor
struct RepositoryEdgeTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    static func json(_ data: Data) -> [String: Any] {
        ((try? JSONSerialization.jsonObject(with: data)) as? [String: Any]) ?? [:]
    }

    // MARK: - Elicitations

    @Test("respond: sends the action, the content only on accept, and the bearer token")
    func elicitBodies() async throws {
        let recorder = RecordingHTTPServer()
        try recorder.start()
        defer { recorder.stop() }
        recorder.script(pathPrefix: "/conversations/", .init(status: "204 No Content"))
        let repo = ElicitationsRepository(host: recorder.baseURL, tokenStore: InMemoryTokenStore(initial: "tok"))
        let content = Data(#"{"api_key":"abc"}"#.utf8)

        try await repo.respond(conversationID: "c1", elicitationID: "e1", action: .accept, content: content)
        try await repo.respond(conversationID: "c1", elicitationID: "e2", action: .decline, content: content)
        try await repo.respond(conversationID: "c1", elicitationID: "e3", action: .cancel)
        try await repo.respond(conversationID: "c1", elicitationID: "e4", action: .accept, content: Data("not json".utf8))

        let reqs = recorder.requests(pathContaining: "/respond")
        try #require(reqs.count == 4)
        #expect(reqs[0].method == "POST")
        #expect(reqs[0].path == "/conversations/c1/elicitations/e1/respond")
        #expect(reqs[0].headers["authorization"] == "Bearer tok")
        #expect(reqs[0].headers["content-type"] == "application/json")
        #expect(Self.json(reqs[0].body)["action"] as? String == "accept")
        #expect((Self.json(reqs[0].body)["content"] as? [String: String]) == ["api_key": "abc"])
        #expect(Self.json(reqs[1].body)["action"] as? String == "decline")
        #expect(Self.json(reqs[1].body)["content"] == nil)
        #expect(String(decoding: reqs[2].body, as: UTF8.self) == #"{"action":"cancel"}"#)
        #expect(String(decoding: reqs[3].body, as: UTF8.self) == #"{"action":"accept"}"#)

        let anonymous = ElicitationsRepository(host: recorder.baseURL, tokenStore: InMemoryTokenStore())
        try await anonymous.respond(conversationID: "c1", elicitationID: "e5", action: .cancel)
        #expect(recorder.requests(pathContaining: "/e5/").first?.headers["authorization"] == nil)
    }

    @Test("respond: 401, 404 and other statuses map to their errors", arguments: [
        ("401 Unauthorized", "unauthorized"), ("404 Not Found", "notFound"), ("500 Internal Server Error", "server"),
    ])
    func elicitStatuses(status: String, expected: String) async throws {
        let recorder = RecordingHTTPServer()
        try recorder.start()
        defer { recorder.stop() }
        recorder.script(pathPrefix: "/conversations/", .init(status: status, body: Data("why".utf8)))
        let repo = ElicitationsRepository(host: recorder.baseURL, tokenStore: InMemoryTokenStore(initial: "t"))
        do {
            try await repo.respond(conversationID: "c", elicitationID: "e", action: .accept)
            Issue.record("expected an error")
        } catch PsmithElicitationError.unauthorized {
            #expect(expected == "unauthorized")
        } catch PsmithElicitationError.notFound {
            #expect(expected == "notFound")
        } catch PsmithElicitationError.serverError(let code, let body) {
            #expect(expected == "server")
            #expect(code == 500)
            #expect(body == "why")
        }
    }

    @Test("respond against psmithd: refused without a session, not found for an unknown conversation")
    func elicitLive() async throws {
        let anonymous = ElicitationsRepository(host: server.baseURL, tokenStore: InMemoryTokenStore())
        do {
            try await anonymous.respond(conversationID: UUID().uuidString, elicitationID: UUID().uuidString, action: .cancel)
            Issue.record("expected unauthorized")
        } catch PsmithElicitationError.unauthorized {}

        let user = try await signedInStore("elicit-live")
        let repo = ElicitationsRepository(host: server.baseURL, tokenStore: user.store)
        do {
            try await repo.respond(conversationID: UUID().uuidString, elicitationID: UUID().uuidString, action: .cancel)
            Issue.record("expected notFound")
        } catch PsmithElicitationError.notFound {}

        // The user's own conversation, but no such elicitation pending.
        let seeded = try await Fixtures.seedReadyToChat(client: user.client)
        defer { seeded.fake.stop() }
        let conv = try await user.client.conversations.create(profileID: seeded.profile.id)
        do {
            try await repo.respond(conversationID: conv.id, elicitationID: UUID().uuidString, action: .accept, content: Data("{}".utf8))
            Issue.record("expected notFound")
        } catch PsmithElicitationError.notFound {}
    }

    func signedInStore(_ prefix: String) async throws -> (client: PsmithClient, store: InMemoryTokenStore) {
        let admin = try await TestSession.adminHandle(server: server)
        let username = "\(prefix)-\(UUID().uuidString.prefix(8))".lowercased()
        let password = "p-\(UUID().uuidString.prefix(8))"
        var req = Psmith_V1_CreateUserRequest()
        req.username = username
        req.password = password
        let resp = await admin.rawAuthClient.createUser(request: req, headers: [:])
        if resp.message == nil, let err = resp.error { throw PsmithError.from(err) }
        let store = InMemoryTokenStore()
        let client = await TestSession.makeClient(server: server, tokenStore: store)
        _ = try await client.auth.login(username: username, password: password)
        return (client, store)
    }

    // MARK: - Files

    @Test("upload sends a multi-chunk file whole; list returns it; its URL serves the same bytes")
    func uploadListAndFetch() async throws {
        let user = try await signedInStore("files-up")
        // Three chunks and a bit, so the chunk loop runs more than once.
        let bytes = Data((0..<(FilesRepository.chunkSize * 3 + 123)).map { UInt8($0 % 253) })
        let file = try await user.client.files.upload(data: bytes, mimeType: "application/pdf", originalFilename: "big.pdf")
        #expect(file.sizeBytes == Int64(bytes.count))
        #expect(file.mimeType == "application/pdf")
        #expect(file.originalFilename == "big.pdf")
        #expect(file.sha256.count == 64)
        #expect(abs(file.createdAt.timeIntervalSinceNow) < 60)

        let unnamed = try await user.client.files.upload(data: Data("small".utf8), mimeType: "text/plain", originalFilename: "")
        #expect(unnamed.originalFilename == nil)

        let listed = try await user.client.files.list()
        #expect(Set(listed.map(\.id)) == [file.id, unnamed.id])
        #expect(listed.first { $0.id == file.id }?.sizeBytes == Int64(bytes.count))
        #expect(try await user.client.files.list(limit: 1).count == 1)

        let url = try await user.client.files.signedURL(fileID: file.id)
        #expect(url.host == server.baseURL.host)
        #expect(url.port == server.baseURL.port)
        let (fetched, response) = try await URLSession.shared.data(from: url)
        #expect((response as? HTTPURLResponse)?.statusCode == 200)
        #expect(fetched == bytes)
    }

    @Test("files: an unknown id, another user's file and no session are all refused")
    func fileRefusals() async throws {
        let owner = try await signedInStore("files-owner")
        let other = try await signedInStore("files-other")
        let file = try await owner.client.files.upload(data: Data("mine".utf8), mimeType: "text/plain", originalFilename: "a.txt")

        await #expect(throws: PsmithError.self) { _ = try await owner.client.files.signedURL(fileID: UUID().uuidString) }
        await #expect(throws: PsmithError.self) { _ = try await other.client.files.signedURL(fileID: file.id) }
        #expect(try await other.client.files.list().isEmpty)

        let anonymous = await TestSession.makeClient(server: server)
        await #expect(throws: PsmithError.self) {
            _ = try await anonymous.files.upload(data: Data("x".utf8), mimeType: "text/plain", originalFilename: nil)
        }
        await #expect(throws: PsmithError.self) { _ = try await anonymous.files.list() }
    }

    // MARK: - FileTokenStore

    @Test("the file token store saves privately, reads back, treats empty as none and clears")
    func fileTokenStore() throws {
        let dirName = "PsmithTests-\(UUID().uuidString)"
        let dir = try PsmithStorage.supportRoot().appendingPathComponent(dirName, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let store = try FileTokenStore(directoryName: dirName, filename: "session.token")
        let file = dir.appendingPathComponent("session.token")
        #expect(try store.load() == nil)
        try store.clear()

        try store.save("tok-1")
        #expect(try store.load() == "tok-1")
        let perms = try FileManager.default.attributesOfItem(atPath: file.path)[.posixPermissions] as? NSNumber
        #expect(perms?.int16Value == 0o600)
        // A second store on the same file sees the same token.
        #expect(try FileTokenStore(directoryName: dirName, filename: "session.token").load() == "tok-1")
        #expect(try FileTokenStore(directoryName: dirName, filename: "other.token").load() == nil)

        try store.save("tok-2")
        #expect(try store.load() == "tok-2")
        try store.save("")
        #expect(try store.load() == nil)

        try Data([0xFF, 0xFE, 0xFD]).write(to: file)
        #expect(throws: TokenStoreError.self) { _ = try store.load() }

        try store.clear()
        #expect(!FileManager.default.fileExists(atPath: file.path))
        #expect(try store.load() == nil)
    }

    @Test("the in-memory token store saves, replaces and clears")
    func inMemoryTokenStore() throws {
        let store = InMemoryTokenStore()
        #expect(try store.load() == nil)
        try store.save("a")
        try store.save("b")
        #expect(try store.load() == "b")
        try store.clear()
        #expect(try store.load() == nil)
        #expect(try InMemoryTokenStore(initial: "seed").load() == "seed")
    }
}
