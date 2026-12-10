import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The Servers pane on a fake server: the registry list, one server's
/// connection fields under a save bar, its connection test, add and
/// delete.
@Suite(.serialized)
@MainActor
struct ServersPaneTests {
    static let size = CGSize(width: 1052, height: 820)

    nonisolated private static func registry() -> [Psmith_V1_MCPServer] {
        [
            ProfilesSettingsFake.server("mcp-github", "GitHub", url: "https://api.example.test:8443/mcp", prefix: "gh_", hasHeaders: true),
            ProfilesSettingsFake.server("mcp-files", "Local files", transport: "stdio", command: "npx",
                                        args: "-y\n@modelcontextprotocol/server-filesystem", hasEnv: true),
            ProfilesSettingsFake.server("mcp-own", "Psmith", transport: "inproc"),
        ]
    }

    private func mount(_ fake: ProfilesSettingsFake) async -> (Bench, BenchWorld) {
        let world = BenchWorld(profiles: fake)
        let bench = await world.mount(ServersPane(model: world.app.mcpServers), size: Self.size)
        await bench.waitForLabel("Add server…")
        await bench.pump(0.4)
        return (bench, world)
    }

    // MARK: Pure

    @Test
    func aServersListLineNamesItsTransportAndHost() {
        #expect(ServersPane.summary(PsmithMCPServer(id: "1", name: "A", transport: "http", url: "https://api.example.test/mcp")) == "http · api.example.test")
        #expect(ServersPane.summary(PsmithMCPServer(id: "1", name: "A", transport: "http", url: "http://localhost:8080/x")) == "http · localhost:8080")
        #expect(ServersPane.summary(PsmithMCPServer(id: "1", name: "A", transport: "http", url: "not a url")) == "http · not a url",
                "a URL with no host is shown as typed")
        #expect(ServersPane.summary(PsmithMCPServer(id: "1", name: "A", transport: "stdio", command: "uvx")) == "stdio · uvx")
        #expect(ServersPane.summary(PsmithMCPServer(id: "1", name: "A", transport: "inproc")) == "in-process")
    }

    // MARK: The list

    @Test
    func theListSummarizesEachServerAndAClickShowsThatTransportsFields() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        #expect(bench.has("GitHub, http · api.example.test:8443"))
        #expect(bench.has("Local files, stdio · npx"))
        #expect(bench.has("Psmith, in-process"))
        #expect(world.app.mcpServers.selectedID == "mcp-github", "the first server opens by itself")
        #expect(bench.field("Name")?.stringValue == "GitHub")
        #expect(bench.field("URL")?.stringValue == "https://api.example.test:8443/mcp")
        #expect(bench.field("Tool prefix")?.stringValue == "gh_")
        #expect(bench.has("Saved"), "the headers are stored and never shown")
        #expect(bench.field("Command") == nil)
        #expect(!bench.has("Save"))
        bench.snapshot("http")

        await bench.click("Local files, stdio · npx")
        await bench.waitFor("the stdio server never opened") { bench.field("Command")?.stringValue == "npx" }
        #expect(bench.field("URL") == nil)
        #expect(bench.editors().first?.string == "-y\n@modelcontextprotocol/server-filesystem")
        #expect(bench.has("KEY=VALUE per line. The command sees nothing else."))
        bench.snapshot("stdio")

        await bench.click("Psmith, in-process")
        await bench.waitForLabel("Uses this Psmith server's own MCP tools. Nothing to set.")
        #expect(bench.field("URL") == nil && bench.field("Command") == nil)
    }

    @Test
    func withNoServersThePaneSaysSoAndAddingOneRegistersIt() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        #expect(bench.has("No servers yet"))
        bench.snapshot("empty")

        await bench.click("Add server…")
        await bench.waitForLabel("Add a server")
        #expect(!bench.isEnabled("Add Server"), "no name yet")
        #expect(!bench.has("Test Connection"), "nothing to test until it exists")
        #expect(!bench.has("Delete…"))
        await bench.fill("Name", "  Files ")
        await bench.click("Command")
        await bench.fill("Command", "npx")
        guard await bench.waitFor("no argument and environment editors", { bench.editors().count == 2 }) else { return }
        await bench.type("-y\n@scope/server", into: bench.editors()[0])
        await bench.type("ROOT=/srv", into: bench.editors()[1])
        await bench.fill("Tool prefix", "fs_")
        bench.snapshot("adding")
        await bench.click("Add Server")
        guard await bench.waitFor("the server never reached the server", { fake.serverSaves.count == 1 }) else { return }
        let sent = fake.serverSaves[0]
        #expect(sent.id.isEmpty)
        #expect(sent.name == "Files", "the name is trimmed")
        #expect(sent.transport == "stdio")
        #expect(sent.command == "npx")
        #expect(sent.args == "-y\n@scope/server")
        #expect(sent.env == "ROOT=/srv")
        #expect(!sent.hasHeaders, "nothing typed, nothing sent")
        #expect(sent.toolPrefix == "fs_")
        await bench.waitForLabel("Test Connection")
        #expect(world.app.mcpServers.selectedID == "mcp-new-1")
        #expect(!world.app.mcpServers.isAddingNew)
        #expect(bench.has("Files, stdio · npx"))
        #expect(bench.has("Saved"), "the environment it was added with is stored")
        #expect(!bench.has("Save"), "a server just added has nothing unsaved")
    }

    @Test
    func cancelLeavesAddingAndARefusedAddSaysWhy() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        await bench.click("Add server…")
        await bench.waitForLabel("Add a server")
        await bench.click("Cancel")
        await bench.waitFor("cancel didn't go back to the first server") { bench.field("Name")?.stringValue == "GitHub" }
        #expect(!world.app.mcpServers.isAddingNew)

        fake.backend.fail("ProfilesService/UpsertMCPServer", code: "already_exists", "a server named GitHub exists")
        await bench.click("Add server…")
        await bench.fill("Name", "GitHub")
        await bench.click("Add Server")
        await bench.waitForLabel("Couldn't add the server")
        #expect(bench.has(containing: "a server named GitHub exists"))
        #expect(world.app.mcpServers.isAddingNew, "the form stays so it can be fixed")
    }

    // MARK: Editing

    @Test
    func anEditHoldsTheTestUntilSavedAndDiscardPutsItBack() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        #expect(bench.isEnabled("Test Connection"))
        await bench.fill("Name", "GitHub Enterprise")
        await bench.fill("Tool prefix", "ghe_")
        await bench.waitForLabel("Name and 1 more changed", timeout: 3)
        #expect(!bench.isEnabled("Test Connection"), "the test runs the saved record")
        await bench.click("Discard")
        await bench.waitForNoLabel("Save")
        #expect(bench.field("Name")?.stringValue == "GitHub")
        #expect(bench.field("Tool prefix")?.stringValue == "gh_")
        #expect(fake.serverSaves.isEmpty)

        await bench.fill("Name", "GitHub Enterprise")
        await bench.fill("URL", "https://ghe.example.test/mcp")
        await bench.click("Save")
        guard await bench.waitFor("the edit never reached the server", { fake.serverSaves.count == 1 }) else { return }
        let sent = fake.serverSaves[0]
        #expect(sent.id == "mcp-github")
        #expect(sent.name == "GitHub Enterprise")
        #expect(sent.url == "https://ghe.example.test/mcp")
        #expect(!sent.hasHeaders, "untouched headers are left as stored")
        await bench.waitForNoLabel("Save")
        #expect(bench.field("Name")?.stringValue == "GitHub Enterprise", "the field keeps the saved name")
        #expect(bench.has("GitHub Enterprise, http · ghe.example.test"))
        #expect(bench.has("Saved"))
    }

    @Test
    func storedHeadersAreClearedOrReplacedOnSave() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        await bench.click("Clear")
        await bench.waitForLabel("Clears when you save")
        #expect(bench.has("Headers changed"))
        bench.snapshot("clearing-headers")
        await bench.click("Save")
        guard await bench.waitFor("the clear never reached the server", { fake.serverSaves.count == 1 }) else { return }
        #expect(fake.serverSaves[0].hasHeaders && fake.serverSaves[0].headers.isEmpty, "an explicit empty value clears the secret")
        await bench.waitForNoLabel("Save")
        #expect(!bench.has("Saved"))
        #expect(!bench.has("Clears when you save"))

        guard await bench.waitFor("no headers editor", { bench.editors().count == 1 }) else { return }
        await bench.type("Authorization: Bearer new", into: bench.editors()[0])
        await bench.waitForLabel("Headers changed", timeout: 3)
        await bench.click("Save")
        guard await bench.waitFor("the new headers never reached the server", { fake.serverSaves.count == 2 }) else { return }
        #expect(fake.serverSaves[1].headers == "Authorization: Bearer new")
        await bench.waitForLabel("Saved")
        #expect(bench.editors()[0].string.isEmpty, "the typed secret is not kept once saved")
    }

    @Test
    func aStdioServersEnvironmentClearsAndSwitchingTransportIsAChange() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        await bench.click("Local files, stdio · npx")
        await bench.waitFor("the stdio server never opened") { bench.field("Command")?.stringValue == "npx" }
        await bench.click("Clear")
        await bench.waitForLabel("Environment changed")
        await bench.fill("Command", "uvx")
        await bench.type("mcp-server-files", into: bench.editors()[0])
        await bench.waitForLabel("Command and 2 more changed", timeout: 3)
        await bench.click("Save")
        guard await bench.waitFor("the edit never reached the server", { fake.serverSaves.count == 1 }) else { return }
        #expect(fake.serverSaves[0].command == "uvx")
        #expect(fake.serverSaves[0].args == "mcp-server-files")
        #expect(fake.serverSaves[0].hasEnv && fake.serverSaves[0].env.isEmpty)
        await bench.waitForNoLabel("Save")

        await bench.click("In-process")
        await bench.waitForLabel("Transport changed")
        await bench.click("Save")
        guard await bench.waitFor("the transport never reached the server", { fake.serverSaves.count == 2 }) else { return }
        #expect(fake.serverSaves[1].transport == "inproc")
        await bench.waitForLabel("Local files, in-process")
    }

    @Test
    func aRefusedSaveSaysWhyAndKeepsTheEdit() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        fake.backend.fail("ProfilesService/UpsertMCPServer", code: "invalid_argument", "url must be http or https")
        await bench.fill("URL", "ftp://example.test")
        await bench.click("Save")
        await bench.waitForLabel("Couldn't save")
        #expect(bench.has(containing: "url must be http or https"))
        #expect(bench.field("URL")?.stringValue == "ftp://example.test")
        #expect(bench.has("Save"))
    }

    // MARK: Test connection

    @Test
    func theConnectionTestListsToolsAndMarksTheServerInTheList() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        var ok = Psmith_V1_TestMCPServerResponse()
        ok.ok = true
        ok.toolNames = (1...14).map { "gh_tool_\($0)" }
        fake.backend.stub("ProfilesService/TestMCPServer", ok)
        let (bench, world) = await mount(fake)
        defer { bench.close() }
        #expect(!bench.has("Connection"), "no result until a test runs")
        await bench.click("Test Connection")
        await bench.waitForLabel("Connected · 14 tools · tested just now")
        let sent: [Psmith_V1_TestMCPServerRequest] = fake.backend.requests("ProfilesService/TestMCPServer")
        #expect(sent.first?.id == "mcp-github")
        #expect(bench.has("gh_tool_12"))
        #expect(!bench.has("gh_tool_13"), "twelve chips, then a count")
        #expect(bench.has("+2 more"))
        #expect(world.app.mcpServers.testStates["mcp-github"] != nil)
        bench.snapshot("connected")

        ok.toolNames = ["search"]
        fake.backend.stub("ProfilesService/TestMCPServer", ok)
        await bench.click("Test Connection")
        await bench.waitForLabel("Connected · 1 tool · tested just now")
        #expect(!bench.has(containing: "more"))

        ok.toolNames = []
        fake.backend.stub("ProfilesService/TestMCPServer", ok)
        await bench.click("Test Connection")
        await bench.waitForLabel("Connected · 0 tools · tested just now")
    }

    @Test
    func aFailedConnectionTestShowsTheServersReason() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        var bad = Psmith_V1_TestMCPServerResponse()
        bad.errorMessage = "401 Unauthorized from api.example.test"
        fake.backend.stub("ProfilesService/TestMCPServer", bad)
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        await bench.click("Test Connection")
        await bench.waitForLabel("Couldn't connect")
        #expect(bench.has("401 Unauthorized from api.example.test"))
        bench.snapshot("connection-failed")

        // The call itself failing reads the same way, with the transport's error.
        fake.backend.fail("ProfilesService/TestMCPServer", code: "unavailable", "psmithd is restarting")
        await bench.click("Test Connection")
        await bench.waitForLabel(containing: "psmithd is restarting")
        #expect(bench.has("Couldn't connect"))
    }

    // MARK: Delete

    @Test
    func deleteAsksInItsRowAndRemovesTheServer() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        await bench.click("Delete…")
        await bench.waitForLabel("Delete GitHub?")
        bench.snapshot("confirm-delete")
        await bench.click("Cancel")
        await bench.waitForLabel("Delete…")
        #expect(fake.backend.count("ProfilesService/DeleteMCPServer") == 0)

        await bench.click("Delete…")
        await bench.click("Delete Server")
        guard await bench.waitFor("the delete never reached the server", { fake.backend.count("ProfilesService/DeleteMCPServer") == 1 }) else { return }
        let sent: [Psmith_V1_DeleteMCPServerRequest] = fake.backend.requests("ProfilesService/DeleteMCPServer")
        #expect(sent.first?.id == "mcp-github")
        await bench.waitFor("the list still shows it") { !bench.has("GitHub, http · api.example.test:8443") }
        // The next server takes its place; the pane doesn't claim there are none.
        await bench.waitFor("the next server never opened") { bench.field("Name")?.stringValue == "Local files" }
        #expect(!bench.has("No servers yet"))
    }

    @Test
    func deletingTheLastServerLeavesTheEmptyPage() async throws {
        let fake = try ProfilesSettingsFake(servers: [Self.registry()[2]])
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        await bench.click("Delete…")
        await bench.click("Delete Server")
        await bench.waitForLabel("No servers yet")
        #expect(!bench.has("Psmith, in-process"))
    }

    @Test
    func aRefusedDeleteSaysWhyAndKeepsTheServer() async throws {
        let fake = try ProfilesSettingsFake(servers: Self.registry())
        defer { fake.stop() }
        let (bench, _) = await mount(fake)
        defer { bench.close() }
        fake.backend.fail("ProfilesService/DeleteMCPServer", code: "unavailable", "psmithd is restarting")
        await bench.click("Delete…")
        await bench.click("Delete Server")
        await bench.waitForLabel("Couldn't save")
        #expect(bench.has(containing: "psmithd is restarting"))
        #expect(bench.has("GitHub, http · api.example.test:8443"))
        #expect(bench.field("Name")?.stringValue == "GitHub")
    }
}
