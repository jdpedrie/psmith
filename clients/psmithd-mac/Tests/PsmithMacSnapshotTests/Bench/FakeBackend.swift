import Foundation
import Network
import SwiftProtobuf
import PsmithKit

/// A psmithd stand-in inside the test process: an HTTP listener on
/// loopback that speaks Connect's unary protocol with the app's own
/// generated messages. A view mounted on an `AppModel` pointed at it
/// loads, saves and deletes for real, and a test reads back what the
/// "server" was sent.
///
/// A method with no handler answers with an empty message, which decodes
/// as that method's response with every field at its default. Streaming
/// calls are held open and never answered, as a quiet server would.
final class FakeBackend: @unchecked Sendable {
    /// A Connect error a handler throws: `throw FakeBackend.Failure("not_found", "no such profile")`.
    struct Failure: Error {
        let code: String
        let message: String
        init(_ code: String = "internal", _ message: String) {
            self.code = code
            self.message = message
        }
    }

    private typealias Handler = @Sendable (Data) throws -> Data

    private let listener: NWListener
    private let queue = DispatchQueue(label: "FakeBackend")
    private let lock = NSLock()
    private var handlers: [String: Handler] = [:]
    private var recorded: [(method: String, body: Data)] = []
    private var connections: [NWConnection] = []
    private var port: UInt16 = 0
    var url: URL { URL(string: "http://127.0.0.1:\(port)")! }

    init() throws {
        let params = NWParameters.tcp
        params.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        listener = try NWListener(using: params)
        let ready = DispatchSemaphore(value: 0)
        listener.stateUpdateHandler = { state in
            switch state {
            case .ready, .failed, .cancelled: ready.signal()
            default: break
            }
        }
        listener.newConnectionHandler = { [weak self] conn in self?.serve(conn) }
        listener.start(queue: queue)
        _ = ready.wait(timeout: .now() + 5)
        guard case .ready = listener.state, let port = listener.port else {
            throw Failure("unavailable", "FakeBackend could not bind: \(listener.state)")
        }
        self.port = port.rawValue
    }

    deinit { stop() }

    func stop() {
        listener.cancel()
        lock.lock()
        let open = connections
        connections = []
        lock.unlock()
        open.forEach { $0.cancel() }
    }

    // MARK: Handlers

    /// Answers `method` ("LangfuseService/GetLangfuseConfig") with what
    /// `handler` returns for the decoded request.
    func on<Req: SwiftProtobuf.Message, Res: SwiftProtobuf.Message>(
        _ method: String, _ handler: @escaping @Sendable (Req) throws -> Res
    ) {
        set(method) { body in try handler(try Req(serializedBytes: body)).serializedData() }
    }

    /// Answers `method` with `response` whatever it is sent.
    func stub<Res: SwiftProtobuf.Message>(_ method: String, _ response: Res) {
        let bytes = (try? response.serializedData()) ?? Data()
        set(method) { _ in bytes }
    }

    /// Fails `method` with a Connect error.
    func fail(_ method: String, code: String = "internal", _ message: String) {
        set(method) { _ in throw Failure(code, message) }
    }

    /// Back to the default empty answer.
    func clear(_ method: String) {
        lock.lock()
        handlers[method] = nil
        lock.unlock()
    }

    private func set(_ method: String, _ handler: @escaping Handler) {
        lock.lock()
        handlers[method] = handler
        lock.unlock()
    }

    // MARK: What was sent

    /// Every request `method` received, oldest first.
    func requests<Req: SwiftProtobuf.Message>(_ method: String, as type: Req.Type = Req.self) -> [Req] {
        lock.lock()
        let bodies = recorded.filter { $0.method == method }.map(\.body)
        lock.unlock()
        return bodies.compactMap { try? Req(serializedBytes: $0) }
    }

    func count(_ method: String) -> Int {
        lock.lock()
        defer { lock.unlock() }
        return recorded.filter { $0.method == method }.count
    }

    /// Every method called, in order.
    var methods: [String] {
        lock.lock()
        defer { lock.unlock() }
        return recorded.map(\.method)
    }

    // MARK: HTTP

    private func serve(_ conn: NWConnection) {
        lock.lock()
        connections.append(conn)
        lock.unlock()
        conn.start(queue: queue)
        read(conn, Data())
    }

    private func read(_ conn: NWConnection, _ buffer: Data) {
        conn.receive(minimumIncompleteLength: 1, maximumLength: 1 << 20) { [weak self] chunk, _, done, error in
            guard let self else { return }
            var buffer = buffer
            if let chunk { buffer.append(chunk) }
            if let request = Self.parse(buffer) {
                // A streaming call: left open, never answered.
                if request.streaming { return }
                if let body = request.body {
                    self.answer(conn, method: request.method, body: body)
                    return
                }
            }
            if done || error != nil {
                conn.cancel()
                return
            }
            self.read(conn, buffer)
        }
    }

    private struct Request {
        let method: String
        let streaming: Bool
        /// Nil until the whole body has arrived.
        let body: Data?
    }

    private static func parse(_ buffer: Data) -> Request? {
        guard let split = buffer.range(of: Data("\r\n\r\n".utf8)),
              let head = String(data: buffer[buffer.startIndex..<split.lowerBound], encoding: .utf8) else { return nil }
        let lines = head.components(separatedBy: "\r\n")
        let parts = lines.first?.split(separator: " ") ?? []
        guard parts.count >= 2 else { return nil }
        let path = String(parts[1])
        let method = path.hasPrefix("/psmith.v1.") ? String(path.dropFirst("/psmith.v1.".count)) : path
        var length: Int?
        var streaming = false
        for line in lines.dropFirst() {
            let lower = line.lowercased()
            if lower.hasPrefix("content-length:") { length = Int(lower.dropFirst("content-length:".count).trimmingCharacters(in: .whitespaces)) }
            if lower.hasPrefix("content-type:"), lower.contains("connect+") { streaming = true }
        }
        let have = buffer[split.upperBound...]
        guard let length else { return Request(method: method, streaming: streaming, body: streaming ? nil : Data()) }
        return Request(method: method, streaming: streaming, body: have.count >= length ? Data(have.prefix(length)) : nil)
    }

    private func answer(_ conn: NWConnection, method: String, body: Data) {
        lock.lock()
        recorded.append((method, body))
        let handler = handlers[method]
        lock.unlock()
        var status = "200 OK"
        var type = "application/proto"
        var payload = Data()
        do {
            payload = try handler?(body) ?? Data()
        } catch {
            let failure = error as? Failure ?? Failure("internal", "\(error)")
            status = Self.status(failure.code)
            type = "application/json"
            payload = (try? JSONSerialization.data(withJSONObject: ["code": failure.code, "message": failure.message])) ?? Data()
        }
        var out = Data("HTTP/1.1 \(status)\r\nContent-Type: \(type)\r\nContent-Length: \(payload.count)\r\nConnection: close\r\n\r\n".utf8)
        out.append(payload)
        conn.send(content: out, completion: .contentProcessed { _ in conn.cancel() })
    }

    private static func status(_ code: String) -> String {
        switch code {
        case "invalid_argument", "failed_precondition", "out_of_range": "400 Bad Request"
        case "unauthenticated": "401 Unauthorized"
        case "permission_denied": "403 Forbidden"
        case "not_found": "404 Not Found"
        case "already_exists", "aborted": "409 Conflict"
        case "resource_exhausted": "429 Too Many Requests"
        case "unimplemented": "501 Not Implemented"
        case "unavailable": "503 Service Unavailable"
        case "deadline_exceeded": "504 Gateway Timeout"
        default: "500 Internal Server Error"
        }
    }
}

/// A value a handler closure and the test both touch.
final class Locked<Value>: @unchecked Sendable {
    private let lock = NSLock()
    private var stored: Value

    init(_ value: Value) { stored = value }

    var value: Value {
        get { lock.lock(); defer { lock.unlock() }; return stored }
        set { lock.lock(); stored = newValue; lock.unlock() }
    }
}
