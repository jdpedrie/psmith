import Foundation
import Testing
@testable import PsmithKit

/// A test run must never read or write the signed-in user's Application
/// Support. Every on-disk store PsmithKit opens by default resolves through
/// `PsmithStorage.supportRoot()`, which a test process redirects.
@Suite("StorageIsolation")
struct StorageIsolationTests {
    private var realSupport: String {
        FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
            .standardizedFileURL.path
    }

    @Test func aTestProcessIsRecognised() {
        #expect(PsmithStorage.isTestProcess)
    }

    @Test func theSupportRootIsOutsideTheUsersApplicationSupport() throws {
        let root = try PsmithStorage.supportRoot().standardizedFileURL.path
        #expect(!root.hasPrefix(realSupport))
        var isDir: ObjCBool = false
        #expect(FileManager.default.fileExists(atPath: root, isDirectory: &isDir) && isDir.boolValue)
    }

    @Test func theRootIsStableWithinOneProcess() throws {
        #expect(try PsmithStorage.supportRoot() == PsmithStorage.supportRoot())
    }

    @Test func theDefaultCacheLivesUnderTheRedirectedRoot() throws {
        let url = try PsmithCache.defaultStoreURL().standardizedFileURL.path
        #expect(!url.hasPrefix(realSupport))
        #expect(url.hasPrefix(try PsmithStorage.supportRoot().standardizedFileURL.path))
        #expect(url.hasSuffix("/Psmith/cache.sqlite"))
    }

    @MainActor @Test func anAccountScopedCacheLivesUnderTheRedirectedRoot() throws {
        let id = UUID()
        let url = try AppModel.accountScopedCacheURL(accountID: id).standardizedFileURL.path
        #expect(!url.hasPrefix(realSupport))
        #expect(url.hasSuffix("Psmith/Accounts/\(id.uuidString)/cache.sqlite"))
    }

    @Test func aFileTokenStoreWritesUnderTheRedirectedRoot() throws {
        let name = "StorageIsolation-\(UUID().uuidString)"
        let store = try FileTokenStore(directoryName: name, filename: "t.token")
        try store.save("abc")
        let redirected = try PsmithStorage.supportRoot().appendingPathComponent(name).appendingPathComponent("t.token")
        #expect(FileManager.default.fileExists(atPath: redirected.path))
        #expect(!FileManager.default.fileExists(atPath: realSupport + "/\(name)"))
        #expect(try store.load() == "abc")
    }
}

extension StorageIsolationTests {
    /// Two app models built without an account must not see each other's
    /// cached answers, or one test's fixture becomes another's offline read.
    @Test func defaultCachesInATestProcessDoNotShareEntries() async throws {
        let a = try PsmithCache()
        let b = try PsmithCache()
        let (ua, ub) = (await a.storeURL, await b.storeURL)
        #expect(ua != ub)
        try await a.set(["one"], kind: "isolation", id: "all", capBytes: 1_000_000)
        #expect(await a.get([String].self, kind: "isolation", id: "all") == ["one"])
        #expect(await b.get([String].self, kind: "isolation", id: "all") == nil)
    }
}
