import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI
import SwiftProtobuf

/// The Settings root and the Files page over a fake psmithd, and the
/// formatting the Settings rows share.
@MainActor
final class SettingsRootFakeTests: FakeServerCase {

    // MARK: Root

    func testRootRowsSummariseWhatTheServerHolds() async throws {
        fake.on("AuthService/Probe", .message(Psmith_V1_ProbeResponse.with { $0.server = "psmithd"; $0.version = "0.14.2" }))
        fake.on("ModelProvidersService/ListProviderCosts", .message(Psmith_V1_ListProviderCostsResponse.with { $0.grandTotalUsd = 41.2 }))
        fake.on("LangfuseService/GetLangfuseConfig", .message(Psmith_V1_GetLangfuseConfigResponse.with { $0.config = .with { $0.enabled = true } }))
        fake.on("EmbedderService/GetEmbedderConfig", .message(Psmith_V1_GetEmbedderConfigResponse.with { $0.config = .with { $0.enabled = false } }))
        fake.on("SpeechService/GetSpeechConfig", .message(Psmith_V1_GetSpeechConfigResponse.with {
            $0.config = .with { $0.kind = "openai-compatible"; $0.voice = "alloy" }
        }))
        fake.on("ProfilesService/ListPluginTypes", .message(Psmith_V1_ListPluginTypesResponse.with {
            $0.pluginTypes = [.with { $0.name = "memory" }, .with { $0.name = "brave_search" }, .with { $0.name = "mcp:linear" }]
        }))
        fake.on("ProfilesService/ListMCPServers", .message(Psmith_V1_ListMCPServersResponse.with {
            $0.servers = [.with { $0.id = "mcp-linear"; $0.name = "Linear" }]
        }))
        page { SettingsRoot() }
        await waitForLabel("Server 0.14.2")
        await waitForLabel("$41.20 in")
        await waitForLabel("OpenAI · alloy")

        let costs: Psmith_V1_ListProviderCostsRequest = try XCTUnwrap(fake.last("ModelProvidersService/ListProviderCosts"))
        XCTAssertEqual(costs.since.instant, Calendar.current.dateInterval(of: .month, for: .now)?.start,
                       "the root's spend is this calendar month's")
        XCTAssertFalse(costs.hasUntil)
        // Two built-in plugins and one server; the MCP plugin type isn't counted twice.
        XCTAssertTrue(labels().contains { $0.hasPrefix("Plugins") && $0.contains("3") }, "\(labels())")
        XCTAssertTrue(labels().contains { $0.hasPrefix("Servers") && $0.contains("1") })
        XCTAssertTrue(labels().contains { $0.hasPrefix("Langfuse") && $0.contains("On") })
        XCTAssertTrue(labels().contains { $0.hasPrefix("Embedder") && $0.contains("Off") })
    }

    func testRootSaysWhenTheServerCannotBeReached() async throws {
        fake.on("AuthService/Probe", .unavailable())
        page { SettingsRoot() }
        await waitForLabel("Server unreachable")

        fake.on("AuthService/Probe", .message(Psmith_V1_ProbeResponse()))
        page { SettingsRoot() }
        await waitForLabel("Server dev")
    }

    func testRootSearchFiltersByNameAndKeywordAndClears() async throws {
        page { SettingsRoot() }
        await waitFor("no search field") { self.field("Search settings") != nil }
        await type("voice", into: try XCTUnwrap(field("Search settings")))
        await waitFor("a keyword didn't find Speech") { self.hasText("Speech") && !self.hasText("Profiles") }
        await type("zzz", into: try XCTUnwrap(field("Search settings")))
        await waitForLabel("No settings match “zzz”.")
        await press("Clear search")
        await waitFor("clearing didn't bring the rows back") { self.hasText("Profiles") && self.hasText("General") }
    }

    func testRootOpensProfilesForAPendingProfile() async throws {
        fake.on("ProfilesService/ListProfiles", .message(Psmith_V1_ListProfilesResponse.with {
            $0.profiles = [.with { $0.id = "p-1"; $0.name = "Coding" }]
        }))
        let navigator = iOSNavigator()
        page(navigator: navigator) { SettingsRoot() }
        await waitForLabel("General")
        navigator.pendingProfileSelection = "p-1"
        await waitForLabel("Favorites sort first.")
        await waitFor("the profile never opened: \(labels())") { self.field(holding: "Coding") != nil }
        XCTAssertNil(navigator.pendingProfileSelection)
        ProfileDraft.discard(ProfileDraft.draft(for: app.profiles.profile(id: "p-1")))
    }

    func testRootCountsComeFromWhatTheAppHolds() {
        let board = SettingsBoard.app()
        var s = SettingsRootSummary()
        s.fillCounts(from: board)
        XCTAssertEqual(s.models, "4 providers · 22")
        XCTAssertEqual(s.profiles, "6")
        XCTAssertEqual(s.plugins, "9", "seven built in and two servers")
        XCTAssertEqual(s.servers, "1 of 2 up")
        XCTAssertNotNil(s.serversDot)

        board.mcpServers.testStates = [:]
        var untested = SettingsRootSummary()
        untested.fillCounts(from: board)
        XCTAssertEqual(untested.servers, "2")
        XCTAssertNil(untested.serversDot)

        var empty = SettingsRootSummary()
        empty.fillCounts(from: fakeApp(fake))
        XCTAssertNil(empty.models)
        XCTAssertNil(empty.profiles)
        XCTAssertNil(empty.plugins)
        XCTAssertNil(empty.servers)

        let one = SnapshotStubs.makeAppModel()
        var single = SettingsRootSummary()
        single.fillCounts(from: one)
        XCTAssertEqual(single.models, "1 provider · 1")
    }

    // MARK: Formatting

    func testSettingsFormat() {
        XCTAssertEqual(SettingsFormat.usd(41.2), "$41.20")
        XCTAssertEqual(SettingsFormat.usd(0), "$0.00")
        XCTAssertEqual(SettingsFormat.bytes(512 * 1024), "512 KB")
        XCTAssertEqual(SettingsFormat.bytes(Int(38.4 * 1_048_576)), "38.4 MB")
        XCTAssertEqual(SettingsFormat.unsaved(0), "1 unsaved change")
        XCTAssertEqual(SettingsFormat.unsaved(1), "1 unsaved change")
        XCTAssertEqual(SettingsFormat.unsaved(4), "4 unsaved changes")
        XCTAssertEqual(SettingsFormat.speechKind(PsmithSpeechConfig.kindAppleLocal), "On-device (Apple)")
        XCTAssertEqual(SettingsFormat.speechKind("grok"), "Grok (xAI)")
        XCTAssertEqual(SettingsFormat.speechKind("openai-compatible"), "OpenAI-compatible")
        XCTAssertEqual(SettingsFormat.speechKind("elevenlabs"), "elevenlabs")
    }

    func testRelativeTimes() {
        var c = DateComponents()
        c.year = 2026; c.month = 3; c.day = 14; c.hour = 15
        let now = Calendar.current.date(from: c)!
        XCTAssertEqual(SettingsFormat.relative(now.addingTimeInterval(-30), now: now), "Just now")
        XCTAssertEqual(SettingsFormat.relative(now.addingTimeInterval(-240), now: now), "4 min ago")
        XCTAssertEqual(SettingsFormat.relative(now.addingTimeInterval(-3 * 3_600), now: now), "3 hr ago")
        XCTAssertEqual(SettingsFormat.relative(now.addingTimeInterval(-20 * 3_600), now: now), "Yesterday")
        let old = now.addingTimeInterval(-5 * 86_400)
        XCTAssertEqual(SettingsFormat.relative(old, now: now), old.formatted(date: .abbreviated, time: .omitted))
    }

    func testCostRangeLabels() {
        XCTAssertEqual(CostRangeOption.allCases.map(\.label), ["Day", "Week", "Month", "Year", "Custom"])
        XCTAssertEqual(CostRangeOption.custom.id, "custom")
    }

    // MARK: Files and device tools

    private func call(_ i: Int, tool: String = "calendar_list_events", status: String = "ok", error: String = "",
                      at: Date) -> Psmith_V1_DeviceToolCall {
        .with {
            $0.id = "call-\(i)"
            $0.toolName = tool
            $0.status = status
            $0.errorMessage = error
            $0.inputJson = Data(#"{"path":"Projects/Q4 plan.md"}"#.utf8)
            $0.invokedAt = .at(at)
            $0.completedAt = .at(at.addingTimeInterval(0.18))
        }
    }

    func testFilesActivityListsCallsAndExpandsARow() async throws {
        let now = Date()
        fake.on("DeviceToolsService/ListDeviceToolCalls", .message(Psmith_V1_ListDeviceToolCallsResponse.with {
            $0.calls = [call(1, at: now.addingTimeInterval(-240)),
                        call(2, tool: "files_read_note", status: "error", error: "No note at Projects/Q4 plan.md",
                             at: now.addingTimeInterval(-720))]
        }))
        page { SettingsFiles() }
        await waitFor("the calls never listed") { self.has("files_read_note, error") }
        XCTAssertEqual(value("files_read_note, error"), "Collapsed")
        XCTAssertFalse(hasText("No note at Projects/Q4 plan.md"))
        await press("files_read_note, error")
        await waitForLabel("No note at Projects/Q4 plan.md")
        XCTAssertEqual(value("files_read_note, error"), "Expanded")
        await waitForLabel("\"path\": \"Projects/Q4 plan.md\"")
        await press("files_read_note, error")
        await waitFor("the row stayed open") { !self.hasText("No note at Projects/Q4 plan.md") }

        let first: Psmith_V1_ListDeviceToolCallsRequest = try XCTUnwrap(fake.last("DeviceToolsService/ListDeviceToolCalls"))
        XCTAssertFalse(first.hasBefore)
        XCTAssertEqual(first.limit, 50)
        XCTAssertEqual(fake.count("DeviceToolsService/ListDeviceToolCalls"), 1, "a short page is the end; nothing more to fetch")
    }

    func testFilesActivityEmptyAndFailedThenRetried() async throws {
        page { SettingsFiles() }
        await waitForLabel("No device tool activity yet")

        fake.on("DeviceToolsService/ListDeviceToolCalls", .unavailable("activity is offline"))
        page { SettingsFiles() }
        await waitForLabel("Couldn’t load activity: ")
        await waitForLabel("activity is offline")
        let now = Date()
        fake.on("DeviceToolsService/ListDeviceToolCalls", .message(Psmith_V1_ListDeviceToolCallsResponse.with {
            $0.calls = [call(1, at: now)]
        }))
        await press("Retry")
        await waitFor("retry didn't list the call") { self.has("calendar_list_events, ok") }
    }

    /// A full page isn't the end: reaching the last row asks for the
    /// calls before it, and a repeated row isn't listed twice.
    func testFilesActivityPagesFromTheLastRow() async throws {
        let now = Date()
        let firstPage = (0..<50).map { call($0, at: now.addingTimeInterval(Double(-$0) * 60)) }
        let oldest = now.addingTimeInterval(-49 * 60)
        let older = [firstPage[49], call(99, tool: "reminders_create", at: oldest.addingTimeInterval(-60))]
        fake.on("DeviceToolsService/ListDeviceToolCalls") { body in
            let req = (try? Psmith_V1_ListDeviceToolCallsRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_ListDeviceToolCallsResponse.with {
                $0.calls = req.hasBefore ? older : firstPage
            })
        }
        page { SettingsFiles() }
        await waitForCall("DeviceToolsService/ListDeviceToolCalls", count: 2, timeout: 10)
        let more: Psmith_V1_ListDeviceToolCallsRequest = try XCTUnwrap(fake.last("DeviceToolsService/ListDeviceToolCalls"))
        XCTAssertEqual(more.before.instant.timeIntervalSince(oldest), 0, accuracy: 0.001)
        await waitFor("the next page never listed") { self.has("reminders_create, ok") }
        await spin(0.5)
        XCTAssertEqual(fake.count("DeviceToolsService/ListDeviceToolCalls"), 2, "a short page is the end")
    }

    func testForgettingTheFolderClearsTheBookmarkAndReRegisters() async throws {
        let key = "psmith.obsidian.vaultBookmark.v1"
        let original = UserDefaults.standard.object(forKey: key)
        defer {
            if let original { UserDefaults.standard.set(original, forKey: key) } else { UserDefaults.standard.removeObject(forKey: key) }
            FilesTools.syncRegistration()
        }
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("S3 Vault", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try FilesFolderBookmark.save(folderURL: folder)
        XCTAssertEqual(SettingsFiles.displayPath(), "S3 Vault")

        page { SettingsFiles() }
        await waitForLabel("Folder saved")
        await waitForLabel("S3 Vault")
        await waitForElement("Change folder")
        await press("Forget folder")
        await waitForLabel("Forget this folder?")
        XCTAssertTrue(FilesFolderBookmark.isSet, "the bookmark went before the confirm")
        await press("Cancel")
        XCTAssertTrue(FilesFolderBookmark.isSet)
        await press("Forget folder")
        await press("Forget folder")
        await waitFor("the bookmark stayed") { !FilesFolderBookmark.isSet }
        await waitForLabel("No folder selected")
        await waitForElement("Pick folder")
        await waitForCall("DeviceToolsService/RegisterCapabilities")
        let req: Psmith_V1_RegisterCapabilitiesRequest = try XCTUnwrap(fake.last("DeviceToolsService/RegisterCapabilities"))
        XCTAssertFalse(req.supportedToolNames.contains { $0.hasPrefix("files_") },
                       "the server was still offered files tools: \(req.supportedToolNames)")
    }

    func testActivityDurationReadsInMillisecondsThenSeconds() {
        let t = Date()
        let quick = DeviceToolActivity(id: "1", toolName: "t", status: "ok", input: Data(), invokedAt: t,
                                       completedAt: t.addingTimeInterval(0.042))
        XCTAssertEqual(quick.duration, "42 ms")
        let slow = DeviceToolActivity(id: "2", toolName: "t", status: "timeout", input: Data(), invokedAt: t,
                                      completedAt: t.addingTimeInterval(30))
        XCTAssertEqual(slow.duration, "30.0 s")
    }
}
