import Foundation
import Testing
@testable import PsmithKit

/// ServerURLStore is a process-wide singleton over the test process's
/// own defaults domain. The test puts back whatever it found.
@Suite("Server URL store", .serialized)
@MainActor
struct ServerURLStoreTests {
    static let key = "psmith.server.url"

    @Test("setting persists; reset forgets and falls back to the environment or the local default")
    func setAndReset() {
        let store = ServerURLStore.shared
        let before = UserDefaults.standard.string(forKey: Self.key)
        defer {
            if let before, let url = URL(string: before) { store.current = url } else { store.reset() }
            if before == nil { UserDefaults.standard.removeObject(forKey: Self.key) }
        }

        let chosen = URL(string: "https://psmith.example.test:8443")!
        store.current = chosen
        #expect(store.current == chosen)
        #expect(UserDefaults.standard.string(forKey: Self.key) == "https://psmith.example.test:8443")

        store.reset()
        let fallback = ProcessInfo.processInfo.environment["PSMITH_HOST"].flatMap(URL.init(string:))
            ?? URL(string: "http://127.0.0.1:8080")!
        #expect(store.current == fallback)
        // Nothing persisted: the next launch resolves the chain again
        // instead of reading back a frozen copy of today's fallback.
        #expect(UserDefaults.standard.string(forKey: Self.key) == nil)
    }
}
