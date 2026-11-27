import Foundation

/// Runs `cmd/fake-provider-auth`, the stand-in for OpenRouter's and
/// ChatGPT's sign-in endpoints, as a subprocess. A psmithd started with
/// `PSMITH_PROVIDER_AUTH_BASE` set to `baseURL` signs in against it.
///
/// Tests don't start one directly: `TestPsmithdServer.sharedWithProviderAuth()`
/// owns it and tears it down.
public final class FakeProviderAuth: @unchecked Sendable {
    public let baseURL: URL
    public let port: Int

    private let process: Process
    private let output: LogBuffer

    /// How the fake behaves, as `POST /control` takes it. Nil fields are
    /// left as they are.
    public struct Behavior: Sendable, Encodable {
        public var sub: String?
        public var email: String?
        public var grantPlanScope: Bool?
        public var denyAuthorize: Bool?
        public var refreshError: String?
        public var expiresIn: Int?

        public init(
            sub: String? = nil,
            email: String? = nil,
            grantPlanScope: Bool? = nil,
            denyAuthorize: Bool? = nil,
            refreshError: String? = nil,
            expiresIn: Int? = nil
        ) {
            self.sub = sub
            self.email = email
            self.grantPlanScope = grantPlanScope
            self.denyAuthorize = denyAuthorize
            self.refreshError = refreshError
            self.expiresIn = expiresIn
        }

        /// What a freshly started fake does: pat@example.com signs in and
        /// grants plan usage.
        public static let `default` = Behavior(
            sub: "user-1",
            email: "pat@example.com",
            grantPlanScope: true,
            denyAuthorize: false,
            refreshError: "",
            expiresIn: 3600
        )

        enum CodingKeys: String, CodingKey {
            case sub, email
            case grantPlanScope = "grant_plan_scope"
            case denyAuthorize = "deny_authorize"
            case refreshError = "refresh_error"
            case expiresIn = "expires_in"
        }
    }

    /// The fake's state and counters, as `/control` reports them.
    public struct Status: Sendable, Decodable {
        public let sub: String
        public let email: String
        public let grantPlanScope: Bool
        public let denyAuthorize: Bool
        public let refreshError: String
        public let expiresIn: Int
        public let refreshCalls: Int
        public let revoked: [String]?
        /// ChatGPT authorize page loads only; OpenRouter's aren't counted.
        public let authorizeCount: Int

        enum CodingKeys: String, CodingKey {
            case sub, email, revoked
            case grantPlanScope = "grant_plan_scope"
            case denyAuthorize = "deny_authorize"
            case refreshError = "refresh_error"
            case expiresIn = "expires_in"
            case refreshCalls = "refresh_calls"
            case authorizeCount = "authorize_count"
        }
    }

    static func start(repoRoot: String) throws -> FakeProviderAuth {
        let binary = try buildGoBinary(
            repoRoot: repoRoot,
            output: "bin/fake-provider-auth-test",
            package: "./cmd/fake-provider-auth"
        )
        let port = try pickFreePort()
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: binary)
        proc.arguments = ["-addr", "127.0.0.1:\(port)"]
        proc.currentDirectoryURL = URL(fileURLWithPath: repoRoot)
        let pipe = Pipe()
        proc.standardOutput = pipe
        proc.standardError = pipe
        let buf = LogBuffer()
        pipe.fileHandleForReading.readabilityHandler = { handle in
            let data = handle.availableData
            if !data.isEmpty { buf.append(data) }
        }
        try proc.run()

        let fake = FakeProviderAuth(port: port, process: proc, output: buf)
        let deadline = Date().addingTimeInterval(15)
        while Date() < deadline {
            if !proc.isRunning {
                throw HarnessError.serverFailedToStart("fake-provider-auth exited before becoming ready:\n\(buf.snapshotString())")
            }
            if tcpProbe(host: "127.0.0.1", port: port) { return fake }
            Thread.sleep(forTimeInterval: 0.05)
        }
        fake.shutdown()
        throw HarnessError.serverFailedToStart("fake-provider-auth did not bind \(port):\n\(buf.snapshotString())")
    }

    private init(port: Int, process: Process, output: LogBuffer) {
        self.port = port
        self.baseURL = URL(string: "http://127.0.0.1:\(port)")!
        self.process = process
        self.output = output
    }

    /// Changes the fake's behavior and returns the resulting state.
    @discardableResult
    public func control(_ behavior: Behavior) async throws -> Status {
        var req = URLRequest(url: baseURL.appendingPathComponent("control"))
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try JSONEncoder().encode(behavior)
        let (data, _) = try await URLSession.shared.data(for: req)
        return try JSONDecoder().decode(Status.self, from: data)
    }

    /// Back to what a freshly started fake does. Counters keep counting.
    @discardableResult
    public func reset() async throws -> Status {
        try await control(.default)
    }

    public func status() async throws -> Status {
        let (data, _) = try await URLSession.shared.data(from: baseURL.appendingPathComponent("control"))
        return try JSONDecoder().decode(Status.self, from: data)
    }

    public func shutdown() {
        if process.isRunning {
            process.terminate()
            let deadline = Date().addingTimeInterval(3)
            while process.isRunning && Date() < deadline {
                Thread.sleep(forTimeInterval: 0.05)
            }
            if process.isRunning {
                kill(process.processIdentifier, SIGKILL)
                process.waitUntilExit()
            }
        }
        (process.standardOutput as? Pipe)?.fileHandleForReading.readabilityHandler = nil
    }
}
