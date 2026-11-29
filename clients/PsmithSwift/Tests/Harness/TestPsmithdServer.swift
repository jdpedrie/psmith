import Foundation

/// Boots a real psmithd subprocess against an isolated, freshly-migrated
/// Postgres database. One server per test process — tests share the binary
/// + DB but use distinct user accounts to isolate state.
///
/// Lookup order for the server binary:
///   1. `PSMITH_TEST_BIN` env var if set,
///   2. `<repoRoot>/bin/psmithd-test` (pre-built by the harness on first call),
///   3. otherwise, `go build -o bin/psmithd-test ./cmd/psmithd` is run lazily.
///
/// The server is created lazily via `TestPsmithdServer.shared()` so XCTest's
/// parallel test workers all share a single instance per process. The shared
/// instance shuts down + drops the test DB at process exit (atexit hook).
public final class TestPsmithdServer: @unchecked Sendable {
    public let baseURL: URL
    public let port: Int
    public let dsn: String
    public let dbName: String

    /// Bootstrap admin credentials seeded into the test server. Tests use
    /// these via `TestSession.adminClient(...)` to call admin-only RPCs
    /// like `CreateUser`.
    public let adminUsername: String
    public let adminPassword: String

    /// The stand-in for OpenRouter's and ChatGPT's sign-in endpoints this
    /// psmithd signs in against. Nil unless the server was started with
    /// one (`sharedWithProviderAuth()`).
    public let providerAuth: FakeProviderAuth?

    private let process: Process
    private let stdoutPipe: Pipe
    private let stderrPipe: Pipe
    private let stdoutBuffer: LogBuffer
    private let stderrBuffer: LogBuffer

    // MARK: - Shared instance

    private static let lock = NSLock()
    nonisolated(unsafe) private static var sharedInstance: TestPsmithdServer?

    /// Returns the process-wide shared server, booting it on first call.
    /// Subsequent callers wait for the boot to complete.
    public static func shared() throws -> TestPsmithdServer {
        lock.lock()
        defer { lock.unlock() }
        if let s = sharedInstance { return s }
        let server = try TestPsmithdServer.start()
        sharedInstance = server
        // Tear down on process exit. atexit can't capture self by reference,
        // so we read from the static slot.
        atexit {
            TestPsmithdServer.lock.lock()
            let s = TestPsmithdServer.sharedInstance
            TestPsmithdServer.sharedInstance = nil
            TestPsmithdServer.lock.unlock()
            s?.shutdown()
        }
        return server
    }

    nonisolated(unsafe) private static var sharedProviderAuthInstance: TestPsmithdServer?

    /// A second process-wide psmithd whose provider sign-in talks to a
    /// `FakeProviderAuth` (reachable as `providerAuth`). Separate from
    /// `shared()` because psmithd reads `PSMITH_PROVIDER_AUTH_BASE` once
    /// at start. The fake's behavior is one global state: suites that
    /// change it through `providerAuth.control` must be `.serialized` and
    /// reset it first.
    public static func sharedWithProviderAuth() throws -> TestPsmithdServer {
        lock.lock()
        defer { lock.unlock() }
        if let s = sharedProviderAuthInstance { return s }
        let server = try TestPsmithdServer.start(withFakeProviderAuth: true)
        sharedProviderAuthInstance = server
        atexit {
            TestPsmithdServer.lock.lock()
            let s = TestPsmithdServer.sharedProviderAuthInstance
            TestPsmithdServer.sharedProviderAuthInstance = nil
            TestPsmithdServer.lock.unlock()
            s?.shutdown()
        }
        return server
    }

    // MARK: - Lifecycle

    public static func start(withFakeProviderAuth: Bool = false) throws -> TestPsmithdServer {
        let repoRoot = try findRepoRoot()
        let binary = try ensureBinary(repoRoot: repoRoot)
        let providerAuth = withFakeProviderAuth ? try FakeProviderAuth.start(repoRoot: repoRoot) : nil
        var started = false
        defer { if !started { providerAuth?.shutdown() } }

        // PG connection — mirrors internal/testutil/testdb.go defaults.
        let pgHost = ProcessInfo.processInfo.environment["PGTESTDB_HOST"] ?? "localhost"
        let pgPort = ProcessInfo.processInfo.environment["PGTESTDB_PORT"] ?? "5433"
        let pgUser = ProcessInfo.processInfo.environment["PGTESTDB_USER"] ?? "clark"
        let pgPass = ProcessInfo.processInfo.environment["PGTESTDB_PASSWORD"] ?? "clark"
        let pgRoot = ProcessInfo.processInfo.environment["PGTESTDB_DB"] ?? "clark"

        let dbName = "psmith_swift_test_\(UUID().uuidString.lowercased().replacingOccurrences(of: "-", with: ""))"
        let rootDSN = "postgres://\(pgUser):\(pgPass)@\(pgHost):\(pgPort)/\(pgRoot)?sslmode=disable"
        let testDSN = "postgres://\(pgUser):\(pgPass)@\(pgHost):\(pgPort)/\(dbName)?sslmode=disable"

        try createDatabase(dbName: dbName, rootDSN: rootDSN)
        try runGooseMigrations(dsn: testDSN, repoRoot: repoRoot)

        // Pick a free port up-front so we don't have to scrape stdout for it.
        let port = try pickFreePort()
        let listenAddr = "127.0.0.1:\(port)"

        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: binary)
        proc.arguments = []
        proc.currentDirectoryURL = URL(fileURLWithPath: repoRoot)

        var env = ProcessInfo.processInfo.environment
        env["PSMITH_DSN"] = testDSN
        env["PSMITH_ADDR"] = listenAddr
        env["PSMITH_BOOTSTRAP_ADMIN_USERNAME"] = "admin"
        env["PSMITH_BOOTSTRAP_ADMIN_PASSWORD"] = "admin-password-not-secret"
        // Disable the catalog refresh loop — tests don't need it and it
        // makes outbound network calls.
        env["PSMITH_CATALOG_REFRESH_INTERVAL"] = "0"
        // Never inherit a stand-in from the caller's shell: only a server
        // that owns a fake points at one.
        env["PSMITH_PROVIDER_AUTH_BASE"] = providerAuth?.baseURL.absoluteString
        proc.environment = env

        let outPipe = Pipe()
        let errPipe = Pipe()
        proc.standardOutput = outPipe
        proc.standardError = errPipe

        let outBuf = LogBuffer()
        let errBuf = LogBuffer()
        outPipe.fileHandleForReading.readabilityHandler = { handle in
            let data = handle.availableData
            if !data.isEmpty { outBuf.append(data) }
        }
        errPipe.fileHandleForReading.readabilityHandler = { handle in
            let data = handle.availableData
            if !data.isEmpty { errBuf.append(data) }
        }

        try proc.run()

        let baseURL = URL(string: "http://\(listenAddr)")!
        let server = TestPsmithdServer(
            baseURL: baseURL,
            port: port,
            dsn: testDSN,
            dbName: dbName,
            adminUsername: env["PSMITH_BOOTSTRAP_ADMIN_USERNAME"]!,
            adminPassword: env["PSMITH_BOOTSTRAP_ADMIN_PASSWORD"]!,
            providerAuth: providerAuth,
            process: proc,
            stdoutPipe: outPipe,
            stderrPipe: errPipe,
            stdoutBuffer: outBuf,
            stderrBuffer: errBuf
        )

        do {
            try server.waitUntilReady(timeoutSeconds: 30)
        } catch {
            if proc.isRunning { proc.terminate() }
            throw error
        }
        started = true
        return server
    }

    private init(
        baseURL: URL,
        port: Int,
        dsn: String,
        dbName: String,
        adminUsername: String,
        adminPassword: String,
        providerAuth: FakeProviderAuth?,
        process: Process,
        stdoutPipe: Pipe,
        stderrPipe: Pipe,
        stdoutBuffer: LogBuffer,
        stderrBuffer: LogBuffer
    ) {
        self.baseURL = baseURL
        self.port = port
        self.dsn = dsn
        self.dbName = dbName
        self.adminUsername = adminUsername
        self.adminPassword = adminPassword
        self.providerAuth = providerAuth
        self.process = process
        self.stdoutPipe = stdoutPipe
        self.stderrPipe = stderrPipe
        self.stdoutBuffer = stdoutBuffer
        self.stderrBuffer = stderrBuffer
    }

    /// Polls the server's TCP port until it accepts connections, or the
    /// timeout elapses. Surfaces captured stderr if the process dies early.
    private func waitUntilReady(timeoutSeconds: Double) throws {
        let deadline = Date().addingTimeInterval(timeoutSeconds)
        while Date() < deadline {
            if !process.isRunning {
                let err = stderrBuffer.snapshotString() + stdoutBuffer.snapshotString()
                throw HarnessError.serverFailedToStart("psmithd exited before becoming ready:\n\(err)")
            }
            if tcpProbe(host: "127.0.0.1", port: port) {
                return
            }
            Thread.sleep(forTimeInterval: 0.05)
        }
        throw HarnessError.serverFailedToStart(
            "psmithd did not bind \(port) within \(timeoutSeconds)s. stderr:\n\(stderrBuffer.snapshotString())"
        )
    }

    public func shutdown() {
        if process.isRunning {
            process.terminate()
            // Wait up to 5s for graceful exit.
            let deadline = Date().addingTimeInterval(5.0)
            while process.isRunning && Date() < deadline {
                Thread.sleep(forTimeInterval: 0.05)
            }
            if process.isRunning {
                kill(process.processIdentifier, SIGKILL)
                process.waitUntilExit()
            }
        }
        stdoutPipe.fileHandleForReading.readabilityHandler = nil
        stderrPipe.fileHandleForReading.readabilityHandler = nil
        providerAuth?.shutdown()

        // Drop the test database. Best-effort: log and move on if it fails.
        do {
            try TestPsmithdServer.dropDatabase(
                dbName: dbName,
                rootDSN: rootDSNForTeardown()
            )
        } catch {
            FileHandle.standardError.write(Data("[harness] dropping \(dbName) failed: \(error)\n".utf8))
        }
    }

    private func rootDSNForTeardown() -> String {
        let env = ProcessInfo.processInfo.environment
        let pgHost = env["PGTESTDB_HOST"] ?? "localhost"
        let pgPort = env["PGTESTDB_PORT"] ?? "5433"
        let pgUser = env["PGTESTDB_USER"] ?? "clark"
        let pgPass = env["PGTESTDB_PASSWORD"] ?? "clark"
        let pgRoot = env["PGTESTDB_DB"] ?? "clark"
        return "postgres://\(pgUser):\(pgPass)@\(pgHost):\(pgPort)/\(pgRoot)?sslmode=disable"
    }
}

// MARK: - Helpers

enum HarnessError: Error, CustomStringConvertible {
    case repoRootNotFound
    case binaryBuildFailed(String)
    case databaseSetupFailed(String)
    case serverFailedToStart(String)
    case noFreePort

    var description: String {
        switch self {
        case .repoRootNotFound: return "Could not locate repo root (no go.mod found above test bundle)"
        case .binaryBuildFailed(let s): return "go build failed: \(s)"
        case .databaseSetupFailed(let s): return "database setup failed: \(s)"
        case .serverFailedToStart(let s): return s
        case .noFreePort: return "could not pick a free TCP port"
        }
    }
}

func findRepoRoot() throws -> String {
    // Walk up from this source file's directory looking for go.mod.
    var dir = (#filePath as NSString).deletingLastPathComponent
    let fm = FileManager.default
    for _ in 0..<10 {
        if fm.fileExists(atPath: (dir as NSString).appendingPathComponent("go.mod")) {
            return dir
        }
        let parent = (dir as NSString).deletingLastPathComponent
        if parent == dir { break }
        dir = parent
    }
    throw HarnessError.repoRootNotFound
}

private func ensureBinary(repoRoot: String) throws -> String {
    if let override = ProcessInfo.processInfo.environment["PSMITH_TEST_BIN"], !override.isEmpty {
        return override
    }
    return try buildGoBinary(repoRoot: repoRoot, output: "bin/psmithd-test", package: "./cmd/psmithd")
}

func buildGoBinary(repoRoot: String, output: String, package: String) throws -> String {
    let binPath = (repoRoot as NSString).appendingPathComponent(output)
    let fm = FileManager.default
    // Always rebuild rather than reusing an existing binary.
    //
    // Reusing it meant L1 ran against whatever server was compiled the first
    // time anyone ran the suite. A new RPC came back as a 404 and a changed
    // handler was simply not tested, which is the worst kind of green: the
    // suite passes and says nothing about the code you just wrote. Go's build
    // cache makes a no-op rebuild near-instant, so this costs nothing on the
    // common path.
    try fm.createDirectory(
        atPath: (repoRoot as NSString).appendingPathComponent("bin"),
        withIntermediateDirectories: true
    )
    let proc = Process()
    proc.executableURL = URL(fileURLWithPath: "/usr/bin/env")
    proc.arguments = ["go", "build", "-o", output, package]
    proc.currentDirectoryURL = URL(fileURLWithPath: repoRoot)
    let pipe = Pipe()
    proc.standardOutput = pipe
    proc.standardError = pipe
    try proc.run()
    proc.waitUntilExit()
    if proc.terminationStatus != 0 {
        let data = try? pipe.fileHandleForReading.readToEnd()
        let s = data.flatMap { String(data: $0, encoding: .utf8) } ?? ""
        throw HarnessError.binaryBuildFailed("\(package): \(s)")
    }
    return binPath
}

/// Runs `psql -U <user> -d <db> -c <sql>` inside the `clark-postgres`
/// Docker container. Avoids needing libpq installed on the test host.
private func runPSQLInContainer(user: String, password: String, db: String, sql: String) throws -> (Int32, String) {
    let proc = Process()
    proc.executableURL = URL(fileURLWithPath: "/usr/bin/env")
    proc.arguments = [
        "docker", "exec", "-i",
        "-e", "PGPASSWORD=\(password)",
        "clark-postgres",
        "psql",
        "-U", user,
        "-d", db,
        "-v", "ON_ERROR_STOP=1",
        "-c", sql,
    ]
    let pipe = Pipe()
    proc.standardOutput = pipe
    proc.standardError = pipe
    try proc.run()
    proc.waitUntilExit()
    let data = (try? pipe.fileHandleForReading.readToEnd()) ?? Data()
    let out = String(data: data, encoding: .utf8) ?? ""
    return (proc.terminationStatus, out)
}

private func createDatabase(dbName: String, rootDSN: String) throws {
    let env = ProcessInfo.processInfo.environment
    let user = env["PGTESTDB_USER"] ?? "clark"
    let pass = env["PGTESTDB_PASSWORD"] ?? "clark"
    let root = env["PGTESTDB_DB"] ?? "clark"
    let (rc, out) = try runPSQLInContainer(
        user: user, password: pass, db: root,
        sql: "CREATE DATABASE \"\(dbName)\";"
    )
    if rc != 0 {
        throw HarnessError.databaseSetupFailed("CREATE DATABASE \(dbName): \(out)")
    }
}

extension TestPsmithdServer {
    /// Runs SQL against this server's own test database and returns
    /// psql's output. For arranging state no RPC can produce, such as
    /// rows dated in the past. Throws on any SQL error.
    @discardableResult
    public func sql(_ statement: String) throws -> String {
        let env = ProcessInfo.processInfo.environment
        let (rc, out) = try runPSQLInContainer(
            user: env["PGTESTDB_USER"] ?? "clark",
            password: env["PGTESTDB_PASSWORD"] ?? "clark",
            db: dbName,
            sql: statement
        )
        if rc != 0 {
            throw HarnessError.databaseSetupFailed("sql failed: \(out)")
        }
        return out
    }

    fileprivate static func dropDatabase(dbName: String, rootDSN: String) throws {
        let env = ProcessInfo.processInfo.environment
        let user = env["PGTESTDB_USER"] ?? "clark"
        let pass = env["PGTESTDB_PASSWORD"] ?? "clark"
        let root = env["PGTESTDB_DB"] ?? "clark"
        // FORCE disconnects any leftover sessions; otherwise DROP fails if
        // psmithd hasn't fully released its pool.
        let (rc, out) = try runPSQLInContainer(
            user: user, password: pass, db: root,
            sql: "DROP DATABASE IF EXISTS \"\(dbName)\" WITH (FORCE);"
        )
        if rc != 0 {
            throw HarnessError.databaseSetupFailed("DROP DATABASE \(dbName): \(out)")
        }
    }
}

private func runGooseMigrations(dsn: String, repoRoot: String) throws {
    let proc = Process()
    proc.executableURL = URL(fileURLWithPath: "/usr/bin/env")
    proc.arguments = [
        "goose",
        "-dir", "db/migrations",
        "postgres", dsn, "up"
    ]
    proc.currentDirectoryURL = URL(fileURLWithPath: repoRoot)
    let pipe = Pipe()
    proc.standardOutput = pipe
    proc.standardError = pipe
    try proc.run()
    proc.waitUntilExit()
    if proc.terminationStatus != 0 {
        let data = (try? pipe.fileHandleForReading.readToEnd()) ?? Data()
        let s = String(data: data, encoding: .utf8) ?? ""
        throw HarnessError.databaseSetupFailed("goose up: \(s)")
    }
}

public func pickFreePort() throws -> Int {
    // Bind a Darwin TCP socket to port 0, ask the kernel what port we got,
    // close, return. Vulnerable to a TOCTOU race in theory; in practice
    // good enough for a single-process test harness.
    let sock = socket(AF_INET, SOCK_STREAM, 0)
    if sock < 0 { throw HarnessError.noFreePort }
    defer { close(sock) }

    var addr = sockaddr_in()
    addr.sin_family = sa_family_t(AF_INET)
    addr.sin_port = 0
    addr.sin_addr = in_addr(s_addr: inet_addr("127.0.0.1"))

    let bindRC = withUnsafePointer(to: &addr) { ptr -> Int32 in
        ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { rebound in
            Darwin.bind(sock, rebound, socklen_t(MemoryLayout<sockaddr_in>.size))
        }
    }
    if bindRC != 0 { throw HarnessError.noFreePort }

    var bound = sockaddr_in()
    var len = socklen_t(MemoryLayout<sockaddr_in>.size)
    let nameRC = withUnsafeMutablePointer(to: &bound) { ptr -> Int32 in
        ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { rebound in
            getsockname(sock, rebound, &len)
        }
    }
    if nameRC != 0 { throw HarnessError.noFreePort }
    return Int(UInt16(bigEndian: bound.sin_port))
}

public func tcpProbe(host: String, port: Int) -> Bool {
    let sock = socket(AF_INET, SOCK_STREAM, 0)
    if sock < 0 { return false }
    defer { close(sock) }
    // Short non-blocking-ish dial via SO_SNDTIMEO.
    var tv = timeval(tv_sec: 0, tv_usec: 200_000)
    setsockopt(sock, SOL_SOCKET, SO_SNDTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
    setsockopt(sock, SOL_SOCKET, SO_RCVTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))

    var addr = sockaddr_in()
    addr.sin_family = sa_family_t(AF_INET)
    addr.sin_port = UInt16(port).bigEndian
    addr.sin_addr = in_addr(s_addr: inet_addr(host))

    let rc = withUnsafePointer(to: &addr) { ptr -> Int32 in
        ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { rebound in
            Darwin.connect(sock, rebound, socklen_t(MemoryLayout<sockaddr_in>.size))
        }
    }
    return rc == 0
}

/// Thread-safe accumulator for piped subprocess output.
final class LogBuffer: @unchecked Sendable {
    private let lock = NSLock()
    private var data = Data()

    func append(_ chunk: Data) {
        lock.lock(); defer { lock.unlock() }
        data.append(chunk)
    }

    func snapshotString() -> String {
        lock.lock(); defer { lock.unlock() }
        return String(data: data, encoding: .utf8) ?? ""
    }
}
