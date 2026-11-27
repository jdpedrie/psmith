import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

@Suite("LoopbackCallbackListener")
struct LoopbackCallbackListenerTests {
    private func get(_ url: String) async throws -> (status: Int, body: String) {
        let config = URLSessionConfiguration.ephemeral
        config.timeoutIntervalForRequest = 5
        let session = URLSession(configuration: config)
        defer { session.invalidateAndCancel() }
        let (data, resp) = try await session.data(from: URL(string: url)!)
        return ((resp as! HTTPURLResponse).statusCode, String(decoding: data, as: UTF8.self))
    }

    /// NWListener releases its socket shortly after `cancel()` returns.
    private func portCloses(_ port: UInt16) async -> Bool {
        for _ in 0..<100 {
            if !tcpProbe(host: "127.0.0.1", port: Int(port)) { return true }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }
        return false
    }

    /// This machine's IPv4 addresses on interfaces other than loopback.
    private func nonLoopbackIPv4Addresses() -> [String] {
        var out: [String] = []
        var head: UnsafeMutablePointer<ifaddrs>?
        guard getifaddrs(&head) == 0 else { return [] }
        defer { freeifaddrs(head) }
        var cursor = head
        while let ifa = cursor {
            defer { cursor = ifa.pointee.ifa_next }
            let flags = Int32(ifa.pointee.ifa_flags)
            guard flags & IFF_UP != 0, flags & IFF_LOOPBACK == 0,
                  let addr = ifa.pointee.ifa_addr, addr.pointee.sa_family == sa_family_t(AF_INET)
            else { continue }
            var host = [CChar](repeating: 0, count: Int(NI_MAXHOST))
            if getnameinfo(addr, socklen_t(addr.pointee.sa_len), &host, socklen_t(host.count), nil, 0, NI_NUMERICHOST) == 0 {
                out.append(String(decoding: host.prefix { $0 != 0 }.map(UInt8.init(bitPattern:)), as: UTF8.self))
            }
        }
        return out
    }

    @Test("binds 127.0.0.1 only and reports both redirect forms")
    func loopbackOnly() async throws {
        let listener = LoopbackCallbackListener()
        #expect(listener.port == nil)
        #expect(listener.redirectURI() == nil)
        let port = try await listener.start()
        defer { listener.cancel() }

        #expect(port != 0)
        #expect(listener.port == port)
        #expect(listener.redirectURI() == "http://127.0.0.1:\(port)/auth/callback")
        #expect(listener.redirectURI(host: .localhost) == "http://localhost:\(port)/auth/callback")
        #expect(tcpProbe(host: "127.0.0.1", port: Int(port)))

        // A machine with no network up has nothing to probe; on any other
        // this is the check that the port isn't reachable off-loopback.
        for address in nonLoopbackIPv4Addresses() {
            #expect(!tcpProbe(host: address, port: Int(port)), "listening on \(address)")
        }
    }

    @Test("binds the requested port")
    func requestedPort() async throws {
        let wanted = UInt16(try pickFreePort())
        let listener = LoopbackCallbackListener(port: wanted)
        let port = try await listener.start()
        defer { listener.cancel() }
        #expect(port == wanted)
        #expect(tcpProbe(host: "127.0.0.1", port: Int(wanted)))
    }

    @Test("a port already in use fails to bind")
    func portInUse() async throws {
        let first = LoopbackCallbackListener()
        let port = try await first.start()
        defer { first.cancel() }

        let second = LoopbackCallbackListener(port: port)
        do {
            _ = try await second.start()
            second.cancel()
            Issue.record("second listener bound a port already in use")
        } catch let error as LoopbackCallbackError {
            guard case .bindFailed = error else {
                Issue.record("expected bindFailed, got \(error)")
                return
            }
        }
    }

    @Test("ignores /favicon.ico, then completes on /auth/callback with the full target")
    func ignoresOtherPathsThenCompletes() async throws {
        let listener = LoopbackCallbackListener()
        let port = try await listener.start()
        defer { listener.cancel() }
        async let target = listener.waitForCallback()

        let favicon = try await get("http://127.0.0.1:\(port)/favicon.ico")
        #expect(favicon.status == 404)
        let other = try await get("http://127.0.0.1:\(port)/auth/callback/extra?code=nope")
        #expect(other.status == 404)
        // Still listening: neither request finished it.
        #expect(tcpProbe(host: "127.0.0.1", port: Int(port)))

        let page = try await get("http://127.0.0.1:\(port)/auth/callback?code=abc%20d&state=xyz")
        #expect(page.status == 200)
        #expect(page.body.contains("You're signed in. You can close this tab and return to Psmith."))
        #expect(try await target == "/auth/callback?code=abc%20d&state=xyz")
    }

    @Test("an error callback gets the didn't-finish page and still completes")
    func errorCallback() async throws {
        let listener = LoopbackCallbackListener()
        let port = try await listener.start()
        defer { listener.cancel() }
        async let target = listener.waitForCallback()

        let page = try await get("http://127.0.0.1:\(port)/auth/callback?error=access_denied&state=s")
        #expect(page.status == 200)
        #expect(page.body.contains("Sign-in didn't finish. Return to Psmith."))
        #expect(!page.body.contains("You're signed in"))
        #expect(try await target == "/auth/callback?error=access_denied&state=s")
    }

    @Test("a non-GET request to the callback path does not complete it")
    func postDoesNotComplete() async throws {
        let listener = LoopbackCallbackListener()
        let port = try await listener.start()
        defer { listener.cancel() }

        var req = URLRequest(url: URL(string: "http://127.0.0.1:\(port)/auth/callback?code=abc")!)
        req.httpMethod = "POST"
        let (_, resp) = try await URLSession.shared.data(for: req)
        #expect((resp as! HTTPURLResponse).statusCode == 404)
        #expect(tcpProbe(host: "127.0.0.1", port: Int(port)))
    }

    @Test("a second request after completion is refused")
    func stopsAfterOne() async throws {
        let listener = LoopbackCallbackListener()
        let port = try await listener.start()
        async let target = listener.waitForCallback()
        _ = try await get("http://127.0.0.1:\(port)/auth/callback?code=one")
        #expect(try await target == "/auth/callback?code=one")

        #expect(await portCloses(port))
        await #expect(throws: (any Error).self) {
            _ = try await get("http://127.0.0.1:\(port)/auth/callback?code=two")
        }
    }

    @Test("times out, and frees the port")
    func timesOut() async throws {
        let listener = LoopbackCallbackListener(timeout: 0.3)
        let port = try await listener.start()
        let started = Date()
        await #expect(throws: LoopbackCallbackError.timedOut) {
            _ = try await listener.waitForCallback()
        }
        #expect(Date().timeIntervalSince(started) < 5)
        #expect(await portCloses(port))
    }

    @Test("cancel fails the wait with .cancelled and frees the port")
    func cancelStops() async throws {
        let listener = LoopbackCallbackListener()
        let port = try await listener.start()
        let wait = Task { try await listener.waitForCallback() }
        try await Task.sleep(nanoseconds: 50_000_000)
        listener.cancel()
        await #expect(throws: LoopbackCallbackError.cancelled) {
            _ = try await wait.value
        }
        #expect(await portCloses(port))
    }

    @Test("cancelling the awaiting task stops the listener")
    func taskCancellationStops() async throws {
        let listener = LoopbackCallbackListener()
        let port = try await listener.start()
        let wait = Task { try await listener.waitForCallback() }
        try await Task.sleep(nanoseconds: 50_000_000)
        wait.cancel()
        await #expect(throws: LoopbackCallbackError.cancelled) {
            _ = try await wait.value
        }
        #expect(await portCloses(port))
    }
}
