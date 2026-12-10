import Foundation

/// Where PsmithKit keeps files on disk: the response cache, the per-account
/// caches and the session-token files.
///
/// Every default location resolves through `supportRoot()`. In the app that
/// is the user's Application Support. In a test process it is a directory
/// made for that process, so a test can never read or overwrite what the
/// signed-in user's app stored. Without this, a suite's fixtures land in the
/// real cache, and the next run (or the app itself, offline) reads them back.
public enum PsmithStorage {
    /// True when a test framework is loaded into this process. The iOS test
    /// bundle runs inside the app, so this is the app's own process there.
    public static let isTestProcess: Bool =
        NSClassFromString("XCTestCase") != nil
        || ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
        || ProcessInfo.processInfo.environment["XCTestBundlePath"] != nil

    private static let testRoot: URL = FileManager.default.temporaryDirectory
        .appendingPathComponent("psmith-test-support-\(ProcessInfo.processInfo.processIdentifier)-\(UUID().uuidString)", isDirectory: true)

    /// The directory default stores are created under. Created if missing.
    public static func supportRoot() throws -> URL {
        let fm = FileManager.default
        if isTestProcess {
            try fm.createDirectory(at: testRoot, withIntermediateDirectories: true)
            return testRoot
        }
        return try fm.url(for: .applicationSupportDirectory, in: .userDomainMask, appropriateFor: nil, create: true)
    }

    /// The directory the account-less cache is created under. The app has
    /// one, shared by every launch. A test process gets a new one per call:
    /// app models built side by side in one run would otherwise read each
    /// other's cached answers as their own offline data.
    static func defaultCacheParent() throws -> URL {
        let root = try supportRoot()
        guard isTestProcess else { return root }
        return root.appendingPathComponent("default-\(UUID().uuidString)", isDirectory: true)
    }
}
