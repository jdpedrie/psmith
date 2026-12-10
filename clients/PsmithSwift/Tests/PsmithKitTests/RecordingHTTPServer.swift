import Foundation
import Network

/// A loopback HTTP/1.1 server that records each request and answers
/// with whatever the test scripted for its path. Stands in for psmithd
/// where a test has to see the exact bytes a client sent (a Connect
/// request body, the device-tool respond POST) or needs a status the
/// real server won't produce on demand.
final class RecordingHTTPServer: @unchecked Sendable {
    struct Request: Sendable {
        let method: String
        let path: String
        let headers: [String: String]
        let body: Data
    }

    struct Reply: Sendable {
        var status: String = "200 OK"
        var contentType: String = "application/json"
        var body: Data = Data()
        /// A Content-Length larger than the body: the connection closes
        /// short, which is how a server aborts a response mid-stream.
        var declaredLength: Int? = nil
        /// Hold the response back this long, to keep a caller waiting.
        var delay: TimeInterval = 0
        /// Keep the connection open this long after the last byte, so
        /// the client reads everything sent before a short close.
        var holdOpen: TimeInterval = 0
    }

    private(set) var port: UInt16 = 0
    var baseURL: URL { URL(string: "http://127.0.0.1:\(port)")! }

    private var listener: NWListener?
    private let queue = DispatchQueue(label: "recording-http-server")
    private let lock = NSLock()
    private var recorded: [Request] = []
    private var replies: [(prefix: String, reply: Reply)] = []
    private var fallback = Reply(status: "404 Not Found", body: Data("{}".utf8))

    /// Requests whose path starts with `prefix` get `reply`. The most
    /// recently scripted match wins.
    func script(pathPrefix prefix: String, _ reply: Reply) {
        lock.lock(); defer { lock.unlock() }
        replies.insert((prefix, reply), at: 0)
    }

    func requests(pathContaining needle: String = "") -> [Request] {
        lock.lock(); defer { lock.unlock() }
        return needle.isEmpty ? recorded : recorded.filter { $0.path.contains(needle) }
    }

    /// Suspends until a request whose path contains `needle` has been
    /// recorded, or the deadline passes.
    func waitForRequest(pathContaining needle: String, count: Int = 1, timeout: TimeInterval = 5) async -> [Request] {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            let found = requests(pathContaining: needle)
            if found.count >= count { return found }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }
        return requests(pathContaining: needle)
    }

    func start() throws {
        let params = NWParameters.tcp
        params.allowLocalEndpointReuse = true
        let listener = try NWListener(using: params, on: .any)
        self.listener = listener
        listener.newConnectionHandler = { [weak self] conn in
            guard let self else { return }
            conn.start(queue: self.queue)
            self.receive(conn: conn, accumulated: Data())
        }
        let started = DispatchSemaphore(value: 0)
        listener.stateUpdateHandler = { state in
            switch state {
            case .ready, .failed: started.signal()
            default: break
            }
        }
        listener.start(queue: queue)
        _ = started.wait(timeout: .now() + 5)
        guard case .ready = listener.state, let p = listener.port else {
            throw NSError(domain: "RecordingHTTPServer", code: 1, userInfo: [
                NSLocalizedDescriptionKey: "failed to bind: \(listener.state)",
            ])
        }
        port = p.rawValue
    }

    func stop() {
        listener?.cancel()
        listener = nil
    }

    deinit { stop() }

    private func receive(conn: NWConnection, accumulated: Data) {
        conn.receive(minimumIncompleteLength: 1, maximumLength: 64 * 1024) { [weak self] data, _, isComplete, error in
            guard let self else { return }
            if error != nil { conn.cancel(); return }
            var buf = accumulated
            if let data { buf.append(data) }
            guard let headersEnd = buf.range(of: Data("\r\n\r\n".utf8)) else {
                if isComplete { conn.cancel(); return }
                self.receive(conn: conn, accumulated: buf)
                return
            }
            let headerBlock = String(data: buf[..<headersEnd.lowerBound], encoding: .utf8) ?? ""
            let lines = headerBlock.components(separatedBy: "\r\n")
            let parts = (lines.first ?? "").split(separator: " ")
            guard parts.count >= 2 else { conn.cancel(); return }
            var headers: [String: String] = [:]
            for line in lines.dropFirst() {
                guard let colon = line.firstIndex(of: ":") else { continue }
                let name = line[..<colon].lowercased()
                headers[name] = line[line.index(after: colon)...].trimmingCharacters(in: .whitespaces)
            }
            let length = Int(headers["content-length"] ?? "") ?? 0
            let bodyStart = headersEnd.upperBound
            if buf.count - bodyStart < length {
                if isComplete { conn.cancel(); return }
                self.receive(conn: conn, accumulated: buf)
                return
            }
            let body = buf.subdata(in: bodyStart..<(bodyStart + length))
            let request = Request(method: String(parts[0]), path: String(parts[1]), headers: headers, body: body)
            self.lock.lock()
            self.recorded.append(request)
            let reply = self.replies.first { request.path.hasPrefix($0.prefix) }?.reply ?? self.fallback
            self.lock.unlock()

            var head = "HTTP/1.1 \(reply.status)\r\n"
            head += "Content-Type: \(reply.contentType)\r\n"
            head += "Content-Length: \(reply.declaredLength ?? reply.body.count)\r\n"
            head += "Connection: close\r\n\r\n"
            var out = Data(head.utf8)
            out.append(reply.body)
            self.queue.asyncAfter(deadline: .now() + reply.delay) {
                conn.send(content: out, completion: .contentProcessed { _ in
                    self.queue.asyncAfter(deadline: .now() + reply.holdOpen) { conn.cancel() }
                })
            }
        }
    }
}
