import Foundation
import Testing
@testable import PsmithKit

/// The files_* device tools against a real folder. The bookmark lives
/// in the test process's own defaults domain and is cleared after each
/// test; the folder is a fresh temp directory.
@Suite("Files device tools", .serialized)
struct FilesToolsTests {

    /// A bookmarked temp vault, torn down when the test ends.
    final class Vault {
        let root: URL
        init() throws {
            // Resolve symlinks (/var → /private/var) so the paths the
            // enumerator yields share the bookmark's prefix.
            root = FileManager.default.temporaryDirectory
                .appendingPathComponent("psmith-vault-\(UUID().uuidString)", isDirectory: true)
            try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
            try FilesFolderBookmark.save(folderURL: root)
            FilesTools.syncRegistration()
        }
        deinit {
            FilesFolderBookmark.clear()
            FilesTools.syncRegistration()
            try? FileManager.default.removeItem(at: root)
        }
        func write(_ rel: String, _ text: String) throws {
            let url = root.appendingPathComponent(rel)
            try FileManager.default.createDirectory(
                at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
            try text.write(to: url, atomically: true, encoding: .utf8)
        }
        func read(_ rel: String) throws -> String {
            try String(contentsOf: root.appendingPathComponent(rel), encoding: .utf8)
        }
    }

    func call(_ tool: String, _ input: String) async throws -> [String: Any] {
        let handler = try #require(DeviceToolRegistry.shared.handler(for: tool))
        let out = try await handler(Data(input.utf8))
        return try #require(try JSONSerialization.jsonObject(with: out) as? [String: Any])
    }

    func expectError(_ tool: String, _ input: String, _ expected: String) async {
        do {
            _ = try await call(tool, input)
            Issue.record("\(tool) \(input): expected an error")
        } catch {
            #expect(String(describing: error) == expected)
        }
    }

    // MARK: - Registration follows the bookmark

    @Test("the tools are registered only while a folder is bookmarked")
    func registrationFollowsBookmark() throws {
        let names = ["files_append_note", "files_create_note", "files_list_notes", "files_read_note", "files_search_text"]
        FilesFolderBookmark.clear()
        FilesTools.syncRegistration()
        #expect(!FilesFolderBookmark.isSet)
        #expect(!FilesTools.isAvailable)
        #expect(FilesFolderBookmark.resolve() == nil)
        #expect(DeviceToolRegistry.shared.registeredNames().filter { $0.hasPrefix("files_") }.isEmpty)

        do {
            let vault = try Vault()
            #expect(FilesFolderBookmark.isSet)
            #expect(FilesTools.isAvailable)
            #expect(FilesFolderBookmark.resolve()?.standardizedFileURL.path == vault.root.standardizedFileURL.path)
            #expect(DeviceToolRegistry.shared.registeredNames().filter { $0.hasPrefix("files_") } == names)
        }
        #expect(!FilesFolderBookmark.isSet)
        #expect(DeviceToolRegistry.shared.registeredNames().filter { $0.hasPrefix("files_") }.isEmpty)
    }

    @Test("a handler called with no bookmark reports that none is configured")
    func notConfigured() async throws {
        FilesFolderBookmark.clear()
        FilesTools.register()
        defer { FilesTools.unregister() }
        await expectError("files_list_notes", "{}",
            "no Obsidian vault is bookmarked on this device — open Settings → Obsidian and pick your vault folder")
        #expect(throws: (any Error).self) {
            _ = try FilesFolderBookmark.withVault { $0 }
        }
    }

    @Test("a bookmark whose folder is gone resolves to nothing")
    func staleBookmark() throws {
        let gone = FileManager.default.temporaryDirectory
            .appendingPathComponent("psmith-vault-gone-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: gone, withIntermediateDirectories: true)
        try FilesFolderBookmark.save(folderURL: gone)
        defer { FilesFolderBookmark.clear() }
        #expect(FilesFolderBookmark.resolve() != nil)
        try FileManager.default.removeItem(at: gone)
        #expect(FilesFolderBookmark.isSet)
        #expect(FilesFolderBookmark.resolve() == nil)
    }

    @Test("saving a bookmark for a path that doesn't exist throws and stores nothing")
    func saveMissingFolder() {
        FilesFolderBookmark.clear()
        let missing = URL(fileURLWithPath: "/nonexistent/psmith-\(UUID().uuidString)")
        #expect(throws: (any Error).self) { try FilesFolderBookmark.save(folderURL: missing) }
        #expect(!FilesFolderBookmark.isSet)
    }

    // MARK: - list

    @Test("list: markdown only, sorted, vault-relative; folder and recursive narrow it")
    func list() async throws {
        let vault = try Vault()
        try vault.write("b.md", "b")
        try vault.write("a.md", "a")
        try vault.write("notes.txt", "not markdown")
        try vault.write(".hidden.md", "hidden")
        try vault.write("daily/2026-01-01.md", "d1")
        try vault.write("daily/deep/x.md", "x")

        let all = try await call("files_list_notes", "")
        #expect(all["notes"] as? [String] == ["a.md", "b.md", "daily/2026-01-01.md", "daily/deep/x.md"])

        let top = try await call("files_list_notes", #"{"recursive":false}"#)
        #expect(top["notes"] as? [String] == ["a.md", "b.md"])

        let daily = try await call("files_list_notes", #"{"folder":"/daily/"}"#)
        #expect(daily["notes"] as? [String] == ["daily/2026-01-01.md", "daily/deep/x.md"])

        let dailyFlat = try await call("files_list_notes", #"{"folder":"daily","recursive":false}"#)
        #expect(dailyFlat["notes"] as? [String] == ["daily/2026-01-01.md"])

        let blank = try await call("files_list_notes", #"{"folder":" / "}"#)
        #expect((blank["notes"] as? [String])?.count == 4)

        let missing = try await call("files_list_notes", #"{"folder":"nope"}"#)
        #expect(missing["notes"] as? [String] == [])

        await expectError("files_list_notes", #"{"folder":"../outside"}"#, "path '../outside' escapes the vault root")
    }

    // MARK: - read

    @Test("read: returns the content, tolerates a missing .md and a leading slash")
    func read() async throws {
        let vault = try Vault()
        try vault.write("daily/log.md", "line one\nline two")

        let exact = try await call("files_read_note", #"{"path":"daily/log.md"}"#)
        #expect(exact["content"] as? String == "line one\nline two")
        #expect(exact["path"] as? String == "daily/log.md")

        let noExt = try await call("files_read_note", #"{"path":"/daily/log"}"#)
        #expect(noExt["content"] as? String == "line one\nline two")
    }

    @Test("read: refuses a missing note, an empty path and traversal")
    func readRefusals() async throws {
        let vault = try Vault()
        try vault.write("a.md", "a")
        await expectError("files_read_note", #"{"path":"nope.md"}"#, "note 'nope.md' not found in vault")
        await expectError("files_read_note", #"{"path":" / "}"#, "path ' / ' escapes the vault root")
        await expectError("files_read_note", #"{"path":"../a.md"}"#, "path '../a.md' escapes the vault root")
        do {
            _ = try await call("files_read_note", "{}")
            Issue.record("expected a decoding error for a missing path")
        } catch is DecodingError {
        } catch {
            Issue.record("unexpected error \(error)")
        }
    }

    // MARK: - create

    @Test("create: writes the note and its parent folders, reports the byte count")
    func create() async throws {
        let vault = try Vault()
        let out = try await call("files_create_note", #"{"path":"projects/new/idea","content":"héllo"}"#)
        #expect(out["path"] as? String == "projects/new/idea")
        #expect(out["bytes"] as? Int == 6)
        #expect(try vault.read("projects/new/idea.md") == "héllo")
    }

    @Test("create: refuses an existing note unless overwrite is set")
    func createOverwrite() async throws {
        let vault = try Vault()
        try vault.write("a.md", "original")
        await expectError("files_create_note", #"{"path":"a.md","content":"new"}"#,
            "note 'a.md' already exists (pass overwrite=true to replace)")
        await expectError("files_create_note", #"{"path":"a.md","content":"new","overwrite":false}"#,
            "note 'a.md' already exists (pass overwrite=true to replace)")
        #expect(try vault.read("a.md") == "original")

        _ = try await call("files_create_note", #"{"path":"a.md","content":"new","overwrite":true}"#)
        #expect(try vault.read("a.md") == "new")

        let outside = vault.root.deletingLastPathComponent().appendingPathComponent("escape-\(vault.root.lastPathComponent).md")
        await expectError("files_create_note", #"{"path":"../\#(outside.lastPathComponent)","content":"x"}"#,
            "path '../\(outside.lastPathComponent)' escapes the vault root")
        #expect(!FileManager.default.fileExists(atPath: outside.path))
        try? FileManager.default.removeItem(at: outside)
    }

    // MARK: - append

    @Test("append: separates with one blank line whatever the note ended with", arguments: [
        ("first", "first\n\nmore"),
        ("first\n", "first\n\nmore"),
        ("first\n\n", "first\n\nmore"),
        ("", "more"),
    ])
    func append(existing: String, expected: String) async throws {
        let vault = try Vault()
        try vault.write("log.md", existing)
        let out = try await call("files_append_note", #"{"path":"log.md","content":"more"}"#)
        #expect(try vault.read("log.md") == expected)
        #expect(out["bytes"] as? Int == expected.utf8.count)
        #expect(out["path"] as? String == "log.md")
    }

    @Test("append: a note that doesn't exist is an error, nothing is created")
    func appendMissing() async throws {
        let vault = try Vault()
        await expectError("files_append_note", #"{"path":"log.md","content":"more"}"#, "note 'log.md' not found in vault")
        #expect(!FileManager.default.fileExists(atPath: vault.root.appendingPathComponent("log.md").path))
    }

    // MARK: - search

    @Test("search: case-insensitive, one hit per note, excerpt collapsed and elided")
    func search() async throws {
        let vault = try Vault()
        let padding = String(repeating: "x", count: 200)
        try vault.write("short.md", "The Quick\nbrown   fox")
        try vault.write("long.md", padding + " quick " + padding)
        try vault.write("miss.md", "nothing to see")
        try vault.write("twice.md", "quick and quick again")

        let out = try await call("files_search_text", #"{"query":"QUICK"}"#)
        #expect(out["query"] as? String == "QUICK")
        let hits = try #require(out["hits"] as? [[String: String]])
        #expect(Set(hits.compactMap { $0["path"] }) == ["short.md", "long.md", "twice.md"])

        let short = try #require(hits.first { $0["path"] == "short.md" })
        #expect(short["excerpt"] == "The Quick brown fox")

        let long = try #require(hits.first { $0["path"] == "long.md" })
        let excerpt = try #require(long["excerpt"])
        #expect(excerpt.hasPrefix("…") && excerpt.hasSuffix("…"))
        #expect(excerpt.contains(" quick "))
        // 80 characters either side of the 5-character match, plus the two ellipses.
        #expect(excerpt.count == 167)
    }

    @Test("search: the limit caps hits and is clamped to 1...50; an empty query is refused")
    func searchLimit() async throws {
        let vault = try Vault()
        for i in 0..<60 { try vault.write("n\(i).md", "needle \(i)") }

        let two = try await call("files_search_text", #"{"query":"needle","limit":2}"#)
        #expect((two["hits"] as? [Any])?.count == 2)
        let dflt = try await call("files_search_text", #"{"query":"needle"}"#)
        #expect((dflt["hits"] as? [Any])?.count == 10)
        let zero = try await call("files_search_text", #"{"query":"needle","limit":0}"#)
        #expect((zero["hits"] as? [Any])?.count == 1)
        let huge = try await call("files_search_text", #"{"query":"needle","limit":500}"#)
        #expect((huge["hits"] as? [Any])?.count == 50)
        let none = try await call("files_search_text", #"{"query":"absent"}"#)
        #expect((none["hits"] as? [Any])?.isEmpty == true)

        await expectError("files_search_text", #"{"query":""}"#, "query is required")
    }

    @Test("vault errors read the way the model sees them")
    func errorDescriptions() {
        #expect(String(describing: ObsidianVaultError.accessDenied)
            == "the saved vault bookmark could not be accessed (folder may have moved)")
        #expect(String(describing: ObsidianVaultError.noteNotFound("a")) == "note 'a' not found in vault")
        #expect(String(describing: ObsidianVaultError.noteAlreadyExists("a"))
            == "note 'a' already exists (pass overwrite=true to replace)")
        #expect(String(describing: ObsidianVaultError.outsideVault("../a")) == "path '../a' escapes the vault root")
    }
}
