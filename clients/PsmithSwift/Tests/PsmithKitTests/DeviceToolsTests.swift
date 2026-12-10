import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// The device-tool plumbing: the handler registry, the dispatcher that
/// turns a `deviceToolUse` chunk into a handler call and a POST, and
/// DeviceToolsRepository against a live psmithd.
@Suite("Device tools", .serialized)
@MainActor
struct DeviceToolsTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    nonisolated static func chunk(type: PsmithChunkType = .deviceToolUse, _ json: String) -> PsmithChunk {
        PsmithChunk(sequence: 1, type: type, payload: Data(json.utf8))
    }

    nonisolated static func json(_ data: Data) -> [String: Any] {
        ((try? JSONSerialization.jsonObject(with: data)) as? [String: Any]) ?? [:]
    }

    // MARK: - Registry

    @Test("registry: register, replace, look up, unregister, names sorted")
    func registry() async throws {
        let r = DeviceToolRegistry()
        #expect(r.registeredNames().isEmpty)
        #expect(r.handler(for: "b_tool") == nil)

        r.register(name: "b_tool") { _ in Data("first".utf8) }
        r.register(name: "a_tool") { input in input }
        #expect(r.registeredNames() == ["a_tool", "b_tool"])

        r.register(name: "b_tool") { _ in Data("second".utf8) }
        #expect(r.registeredNames() == ["a_tool", "b_tool"])
        let out = try await r.handler(for: "b_tool")?(Data())
        #expect(out == Data("second".utf8))

        r.unregister(name: "a_tool")
        #expect(r.registeredNames() == ["b_tool"])
        #expect(r.handler(for: "a_tool") == nil)
        r.unregister(name: "never_registered")
        #expect(r.registeredNames() == ["b_tool"])
    }

    // MARK: - Chunk decoding

    @Test("deviceToolUseInfo decodes the call, and refuses other chunks and bad payloads")
    func chunkDecoding() {
        let info = Self.chunk(#"{"call_id":"c1","tool_name":"t","input":{"a":1}}"#).deviceToolUseInfo
        #expect(info?.callID == "c1")
        #expect(info?.toolName == "t")
        #expect(Self.json(info?.inputJSON ?? Data())["a"] as? Int == 1)

        let noInput = Self.chunk(#"{"call_id":"c1","tool_name":"t"}"#).deviceToolUseInfo
        #expect(noInput?.inputJSON == Data())

        #expect(Self.chunk(type: .textDelta, #"{"call_id":"c1","tool_name":"t"}"#).deviceToolUseInfo == nil)
        #expect(Self.chunk(#"{"tool_name":"t"}"#).deviceToolUseInfo == nil)
        #expect(Self.chunk(#"{"call_id":"c1"}"#).deviceToolUseInfo == nil)
        #expect(Self.chunk("not json").deviceToolUseInfo == nil)
    }

    // MARK: - Dispatcher

    /// A PsmithClient whose host is the recorder, so the test reads the
    /// requests the dispatcher made.
    func recordedClient(token: String? = "tok-123") throws -> (PsmithClient, RecordingHTTPServer) {
        let recorder = RecordingHTTPServer()
        try recorder.start()
        recorder.script(pathPrefix: "/psmith.v1.DeviceToolsService/", .init(contentType: "application/proto"))
        recorder.script(pathPrefix: "/conversations/", .init(status: "204 No Content"))
        let client = PsmithClient(
            host: recorder.baseURL,
            tokenStore: InMemoryTokenStore(initial: token),
            authState: AuthState()
        )
        return (client, recorder)
    }

    @Test("registerWithServer sends the registry's names and the non-empty attributes")
    func registerWithServer() async throws {
        let (client, recorder) = try recordedClient()
        let registry = DeviceToolRegistry()
        registry.register(name: "zeta") { $0 }
        registry.register(name: "alpha") { $0 }

        let dispatcher = DeviceToolDispatcher(client: client, registry: registry)
        await dispatcher.registerWithServer(attributes: ["os": "ios", "app_version": ""])

        let reqs = recorder.requests(pathContaining: "RegisterCapabilities")
        #expect(reqs.count == 1)
        let sent = try Psmith_V1_RegisterCapabilitiesRequest(serializedBytes: reqs.first?.body ?? Data())
        #expect(sent.supportedToolNames == ["alpha", "zeta"])
        #expect(sent.clientAttributes == ["os": "ios"])
        #expect(reqs.first?.headers["authorization"] == "Bearer tok-123")
    }

    @Test("registerWithServer swallows a server failure")
    func registerWithServerFailure() async throws {
        let (client, recorder) = try recordedClient()
        recorder.script(pathPrefix: "/psmith.v1.DeviceToolsService/", .init(status: "500 Internal Server Error"))
        let dispatcher = DeviceToolDispatcher(client: client, registry: DeviceToolRegistry())
        await dispatcher.registerWithServer()
        #expect(recorder.requests(pathContaining: "RegisterCapabilities").count == 1)
    }

    @Test("a deviceToolUse chunk runs the handler with the model's input and posts its output")
    func dispatchSuccess() async throws {
        let (client, recorder) = try recordedClient()
        let registry = DeviceToolRegistry()
        registry.register(name: "echo_tool") { input in
            let obj = Self.json(input)
            return try JSONSerialization.data(withJSONObject: ["heard": obj["say"] ?? "nothing"])
        }
        let dispatcher = DeviceToolDispatcher(client: client, registry: registry)
        dispatcher.handleChunk(
            Self.chunk(#"{"call_id":"call-1","tool_name":"echo_tool","input":{"say":"hi"}}"#),
            conversationID: "convo-9"
        )

        let reqs = await recorder.waitForRequest(pathContaining: "/respond")
        try #require(reqs.count == 1)
        #expect(reqs[0].method == "POST")
        #expect(reqs[0].path == "/conversations/convo-9/device-tools/call-1/respond")
        #expect(reqs[0].headers["authorization"] == "Bearer tok-123")
        #expect(reqs[0].headers["content-type"] == "application/json")
        let body = Self.json(reqs[0].body)
        #expect((body["output"] as? [String: Any])?["heard"] as? String == "hi")
        #expect(body["error"] == nil)
    }

    @Test("a throwing handler posts its description as the error")
    func dispatchHandlerThrows() async throws {
        let (client, recorder) = try recordedClient()
        let registry = DeviceToolRegistry()
        registry.register(name: "locked") { _ in throw DeviceToolError.permissionDenied("calendar") }
        let dispatcher = DeviceToolDispatcher(client: client, registry: registry)
        dispatcher.handleChunk(
            Self.chunk(#"{"call_id":"call-2","tool_name":"locked","input":{}}"#),
            conversationID: "convo-9"
        )
        let reqs = await recorder.waitForRequest(pathContaining: "/respond")
        try #require(reqs.count == 1)
        let body = Self.json(reqs[0].body)
        #expect(body["output"] == nil)
        #expect(body["error"] as? String == "permission denied: calendar — the user can grant access in system privacy settings")
    }

    @Test("an unregistered tool posts a no-handler error")
    func dispatchNoHandler() async throws {
        let (client, recorder) = try recordedClient()
        let dispatcher = DeviceToolDispatcher(client: client, registry: DeviceToolRegistry())
        dispatcher.handleChunk(
            Self.chunk(#"{"call_id":"call-3","tool_name":"ghost","input":{}}"#),
            conversationID: "convo-9"
        )
        let reqs = await recorder.waitForRequest(pathContaining: "/respond")
        try #require(reqs.count == 1)
        #expect(Self.json(reqs[0].body)["error"] as? String == "no handler registered for tool 'ghost'")
    }

    @Test("other chunk types and malformed device-tool chunks are ignored")
    func dispatchIgnores() async throws {
        let (client, recorder) = try recordedClient()
        let ran = Flag()
        let registry = DeviceToolRegistry()
        registry.register(name: "t") { _ in ran.set(); return Data("{}".utf8) }
        let dispatcher = DeviceToolDispatcher(client: client, registry: registry)

        dispatcher.handleChunk(
            Self.chunk(type: .textDelta, #"{"call_id":"c","tool_name":"t"}"#), conversationID: "convo")
        dispatcher.handleChunk(Self.chunk(#"{"tool_name":"t"}"#), conversationID: "convo")

        // A real call after them proves the dispatcher is alive; once its
        // POST lands the ignored ones would have landed too.
        dispatcher.handleChunk(
            Self.chunk(#"{"call_id":"real","tool_name":"t","input":{}}"#), conversationID: "convo")
        _ = await recorder.waitForRequest(pathContaining: "/respond")
        try? await Task.sleep(nanoseconds: 100_000_000)
        let reqs = recorder.requests(pathContaining: "/respond")
        #expect(reqs.map(\.path) == ["/conversations/convo/device-tools/real/respond"])
        #expect(ran.count == 1)
    }

    @Test("a failed respond POST is swallowed after the handler ran")
    func dispatchRespondFails() async throws {
        let (client, recorder) = try recordedClient()
        recorder.script(pathPrefix: "/conversations/", .init(status: "500 Internal Server Error"))
        let ran = Flag()
        let registry = DeviceToolRegistry()
        registry.register(name: "t") { _ in ran.set(); return Data("{}".utf8) }
        DeviceToolDispatcher(client: client, registry: registry).handleChunk(
            Self.chunk(#"{"call_id":"c","tool_name":"t","input":{"x":1}}"#), conversationID: "convo")
        let reqs = await recorder.waitForRequest(pathContaining: "/respond")
        #expect(reqs.count == 1)
        #expect(ran.count == 1)
    }

    // MARK: - Repository: respond

    func stubRepo(_ recorder: RecordingHTTPServer, token: String? = "tok") -> DeviceToolsRepository {
        PsmithClient(
            host: recorder.baseURL,
            tokenStore: InMemoryTokenStore(initial: token),
            authState: AuthState()
        ).deviceTools
    }

    @Test("respond: 200 and 204 succeed; non-JSON output goes as a string; both fields can ride together")
    func respondBodies() async throws {
        let recorder = RecordingHTTPServer()
        try recorder.start()
        recorder.script(pathPrefix: "/conversations/", .init(status: "200 OK"))
        let repo = stubRepo(recorder)

        try await repo.respond(conversationID: "c", callID: "k1", output: Data("plain words".utf8), errorMessage: nil)
        try await repo.respond(conversationID: "c", callID: "k2", output: Data(#"{"n":2}"#.utf8), errorMessage: "partial")
        try await repo.respond(conversationID: "c", callID: "k3", output: Data(), errorMessage: "only error")

        let reqs = recorder.requests(pathContaining: "/respond")
        try #require(reqs.count == 3)
        #expect(Self.json(reqs[0].body)["output"] as? String == "plain words")
        #expect((Self.json(reqs[1].body)["output"] as? [String: Any])?["n"] as? Int == 2)
        #expect(Self.json(reqs[1].body)["error"] as? String == "partial")
        #expect(Self.json(reqs[2].body)["output"] == nil)
        #expect(Self.json(reqs[2].body)["error"] as? String == "only error")
    }

    @Test("respond: no token sends no Authorization header")
    func respondNoToken() async throws {
        let recorder = RecordingHTTPServer()
        try recorder.start()
        recorder.script(pathPrefix: "/conversations/", .init(status: "204 No Content"))
        for token in [nil, ""] as [String?] {
            try await stubRepo(recorder, token: token)
                .respond(conversationID: "c", callID: "k", output: nil, errorMessage: "e")
        }
        let reqs = recorder.requests(pathContaining: "/respond")
        #expect(reqs.count == 2)
        #expect(reqs.allSatisfy { $0.headers["authorization"] == nil })
    }

    @Test("respond: nothing to send throws emptyResponse without a request")
    func respondEmpty() async throws {
        let recorder = RecordingHTTPServer()
        try recorder.start()
        let repo = stubRepo(recorder)
        for (output, message) in [(nil, nil), (Data(), ""), (nil, "")] as [(Data?, String?)] {
            do {
                try await repo.respond(conversationID: "c", callID: "k", output: output, errorMessage: message)
                Issue.record("expected emptyResponse")
            } catch DeviceToolsError.emptyResponse {
            } catch {
                Issue.record("unexpected error \(error)")
            }
        }
        #expect(recorder.requests().isEmpty)
    }

    @Test("respond: a scripted 500 carries the status and body")
    func respondServerError() async throws {
        let recorder = RecordingHTTPServer()
        try recorder.start()
        recorder.script(pathPrefix: "/conversations/", .init(status: "503 Service Unavailable", body: Data("broker down".utf8)))
        do {
            try await stubRepo(recorder).respond(conversationID: "c", callID: "k", output: nil, errorMessage: "e")
            Issue.record("expected serverError")
        } catch DeviceToolsError.serverError(let status, let body) {
            #expect(status == 503)
            #expect(body == "broker down")
        }
    }

    @Test("respond against psmithd: 401 without a session, 404 for an unknown conversation, 400 for a bad id")
    func respondLive() async throws {
        let anonymous = await TestSession.makeClient(server: server)
        do {
            try await anonymous.deviceTools.respond(
                conversationID: UUID().uuidString, callID: UUID().uuidString, output: nil, errorMessage: "e")
            Issue.record("expected unauthorized")
        } catch DeviceToolsError.unauthorized {}

        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "dt-resp")
        do {
            try await client.deviceTools.respond(
                conversationID: UUID().uuidString, callID: UUID().uuidString, output: nil, errorMessage: "e")
            Issue.record("expected notFound")
        } catch DeviceToolsError.notFound {}

        do {
            try await client.deviceTools.respond(
                conversationID: "not-a-uuid", callID: UUID().uuidString, output: nil, errorMessage: "e")
            Issue.record("expected serverError")
        } catch DeviceToolsError.serverError(let status, let body) {
            #expect(status == 400)
            #expect(body.contains("invalid conversation id"))
        }
    }

    @Test("respond: an unreachable host throws the transport error")
    func respondUnreachable() async throws {
        let port = try pickFreePort()
        let client = PsmithClient(
            host: URL(string: "http://127.0.0.1:\(port)")!,
            tokenStore: InMemoryTokenStore(initial: "t"),
            authState: AuthState()
        )
        await #expect(throws: URLError.self) {
            try await client.deviceTools.respond(conversationID: "c", callID: "k", output: nil, errorMessage: "e")
        }
    }

    // MARK: - Repository: Connect RPCs against psmithd

    @Test("listSupportedTools returns the server catalog with its metadata")
    func listSupportedTools() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "dt-list")
        let tools = try await client.deviceTools.listSupportedTools()
        let list = try #require(tools.first { $0.name == "calendar_list_events" })
        #expect(list.displayName == "List calendar events")
        #expect(list.category == "Calendar")
        #expect(list.requiredPermissions == ["calendar"])
        #expect(list.description.contains("ISO-8601"))
        let schema = Self.json(list.inputSchema)
        #expect(schema["required"] as? [String] == ["start_date", "end_date"])
        #expect(tools.map(\.name) == tools.map(\.name).sorted())
    }

    @Test("registerCapabilities is accepted; without a session every RPC is refused")
    func registerCapabilitiesLive() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "dt-reg")
        try await client.deviceTools.registerCapabilities(
            supportedToolNames: ["calendar_list_events"], attributes: ["os": "ios", "blank": ""])

        let anonymous = await TestSession.makeClient(server: server)
        await #expect(throws: PsmithError.self) {
            try await anonymous.deviceTools.registerCapabilities(supportedToolNames: [])
        }
        await #expect(throws: PsmithError.self) {
            _ = try await anonymous.deviceTools.listSupportedTools()
        }
        await #expect(throws: PsmithError.self) {
            _ = try await anonymous.deviceTools.listCalls()
        }
    }

    @Test("listCalls: empty for a new user, then rows with every field, filtered and paged")
    func listCalls() async throws {
        let (client, user) = try await TestSession.freshUser(server: server, usernamePrefix: "dt-calls")
        #expect(try await client.deviceTools.listCalls().isEmpty)

        let seeded = try await Fixtures.seedReadyToChat(client: client)
        defer { seeded.fake.stop() }
        let a = try await client.conversations.create(profileID: seeded.profile.id, title: "A")
        let b = try await client.conversations.create(profileID: seeded.profile.id, title: "B")
        try server.sql("""
            INSERT INTO device_tool_calls (id, user_id, conversation_id, tool_name, input_json, output_json, status, error_message, invoked_at, completed_at)
            VALUES
              (gen_random_uuid(), '\(user.id)', '\(a.id)', 'calendar_list_events', '{"q":1}', '{"events":[]}', 'ok', NULL, now() - interval '2 hours', now() - interval '2 hours'),
              (gen_random_uuid(), '\(user.id)', '\(b.id)', 'files_read_note', '{"path":"x"}', NULL, 'error', 'note not found', now() - interval '1 hour', now() - interval '1 hour');
            """)

        let all = try await client.deviceTools.listCalls()
        try #require(all.count == 2)
        #expect(all.map(\.toolName) == ["files_read_note", "calendar_list_events"])
        #expect(all[0].status == "error")
        #expect(all[0].errorMessage == "note not found")
        #expect(all[0].conversationID == b.id)
        #expect(all[0].outputJSON.isEmpty)
        #expect(all[0].messageID == nil)
        #expect(Self.json(all[1].inputJSON)["q"] as? Int == 1)
        #expect(Self.json(all[1].outputJSON)["events"] != nil)
        #expect(all[1].status == "ok")
        #expect(all[1].invokedAt > Date().addingTimeInterval(-3 * 3600))
        #expect(all[1].completedAt < Date())
        #expect(!all[0].id.isEmpty)

        let onlyA = try await client.deviceTools.listCalls(conversationID: a.id)
        #expect(onlyA.map(\.toolName) == ["calendar_list_events"])

        let older = try await client.deviceTools.listCalls(before: all[0].invokedAt)
        #expect(older.map(\.toolName) == ["calendar_list_events"])

        let one = try await client.deviceTools.listCalls(limit: 1)
        #expect(one.map(\.toolName) == ["files_read_note"])
    }

    // MARK: - Shared handler helpers

    @Test("decode treats empty input as an empty object and reads ISO-8601 dates")
    func decodeHelper() throws {
        struct In: Decodable { let when: Date?; let name: String? }
        let empty = try decode(In.self, from: Data())
        #expect(empty.when == nil && empty.name == nil)

        let filled = try decode(In.self, from: Data(#"{"when":"2026-01-02T03:04:05Z","name":"n"}"#.utf8))
        #expect(filled.name == "n")
        #expect(filled.when == Date(timeIntervalSince1970: 1_767_323_045))

        struct Strict: Decodable { let required: String }
        #expect(throws: DecodingError.self) { _ = try decode(Strict.self, from: Data()) }

        struct Out: Encodable { let when: Date }
        let encoded = try JSONEncoder.iso8601.encode(Out(when: Date(timeIntervalSince1970: 1_767_323_045)))
        #expect(String(decoding: encoded, as: UTF8.self) == #"{"when":"2026-01-02T03:04:05Z"}"#)
    }

    @Test("DeviceToolError describes itself the way the model reads it")
    func deviceToolErrorDescription() {
        #expect(String(describing: DeviceToolError.message("event 'x' not found")) == "event 'x' not found")
        #expect(String(describing: DeviceToolError.permissionDenied("reminders"))
            == "permission denied: reminders — the user can grant access in system privacy settings")
    }
}

final class Flag: @unchecked Sendable {
    private let lock = NSLock()
    private var n = 0
    func set() { lock.lock(); n += 1; lock.unlock() }
    var count: Int { lock.lock(); defer { lock.unlock() }; return n }
}
