import Foundation
import Network
import SwiftProtobuf
import XCTest
@testable import PsmithKit
import PsmithUI

/// A psmithd stand-in inside the test process: a localhost listener that
/// speaks enough of the Connect protocol for PsmithClient's unary calls.
///
/// Every call is recorded. A method with no stub answers with an empty
/// message, which decodes as that method's response with every field at
/// its default, so a screen under test loads "nothing" rather than
/// failing. A streaming call sends the messages set with `onStream`, then
/// ends; with none set it ends at once.
///
/// Methods are named `Service/Method`, without the `psmith.v1.` prefix.
final class FakePsmithd: @unchecked Sendable {
    enum Reply: Sendable {
        case ok(Data)
        case failure(code: String, message: String)

        static func message(_ m: some SwiftProtobuf.Message) -> Reply { .ok((try? m.serializedBytes()) ?? Data()) }
        static var empty: Reply { .ok(Data()) }
        static func notFound(_ message: String = "not found") -> Reply { .failure(code: "not_found", message: message) }
        static func unavailable(_ message: String = "the server is down") -> Reply {
            .failure(code: "unavailable", message: message)
        }
    }

    private(set) var port: UInt16 = 0
    var url: URL { URL(string: "http://127.0.0.1:\(port)")! }

    private var listener: NWListener?
    private let queue = DispatchQueue(label: "FakePsmithd")
    private let lock = NSLock()
    private var stubs: [String: @Sendable (Data) -> Reply] = [:]
    private var streamed: [String: [Data]] = [:]
    private var recorded: [(method: String, body: Data)] = []
    private var files: [String: Data] = [:]
    private var healthy = true

    init() throws {
        let params = NWParameters.tcp
        params.allowLocalEndpointReuse = true
        let listener = try NWListener(using: params, on: .any)
        self.listener = listener
        listener.newConnectionHandler = { [weak self] conn in
            guard let self else { return }
            conn.start(queue: self.queue)
            self.receive(conn, Data())
        }
        let ready = DispatchSemaphore(value: 0)
        listener.stateUpdateHandler = { state in
            switch state {
            case .ready, .failed: ready.signal()
            default: break
            }
        }
        listener.start(queue: queue)
        _ = ready.wait(timeout: .now() + 5)
        guard case .ready = listener.state, let p = listener.port else {
            throw NSError(domain: "FakePsmithd", code: 1,
                          userInfo: [NSLocalizedDescriptionKey: "failed to bind: \(listener.state)"])
        }
        port = p.rawValue
    }

    deinit { listener?.cancel() }

    // MARK: Stubs and the record

    func on(_ method: String, _ reply: @escaping @Sendable (Data) -> Reply) {
        lock.withLock { stubs[method] = reply }
    }

    func on(_ method: String, _ reply: Reply) { on(method) { _ in reply } }

    /// The messages a streaming `method` sends, in order, before it ends.
    func onStream(_ method: String, _ messages: [some SwiftProtobuf.Message]) {
        let bodies = messages.map { (try? $0.serializedBytes()) ?? Data() }
        lock.withLock { streamed[method] = bodies }
    }

    /// What `/healthz` answers: 200 while healthy, 503 otherwise, so a
    /// ConnectivityMonitor can watch the server go away and come back.
    func setHealthy(_ on: Bool) { lock.withLock { healthy = on } }

    /// Bytes served for a plain GET of `path`, the way psmithd serves a
    /// signed file URL.
    func serveFile(_ path: String, _ data: Data) { lock.withLock { files[path] = data } }

    /// Bodies of every call to `method`, oldest first.
    func calls(_ method: String) -> [Data] {
        lock.withLock { recorded.filter { $0.method == method }.map(\.body) }
    }

    func count(_ method: String) -> Int { calls(method).count }

    /// Every method called, in order.
    var methods: [String] { lock.withLock { recorded.map(\.method) } }

    /// The last call to `method`, decoded as its request message.
    func last<M: SwiftProtobuf.Message>(_ method: String, as type: M.Type = M.self,
                                       file: StaticString = #filePath, line: UInt = #line) -> M? {
        guard let body = calls(method).last else {
            XCTFail("\(method) was never called. Calls: \(methods)", file: file, line: line)
            return nil
        }
        return try? M(serializedBytes: body)
    }

    // MARK: HTTP

    private func receive(_ conn: NWConnection, _ accumulated: Data) {
        conn.receive(minimumIncompleteLength: 1, maximumLength: 256 * 1024) { [weak self] data, _, isComplete, error in
            guard let self, error == nil else { conn.cancel(); return }
            var buf = accumulated
            if let data { buf.append(data) }
            guard let headersEnd = buf.range(of: Data("\r\n\r\n".utf8)) else {
                if isComplete { conn.cancel() } else { self.receive(conn, buf) }
                return
            }
            let head = String(data: buf[..<headersEnd.lowerBound], encoding: .utf8) ?? ""
            let lines = head.components(separatedBy: "\r\n")
            let request = (lines.first ?? "").split(separator: " ")
            guard request.count >= 2 else { conn.cancel(); return }
            var length = 0
            var contentType = ""
            for line in lines.dropFirst() {
                let lower = line.lowercased()
                if lower.hasPrefix("content-length:") {
                    length = Int(line.dropFirst("content-length:".count).trimmingCharacters(in: .whitespaces)) ?? 0
                } else if lower.hasPrefix("content-type:") {
                    contentType = lower.dropFirst("content-type:".count).trimmingCharacters(in: .whitespaces)
                }
            }
            let bodyStart = headersEnd.upperBound
            guard buf.count - bodyStart >= length else {
                if isComplete { conn.cancel() } else { self.receive(conn, buf) }
                return
            }
            let body = buf.subdata(in: bodyStart..<(bodyStart + length))
            self.answer(conn, path: String(request[1]), contentType: contentType, body: body)
        }
    }

    private func answer(_ conn: NWConnection, path: String, contentType: String, body: Data) {
        if path.hasPrefix("/healthz") {
            let ok = lock.withLock { healthy }
            return send(conn, status: ok ? "200 OK" : "503 Service Unavailable", type: "application/json", body: Data("{}".utf8))
        }
        if let file = lock.withLock({ files[path] }) {
            return send(conn, status: "200 OK", type: "application/octet-stream", body: file)
        }
        let method = path.replacingOccurrences(of: "/psmith.v1.", with: "")
        let streaming = contentType.hasPrefix("application/connect+")
        // A streaming request body is one enveloped message: five bytes of
        // flags and length, then the message.
        let message = streaming && body.count >= 5 ? body.dropFirst(5) : body
        let (stub, messages): ((@Sendable (Data) -> Reply)?, [Data]) = lock.withLock {
            recorded.append((method, Data(message)))
            return (stubs[method], streamed[method] ?? [])
        }
        if streaming {
            func frame(_ flags: UInt8, _ payload: Data) -> Data {
                var out = Data([flags])
                withUnsafeBytes(of: UInt32(payload.count).bigEndian) { out.append(contentsOf: $0) }
                out.append(payload)
                return out
            }
            var body = Data()
            for m in messages { body.append(frame(0x00, m)) }
            body.append(frame(0x02, Data("{}".utf8)))
            return send(conn, status: "200 OK", type: contentType, body: body)
        }
        switch stub?(Data(message)) ?? .empty {
        case .ok(let data):
            send(conn, status: "200 OK", type: "application/proto", body: data)
        case .failure(let code, let text):
            let json = (try? JSONSerialization.data(withJSONObject: ["code": code, "message": text])) ?? Data()
            let status: String
            switch code {
            case "not_found": status = "404 Not Found"
            case "unauthenticated": status = "401 Unauthorized"
            case "permission_denied": status = "403 Forbidden"
            case "invalid_argument", "failed_precondition": status = "400 Bad Request"
            case "unavailable": status = "503 Service Unavailable"
            default: status = "500 Internal Server Error"
            }
            send(conn, status: status, type: "application/json", body: json)
        }
    }

    private func send(_ conn: NWConnection, status: String, type: String, body: Data) {
        var data = Data("HTTP/1.1 \(status)\r\nContent-Type: \(type)\r\nContent-Length: \(body.count)\r\nConnection: close\r\n\r\n".utf8)
        data.append(body)
        conn.send(content: data, completion: .contentProcessed { _ in conn.cancel() })
    }
}

/// The app's models pointed at a fake psmithd, signed out of nothing: the
/// fake doesn't check tokens. The on-device cache sits under an account
/// made for this app alone, so one test's cached list can't answer for
/// another's server and nothing lands in the cache the simulator's
/// installed app reads. `FakeAppCaches.removeAll()` deletes them.
@MainActor
func fakeApp(_ server: FakePsmithd) -> AppModel {
    AppModel(host: server.url, tokenStore: InMemoryTokenStore(), authState: AuthState(),
             accountID: FakeAppCaches.newAccount(), connectivityState: .online)
}

@MainActor
enum FakeAppCaches {
    private static var accounts: [UUID] = []

    static func newAccount() -> UUID {
        let id = UUID()
        accounts.append(id)
        return id
    }

    static func removeAll() {
        guard let support = try? PsmithStorage.supportRoot() else { return }
        for id in accounts {
            try? FileManager.default.removeItem(at: support.appendingPathComponent("Psmith/Accounts/\(id.uuidString)"))
        }
        accounts = []
    }
}

extension Google_Protobuf_Timestamp {
    /// The instant as a Date. Named apart from the library's own
    /// accessors so a test can't pick the wrong one.
    var instant: Date { Date(timeIntervalSince1970: TimeInterval(seconds) + TimeInterval(nanos) / 1_000_000_000) }

    static func at(_ date: Date) -> Google_Protobuf_Timestamp {
        let t = date.timeIntervalSince1970
        var out = Google_Protobuf_Timestamp()
        out.seconds = Int64(t.rounded(.down))
        out.nanos = Int32(((t - t.rounded(.down)) * 1_000_000_000).rounded())
        return out
    }
}
