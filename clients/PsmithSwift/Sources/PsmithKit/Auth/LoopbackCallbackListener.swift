import Foundation
import Network

public enum LoopbackCallbackError: Error, Sendable, Equatable {
    /// The port couldn't be bound (in use, or the system refused).
    case bindFailed(String)
    /// Nothing arrived at the callback path before the deadline.
    case timedOut
    /// `cancel()` was called, or the awaiting task was cancelled.
    case cancelled
    /// `start()` or `waitForCallback()` was called out of order.
    case notStarted
}

/// Catches the redirect that ends a provider sign-in. Binds 127.0.0.1,
/// answers one GET for `/auth/callback` with a "back to Psmith" page,
/// hands the request target to the caller, and stops. See
/// docs/design/provider-sign-in.md.
///
/// One use: `start()`, then `waitForCallback()`, once each.
public final class LoopbackCallbackListener: @unchecked Sendable {
    public static let callbackPath = "/auth/callback"
    /// Matches how long the server keeps a pending sign-in.
    public static let defaultTimeout: TimeInterval = 600

    public enum Host: String, Sendable {
        /// ChatGPT redirects to exactly this host.
        case ipv4 = "127.0.0.1"
        case localhost = "localhost"
    }

    public static func redirectURI(port: UInt16, host: Host = .ipv4) -> String {
        "http://\(host.rawValue):\(port)\(callbackPath)"
    }

    private let requestedPort: UInt16?
    private let timeout: TimeInterval
    // Every mutable field below is read and written on `queue` only.
    private let queue = DispatchQueue(label: "psmith.loopback-callback")
    private var listener: NWListener?
    private var connections: [ObjectIdentifier: NWConnection] = [:]
    private var boundPort: UInt16?
    private var startContinuation: CheckedContinuation<UInt16, Error>?
    private var result: Result<String, LoopbackCallbackError>?
    private var waiter: CheckedContinuation<String, Error>?
    private var deadline: DispatchWorkItem?

    /// - Parameters:
    ///   - port: a specific port, or nil for any free one.
    ///   - timeout: how long after `start()` to wait for the callback.
    public init(port: UInt16? = nil, timeout: TimeInterval = LoopbackCallbackListener.defaultTimeout) {
        self.requestedPort = port
        self.timeout = timeout
    }

    /// The bound port, nil before `start()` returns.
    public var port: UInt16? { queue.sync { boundPort } }

    /// The redirect address to give the provider, nil before `start()`
    /// returns.
    public func redirectURI(host: Host = .ipv4) -> String? {
        port.map { Self.redirectURI(port: $0, host: host) }
    }

    /// Binds and starts listening. Returns the port. The timeout runs
    /// from here.
    @discardableResult
    public func start() async throws -> UInt16 {
        try await withCheckedThrowingContinuation { (cont: CheckedContinuation<UInt16, Error>) in
            queue.async { self.startOnQueue(cont) }
        }
    }

    /// The request target (path and query) of the callback, for example
    /// `/auth/callback?code=abc&state=xyz`. Throws `LoopbackCallbackError`.
    public func waitForCallback() async throws -> String {
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (cont: CheckedContinuation<String, Error>) in
                queue.async {
                    if let result = self.result {
                        cont.resume(with: result.mapError { $0 as Error })
                    } else if self.listener == nil || self.waiter != nil {
                        cont.resume(throwing: LoopbackCallbackError.notStarted)
                    } else {
                        self.waiter = cont
                    }
                }
            }
        } onCancel: {
            self.cancel()
        }
    }

    /// Stops listening and fails a pending `waitForCallback()` with
    /// `.cancelled`. Safe to call at any time, any number of times.
    public func cancel() {
        queue.async { self.finish(.failure(.cancelled), keeping: nil) }
    }

    // MARK: - On the queue

    private func startOnQueue(_ cont: CheckedContinuation<UInt16, Error>) {
        guard listener == nil, result == nil else {
            cont.resume(throwing: result.flatMap { r -> LoopbackCallbackError? in
                if case let .failure(e) = r { return e } else { return nil }
            } ?? LoopbackCallbackError.notStarted)
            return
        }
        let params = NWParameters.tcp
        // The local endpoint is what keeps this off every other
        // interface: without it NWListener binds the wildcard address
        // and the sign-in code is reachable from the network.
        params.requiredLocalEndpoint = .hostPort(
            host: .ipv4(.loopback),
            port: requestedPort.flatMap(NWEndpoint.Port.init(rawValue:)) ?? .any
        )
        // Not acceptLocalOnly: on iOS it makes Network.framework reset
        // loopback connections before the handler runs. The loopback
        // endpoint above is what keeps this off the network.
        params.allowLocalEndpointReuse = true

        let listener: NWListener
        do {
            listener = try NWListener(using: params)
        } catch {
            result = .failure(.bindFailed(error.localizedDescription))
            cont.resume(throwing: LoopbackCallbackError.bindFailed(error.localizedDescription))
            return
        }
        self.listener = listener
        startContinuation = cont
        listener.stateUpdateHandler = { [weak self] state in
            self?.listenerStateChanged(state)
        }
        listener.newConnectionHandler = { [weak self] conn in
            self?.accept(conn)
        }
        listener.start(queue: queue)

        let work = DispatchWorkItem { [weak self] in
            self?.finish(.failure(.timedOut), keeping: nil)
        }
        deadline = work
        queue.asyncAfter(deadline: .now() + timeout, execute: work)
    }

    private func listenerStateChanged(_ state: NWListener.State) {
        switch state {
        case .ready:
            guard let port = listener?.port?.rawValue else { return }
            boundPort = port
            startContinuation?.resume(returning: port)
            startContinuation = nil
        case let .failed(error), let .waiting(error):
            finish(.failure(.bindFailed(error.localizedDescription)), keeping: nil)
        default:
            break
        }
    }

    private func accept(_ conn: NWConnection) {
        guard result == nil else {
            conn.cancel()
            return
        }
        connections[ObjectIdentifier(conn)] = conn
        conn.start(queue: queue)
        readRequest(conn, buffer: Data())
    }

    private static let maxRequestBytes = 16 * 1024

    private func readRequest(_ conn: NWConnection, buffer: Data) {
        conn.receive(minimumIncompleteLength: 1, maximumLength: 4096) { [weak self] data, _, isComplete, error in
            guard let self else { return }
            var buffer = buffer
            if let data { buffer.append(data) }
            if let end = buffer.range(of: Data("\r\n\r\n".utf8)) {
                self.handle(conn, head: buffer[buffer.startIndex..<end.lowerBound])
            } else if error != nil || isComplete || buffer.count > Self.maxRequestBytes {
                self.drop(conn)
            } else {
                self.readRequest(conn, buffer: buffer)
            }
        }
    }

    private func handle(_ conn: NWConnection, head: Data) {
        guard result == nil else {
            drop(conn)
            return
        }
        let requestLine = String(decoding: head, as: UTF8.self)
            .split(separator: "\r\n", maxSplits: 1, omittingEmptySubsequences: false).first ?? ""
        let parts = requestLine.split(separator: " ")
        guard parts.count == 3, parts[0] == "GET" else {
            respond(conn, status: "404 Not Found", body: Self.page(title: "Not found", message: "Nothing here.")) {
                self.drop(conn)
            }
            return
        }
        let target = String(parts[1])
        let components = URLComponents(string: target)
        guard components?.path == Self.callbackPath else {
            respond(conn, status: "404 Not Found", body: Self.page(title: "Not found", message: "Nothing here.")) {
                self.drop(conn)
            }
            return
        }
        let failed = components?.queryItems?.contains { $0.name == "error" && !($0.value ?? "").isEmpty } ?? false
        let body = failed
            ? Self.page(title: "Sign-in didn't finish", message: "Sign-in didn't finish. Return to Psmith.")
            : Self.page(title: "Signed in", message: "You're signed in. You can close this tab and return to Psmith.")
        // The listener stops now, so nothing else can reach the port,
        // while this one connection stays open until the page is sent.
        finish(.success(target), keeping: conn)
        respond(conn, status: "200 OK", body: body) {
            self.drop(conn)
        }
    }

    private func respond(_ conn: NWConnection, status: String, body: String, then done: @escaping @Sendable () -> Void) {
        let payload = Data(body.utf8)
        var head = "HTTP/1.1 \(status)\r\n"
        head += "Content-Type: text/html; charset=utf-8\r\n"
        head += "Content-Length: \(payload.count)\r\n"
        head += "Cache-Control: no-store\r\n"
        head += "Connection: close\r\n\r\n"
        conn.send(content: Data(head.utf8) + payload, completion: .contentProcessed { _ in done() })
    }

    private func drop(_ conn: NWConnection) {
        connections[ObjectIdentifier(conn)] = nil
        conn.cancel()
    }

    private func finish(_ outcome: Result<String, LoopbackCallbackError>, keeping kept: NWConnection?) {
        guard result == nil else { return }
        result = outcome
        deadline?.cancel()
        deadline = nil
        listener?.stateUpdateHandler = nil
        listener?.newConnectionHandler = nil
        listener?.cancel()
        listener = nil
        for (id, conn) in connections where conn !== kept {
            conn.cancel()
            connections[id] = nil
        }
        if let startContinuation {
            self.startContinuation = nil
            if case let .failure(error) = outcome {
                startContinuation.resume(throwing: error)
            } else {
                startContinuation.resume(throwing: LoopbackCallbackError.notStarted)
            }
        }
        waiter?.resume(with: outcome.mapError { $0 as Error })
        waiter = nil
    }

    private static func page(title: String, message: String) -> String {
        """
        <!doctype html>
        <html lang="en">
        <head>
        <meta charset="utf-8">
        <meta name="viewport" content="width=device-width, initial-scale=1">
        <title>\(title)</title>
        <style>
        :root { color-scheme: light dark; }
        body { margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center;
               font: 17px/1.5 -apple-system, system-ui, sans-serif; }
        p { max-width: 28em; padding: 0 24px; text-align: center; }
        </style>
        </head>
        <body><p>\(message)</p></body>
        </html>
        """
    }
}
