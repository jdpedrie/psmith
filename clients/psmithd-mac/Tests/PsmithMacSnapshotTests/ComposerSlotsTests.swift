import Testing
import AppKit
import SwiftUI
import Network
import SwiftProtobuf
@testable import PsmithMac
@testable import PsmithKit
import PsmithUI

/// A loopback HTTP listener for the app's plain JSON endpoints (an
/// elicitation's answer is a POST, not a Connect call). It keeps every
/// request's path and body, and answers with `status`.
final class SlotsJSONServer: @unchecked Sendable {
    struct Call {
        let path: String
        let body: Data
        var json: [String: Any] { ((try? JSONSerialization.jsonObject(with: body)) as? [String: Any]) ?? [:] }
    }

    private let listener: NWListener
    private let queue = DispatchQueue(label: "SlotsJSONServer")
    private let received = Locked<[Call]>([])
    private let open = Locked<[NWConnection]>([])
    let status = Locked<Int>(200)
    let reply = Locked<String>("")
    private var port: UInt16 = 0
    var url: URL { URL(string: "http://127.0.0.1:\(port)")! }
    var calls: [Call] { received.value }

    init() throws {
        let params = NWParameters.tcp
        params.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        listener = try NWListener(using: params)
        let ready = DispatchSemaphore(value: 0)
        listener.stateUpdateHandler = { state in
            switch state {
            case .ready, .failed, .cancelled: ready.signal()
            default: break
            }
        }
        listener.newConnectionHandler = { [weak self] conn in
            guard let self else { return }
            self.open.value.append(conn)
            conn.start(queue: self.queue)
            self.read(conn, Data())
        }
        listener.start(queue: queue)
        _ = ready.wait(timeout: .now() + 5)
        guard case .ready = listener.state, let port = listener.port else {
            throw FakeBackend.Failure("unavailable", "SlotsJSONServer could not bind")
        }
        self.port = port.rawValue
    }

    func stop() {
        listener.cancel()
        open.value.forEach { $0.cancel() }
    }

    private func read(_ conn: NWConnection, _ buffer: Data) {
        conn.receive(minimumIncompleteLength: 1, maximumLength: 1 << 20) { [weak self] chunk, _, done, error in
            guard let self else { return }
            var buffer = buffer
            if let chunk { buffer.append(chunk) }
            if let call = Self.parse(buffer) {
                self.received.value.append(call)
                let code = self.status.value
                let payload = Data(self.reply.value.utf8)
                var out = Data("HTTP/1.1 \(code) X\r\nContent-Type: application/json\r\nContent-Length: \(payload.count)\r\nConnection: close\r\n\r\n".utf8)
                out.append(payload)
                conn.send(content: out, completion: .contentProcessed { _ in conn.cancel() })
                return
            }
            if done || error != nil {
                conn.cancel()
                return
            }
            self.read(conn, buffer)
        }
    }

    /// Nil until the whole body has arrived.
    private static func parse(_ buffer: Data) -> Call? {
        guard let split = buffer.range(of: Data("\r\n\r\n".utf8)),
              let head = String(data: buffer[buffer.startIndex..<split.lowerBound], encoding: .utf8) else { return nil }
        let lines = head.components(separatedBy: "\r\n")
        let parts = lines.first?.split(separator: " ") ?? []
        guard parts.count >= 2 else { return nil }
        var length = 0
        for line in lines.dropFirst() where line.lowercased().hasPrefix("content-length:") {
            length = Int(line.dropFirst("content-length:".count).trimmingCharacters(in: .whitespaces)) ?? 0
        }
        let have = buffer[split.upperBound...]
        guard have.count >= length else { return nil }
        return Call(path: String(parts[1]), body: Data(have.prefix(length)))
    }
}

/// The cards that take the composer's place: an archived conversation, a
/// summary waiting for review, a tool asking for input, and setting up a
/// compression. Each is clicked and typed into for real; what it sends
/// is read off the server.
@Suite(.serialized)
@MainActor
struct ComposerSlotsTests {
    static let width: CGFloat = 768

    // MARK: Fixtures

    static let schema = Data("""
    {"type":"object",
     "properties":{
       "api_key":{"type":"string","format":"password","description":"From the developer console"},
       "org_name":{"type":"string","description":"Optional organisation"},
       "port":{"type":"integer"},
       "remember":{"type":"boolean"}},
     "required":["api_key","remember"]}
    """.utf8)

    static func pending(schema: Data = ComposerSlotsTests.schema) -> StreamHub.PendingElicit {
        StreamHub.PendingElicit(id: "elicit-1", message: "GitHub needs a token to list your repositories.",
                                schemaJSON: schema, source: "GitHub", tool: "list_repos")
    }

    /// An app on the JSON server with one elicitation waiting on conv-1.
    static func elicitApp(_ server: SlotsJSONServer) -> AppModel {
        let app = AppModel(host: server.url, tokenStore: InMemoryTokenStore(), authState: AuthState())
        app.streamHub.seedForPreview(StreamHub.ActiveStream(
            runID: "run-1", conversationID: "conv-1", contextID: "context-conv-1-1", purpose: .assistantResponse,
            pendingElicitations: [pending()]))
        return app
    }

    static func waiting(_ app: AppModel) -> [String] {
        app.streamHub.streams["conv-1"]?.pendingElicitations.map(\.id) ?? []
    }

    private func mountElicit(_ app: AppModel, schema: Data = ComposerSlotsTests.schema) async -> Bench {
        let world = BenchWorld()
        return await Bench.mount(
            world.wrap(MKColumn { ElicitCard(conversationID: "conv-1", pending: Self.pending(schema: schema)) }.padding(.vertical, 24).shellStage(), app: app),
            size: CGSize(width: Self.width, height: 320))
    }

    private func switches(_ bench: Bench) -> [NSObject] {
        bench.elements().filter { MacE2E.role($0) == "AXCheckBox" }
    }

    // MARK: The elicitation schema

    @Test
    func theSchemaListsItsPropertiesByNameWithTheirKinds() {
        let s = ElicitSchema(Self.schema)
        #expect(s.fields.map(\.name) == ["api_key", "org_name", "port", "remember"])
        #expect(s.fields.map(\.label) == ["Api Key", "Org Name", "Port", "Remember"])
        #expect(s.fields.map(\.kind) == [.password, .string, .integer, .boolean])
        #expect(s.fields[0].description == "From the developer console")
        #expect(s.required == ["api_key", "remember"])

        let loose = ElicitSchema(Data(#"{"properties":{"n":{"type":"number"},"x":{"type":"array"},"y":{}}}"#.utf8))
        #expect(loose.fields.map(\.kind) == [.integer, .string, .string], "a number is typed as an integer; anything else is text")
        #expect(loose.required.isEmpty)
    }

    @Test
    func aSchemaThatIsNotAnObjectHasNoFields() {
        for bad in ["", "not json", "[1,2]", "{}"] {
            let s = ElicitSchema(Data(bad.utf8))
            #expect(s.fields.isEmpty)
            #expect(s.required.isEmpty)
            #expect(s.requiredFilled([:]))
        }
    }

    @Test
    func requiredTextMustBeFilledAndARequiredSwitchNeverBlocks() {
        let s = ElicitSchema(Self.schema)
        #expect(!s.requiredFilled([:]))
        #expect(!s.requiredFilled(["api_key": "   "]), "spaces are not an answer")
        #expect(s.requiredFilled(["api_key": "ghp_1"]), "remember is required but a switch always has a value")
    }

    @Test
    func thePayloadTypesEachFieldAndDefaultsWhatWasLeftAlone() throws {
        let s = ElicitSchema(Self.schema)
        let filled = try #require(s.payload(fields: ["api_key": "ghp_1", "org_name": "acme", "port": "8080"], bools: ["remember": true]))
        #expect(String(decoding: filled, as: UTF8.self) == #"{"api_key":"ghp_1","org_name":"acme","port":8080,"remember":true}"#)
        let bare = try #require(s.payload(fields: ["port": "eighty"], bools: [:]))
        #expect(String(decoding: bare, as: UTF8.self) == #"{"api_key":"","org_name":"","port":0,"remember":false}"#)
    }

    // MARK: The elicitation card

    @Test
    func submitWaitsForTheRequiredFieldThenSendsTypedValuesAndClearsTheRequest() async throws {
        let server = try SlotsJSONServer()
        defer { server.stop() }
        let app = Self.elicitApp(server)
        let bench = await mountElicit(app)
        defer { bench.close() }
        #expect(bench.has("GitHub needs input"))
        #expect(bench.has("GitHub needs a token to list your repositories."))
        #expect(bench.has("The reply waits until you answer."))
        #expect(bench.field("Api Key") is NSSecureTextField, "a password format is typed hidden")
        #expect(!(bench.field("Org Name") is NSSecureTextField))
        #expect(!bench.isEnabled("Submit"), "the key is required")
        bench.snapshot("elicit")

        await bench.fill("Api Key", "ghp_1")
        #expect(bench.isEnabled("Submit"))
        await bench.fill("Port", "8080")
        let toggle = try #require(switches(bench).first)
        await bench.click(toggle)
        #expect(MacE2E.value(try #require(switches(bench).first)) == "1")
        bench.snapshot("elicit-filled")

        await bench.click("Submit")
        await bench.waitFor("the answer never reached the server") { server.calls.count == 1 }
        let call = try #require(server.calls.first)
        #expect(call.path == "/conversations/conv-1/elicitations/elicit-1/respond")
        #expect(call.json["action"] as? String == "accept")
        let content = try #require(call.json["content"] as? [String: Any])
        #expect(content["api_key"] as? String == "ghp_1")
        #expect(content["org_name"] as? String == "")
        #expect(content["port"] as? Int == 8080)
        #expect(content["remember"] as? Bool == true)
        await bench.waitFor("the request stayed pending") { Self.waiting(app).isEmpty }
    }

    @Test
    func declineAndCancelSendTheActionWithoutContent() async throws {
        for (button, action) in [("Decline", "decline"), ("Cancel", "cancel")] {
            let server = try SlotsJSONServer()
            defer { server.stop() }
            let app = Self.elicitApp(server)
            let bench = await mountElicit(app)
            defer { bench.close() }
            await bench.fill("Api Key", "ghp_typed_but_not_sent")
            await bench.click(button)
            await bench.waitFor("\(button) never reached the server") { server.calls.count == 1 }
            let call = try #require(server.calls.first)
            #expect(call.json["action"] as? String == action)
            #expect(call.json["content"] == nil, "what was typed stays here when the answer is no")
            await bench.waitFor("the request stayed pending after \(button)") { Self.waiting(app).isEmpty }
        }
    }

    @Test
    func anAnswerTheServerNoLongerWantsClearsTheRequestQuietly() async throws {
        let server = try SlotsJSONServer()
        defer { server.stop() }
        server.status.value = 404
        let app = Self.elicitApp(server)
        let bench = await mountElicit(app)
        defer { bench.close() }
        await bench.fill("Api Key", "ghp_1")
        await bench.click("Submit")
        await bench.waitFor("an expired request stayed pending") { Self.waiting(app).isEmpty }
        #expect(!bench.has(containing: "notFound"), "too late is not an error to show")
    }

    @Test
    func aServerErrorKeepsTheRequestAndShowsWhy() async throws {
        let server = try SlotsJSONServer()
        defer { server.stop() }
        server.status.value = 500
        server.reply.value = "elicit store unavailable"
        let app = Self.elicitApp(server)
        let bench = await mountElicit(app)
        defer { bench.close() }
        await bench.fill("Api Key", "ghp_1")
        await bench.click("Submit")
        await bench.waitForLabel(containing: "elicit store unavailable")
        #expect(Self.waiting(app) == ["elicit-1"], "the reply is still waiting, so the card stays")
        #expect(bench.isEnabled("Submit"), "the form can be sent again")
        #expect(bench.field("Api Key")?.stringValue == "ghp_1")

        // Sending again clears the error while it is in flight and succeeds.
        server.status.value = 204
        await bench.click("Submit")
        await bench.waitFor("the second answer never cleared the request") { Self.waiting(app).isEmpty }
        #expect(server.calls.count == 2)
    }

    @Test
    func aRequestWithNoFieldsIsOnlyTheQuestionAndItsButtons() async throws {
        let server = try SlotsJSONServer()
        defer { server.stop() }
        let app = Self.elicitApp(server)
        let bench = await mountElicit(app, schema: Data("{}".utf8))
        defer { bench.close() }
        #expect(bench.fields().isEmpty)
        #expect(bench.isEnabled("Submit"), "nothing is required")
        await bench.click("Submit")
        await bench.waitFor("the answer never reached the server") { server.calls.count == 1 }
        #expect(server.calls.first?.json["action"] as? String == "accept")
        #expect((server.calls.first?.json["content"] as? [String: Any])?.isEmpty == true)
    }

    // MARK: The archived card

    @Test
    func unarchiveAsksTheServerAndTakesTheConversationOutOfTheArchive() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        // The archive holds the conversation until the server lets it go.
        let held = Locked(true)
        backend.on("ConversationsService/ListConversations") { (req: Psmith_V1_ListConversationsRequest) in
            var out = Psmith_V1_ListConversationsResponse()
            if req.archived, held.value {
                var c = Psmith_V1_Conversation()
                c.id = "conv-old"
                c.profileID = "profile-default"
                c.title = "Old plans"
                out.conversations = [c]
            }
            return out
        }
        backend.on("ConversationsService/UnarchiveConversation") { (_: Psmith_V1_UnarchiveConversationRequest) in
            held.value = false
            return Psmith_V1_UnarchiveConversationResponse()
        }
        let world = BenchWorld(backend: backend)
        await world.convos.loadArchived()
        #expect(world.convos.archivedConversations.map(\.id) == ["conv-old"])
        let day = Calendar.current.date(from: DateComponents(year: 2026, month: 4, day: 1, hour: 12))!
        let bench = await world.mount(MKColumn { ArchivedCard(conversationID: "conv-old", archivedAt: day) }.padding(.vertical, 24).shellStage(),
                                      size: CGSize(width: Self.width, height: 120))
        defer { bench.close() }
        #expect(bench.has("Archived"))
        #expect(bench.has("Archived Apr 1. Unarchive to reply."))
        bench.snapshot("archived")

        await bench.click("Unarchive")
        await bench.waitFor("the unarchive never reached the server") { backend.count("ConversationsService/UnarchiveConversation") == 1 }
        #expect(backend.requests("ConversationsService/UnarchiveConversation", as: Psmith_V1_UnarchiveConversationRequest.self).first?.id == "conv-old")
        await bench.waitFor("the conversation stayed in the archive") { world.convos.archivedConversations.isEmpty }
    }

    // MARK: The review card

    private func mountReview(_ backend: FakeBackend, finishReason: String? = nil) async -> (Bench, ConversationViewModel, PsmithMessage) {
        let world = BenchWorld(backend: backend)
        let summary = SnapshotFixtures.compressionSummaryMessage(finishReason: finishReason)
        let model = SnapshotStubs.makeConversationViewModel(client: world.app.client,
                                                            messages: SnapshotFixtures.sampleMessages() + [summary])
        let bench = await world.mount(MKColumn { ReviewCard(message: summary, model: model) }.padding(.vertical, 24).shellStage(),
                                      size: CGSize(width: Self.width, height: 120))
        return (bench, model, summary)
    }

    @Test
    func theReviewCardSaysWhatKindOfSummaryIsWaiting() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (clean, _, _) = await mountReview(backend)
        #expect(clean.has("Compression awaiting review"))
        #expect(clean.has("Confirm to continue in a fresh context, or delete the summary to carry on here."))
        clean.snapshot("review")
        clean.close()

        let (cut, _, _) = await mountReview(backend, finishReason: "max_tokens")
        #expect(cut.has("Truncated summary awaiting review"))
        #expect(cut.has("The summary is incomplete. Delete it and compress again; confirming keeps the cut text."))
        cut.snapshot("review-truncated")
        cut.close()

        let (stopped, _, _) = await mountReview(backend, finishReason: "user_cancelled")
        #expect(stopped.has("Summary stopped"))
        #expect(stopped.has(containing: "You stopped the summary before it finished."))
        stopped.snapshot("review-stopped")
        stopped.close()
    }

    @Test
    func confirmPromotesTheSummaryAndBothButtonsWaitWhileItDoes() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let release = Locked(false)
        backend.on("ConversationsService/PromoteCompactionToNewContext") { (_: Psmith_V1_PromoteCompactionToNewContextRequest) in
            while !release.value { Thread.sleep(forTimeInterval: 0.02) }
            var out = Psmith_V1_PromoteCompactionToNewContextResponse()
            out.context.id = "context-fresh"
            out.context.conversationID = "conv-1"
            return out
        }
        let (bench, model, summary) = await mountReview(backend)
        defer { bench.close() }
        await bench.click("Confirm")
        await bench.waitForLabel("Confirming…")
        #expect(!bench.isEnabled("Confirming…"))
        #expect(!bench.isEnabled("Delete Summary"), "no deleting a summary that is being confirmed")
        release.value = true
        await bench.waitForLabel("Confirm")
        #expect(backend.requests("ConversationsService/PromoteCompactionToNewContext", as: Psmith_V1_PromoteCompactionToNewContextRequest.self).map(\.messageID) == [summary.id])
        #expect(model.lastPromotedContextID == "context-fresh")
        #expect(backend.requests("ConversationsService/ActivateContext", as: Psmith_V1_ActivateContextRequest.self).first?.contextID == "context-fresh")
    }

    @Test
    func deleteAsksInTheCardAndOnlyTheSecondClickDeletes() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, model, summary) = await mountReview(backend)
        defer { bench.close() }
        await bench.click("Delete Summary")
        await bench.waitForLabel("Delete the summary?")
        #expect(bench.has("The conversation carries on in this context as if it never ran."))
        #expect(!bench.has("Confirm"))
        bench.snapshot("review-delete")
        #expect(backend.count("ConversationsService/DeleteMessage") == 0)

        await bench.click("Cancel")
        await bench.waitForLabel("Compression awaiting review")
        #expect(backend.count("ConversationsService/DeleteMessage") == 0)
        #expect(model.messages.contains { $0.id == summary.id })

        await bench.click("Delete Summary")
        await bench.waitForLabel("Delete the summary?")
        await bench.click("Delete Summary")
        await bench.waitFor("the delete never reached the server") { backend.count("ConversationsService/DeleteMessage") == 1 }
        let sent = try #require(backend.requests("ConversationsService/DeleteMessage", as: Psmith_V1_DeleteMessageRequest.self).first)
        #expect(sent.id == summary.id)
        #expect(!sent.cascade, "the rows after it stay")
        await bench.waitFor("the summary stayed in the transcript") { !model.messages.contains { $0.id == summary.id } }
        await bench.waitForLabel("Compression awaiting review")
    }

    // MARK: The compress card

    private struct CompressHost: View {
        let model: ConversationViewModel
        var room: CGFloat?
        @State var extra: CGFloat = 0
        @State var full = false
        var body: some View {
            VStack(spacing: 0) {
                Spacer(minLength: 0)
                MKColumn { CompressCard(model: model, room: room, extra: $extra, full: $full) }
                Color.clear.frame(height: 1).accessibilityElement().accessibilityLabel(full ? "state full" : "state rest")
            }
            .padding(.vertical, 16)
        }
    }

    private func mountCompress(_ backend: FakeBackend, guide: String = "Keep decisions, names and numbers.",
                               providerID: String? = "provider-anthropic", modelID: String? = "claude-opus-4-7",
                               tokens: Int32? = 1_742, error: String? = nil, room: CGFloat? = nil,
                               height: CGFloat = 320) async -> (Bench, ConversationViewModel) {
        let world = BenchWorld(backend: backend)
        world.app.profiles.availableModels = [
            SnapshotFixtures.userModel(),
            SnapshotFixtures.userModel(providerID: "provider-local", modelID: "llama", displayName: "Llama", favorite: false),
        ]
        world.app.profiles.providerLabels = ["provider-anthropic": "Anthropic", "provider-local": "Local"]
        world.app.profiles.providerTypes = ["provider-anthropic": "anthropic", "provider-local": "openai-compatible"]
        let model = SnapshotStubs.makeConversationViewModel(
            client: world.app.client, tokenCount: tokens, showingCompactView: true,
            compactPromptDraft: guide, compactProviderID: providerID, compactModelID: modelID, compactError: error)
        let bench = await world.mount(CompressHost(model: model, room: room), size: CGSize(width: Self.width, height: height))
        return (bench, model)
    }

    private func instructions(_ bench: Bench) -> MKNSTextView? { bench.views(MKNSTextView.self).first }

    @Test
    func compressSendsTheTrimmedInstructionsAndTheChosenModelThenLeavesTheCard() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var run = Psmith_V1_CompactResponse()
        run.streamRun.id = "run-compress"
        run.streamRun.contextID = "context-conv-1-1"
        backend.stub("ConversationsService/Compact", run)
        let (bench, model) = await mountCompress(backend, guide: "  Keep decisions, names and numbers.\n\n")
        defer { bench.close() }
        #expect(bench.has("Compress into a new context"))
        #expect(bench.has("1 reply, 1,742 tokens. You review the summary before anything changes."))
        #expect(bench.has(containing: "Claude Opus 4.7"))
        #expect(bench.isEnabled("Compress"))
        bench.snapshot("compress")

        await bench.click("Compress")
        await bench.waitFor("the compression never started") { backend.count("ConversationsService/Compact") == 1 }
        let sent = try #require(backend.requests("ConversationsService/Compact", as: Psmith_V1_CompactRequest.self).first)
        #expect(sent.conversationID == "conv-1")
        #expect(sent.compressionGuide == "Keep decisions, names and numbers.")
        #expect(sent.compressionProviderID == "provider-anthropic")
        #expect(sent.compressionModelID == "claude-opus-4-7")
        #expect(!model.showingCompactView, "the composer's place is free for the summary's progress")
        await bench.waitFor("the run was never handed to the stream hub") { model.isCompacting }
    }

    @Test
    func compressIsOffWithNoInstructionsOrNoModel() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (blank, _) = await mountCompress(backend, guide: "  \n ")
        #expect(!blank.isEnabled("Compress"))
        // Typing instructions turns it on.
        await blank.type("Keep the numbers.", into: try #require(instructions(blank)))
        #expect(blank.isEnabled("Compress"))
        blank.close()

        let (unpicked, model) = await mountCompress(backend, providerID: nil, modelID: nil, tokens: nil)
        defer { unpicked.close() }
        #expect(unpicked.has(containing: "Choose a model"))
        #expect(unpicked.has("1 reply. You review the summary before anything changes."), "no token count, no token clause")
        #expect(!unpicked.isEnabled("Compress"))
        unpicked.snapshot("compress-no-model")
        // ⌘Return in the instructions does nothing a disabled button wouldn't.
        let area = try #require(instructions(unpicked))
        unpicked.window.makeFirstResponder(area)
        await unpicked.key(36, "\r", modifiers: .command)
        #expect(backend.count("ConversationsService/Compact") == 0)
        #expect(model.showingCompactView)
    }

    @Test
    func aFailedCompressComesBackWithTheReasonAndWhatWasTyped() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.fail("ConversationsService/Compact", code: "failed_precondition", "the summary model can’t fit 82,140 tokens")
        let (bench, model) = await mountCompress(backend)
        defer { bench.close() }
        await bench.click("Compress")
        await bench.waitFor("the failure never came back") { model.compactError != nil }
        #expect(model.showingCompactView, "the card returns for another try")
        await bench.waitForLabel(containing: "Last attempt:")
        #expect(bench.has(containing: "the summary model can’t fit 82,140 tokens"))
        #expect(model.compactPromptDraft == "Keep decisions, names and numbers.")
        bench.snapshot("compress-failed")
    }

    @Test
    func cancelEscapeAndCommandReturnWorkFromTheInstructions() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, model) = await mountCompress(backend)
        defer { bench.close() }
        await bench.click("Cancel")
        #expect(!model.showingCompactView)
        #expect(backend.count("ConversationsService/Compact") == 0)

        model.showingCompactView = true
        let area = try #require(instructions(bench))
        bench.window.makeFirstResponder(area)
        await bench.escape()
        #expect(!model.showingCompactView, "Escape in the instructions cancels")

        model.showingCompactView = true
        bench.window.makeFirstResponder(area)
        await bench.key(36, "\r", modifiers: .command)
        await bench.waitFor("⌘Return never compressed") { backend.count("ConversationsService/Compact") == 1 }
        #expect(!model.showingCompactView)
    }

    @Test
    func theCornerButtonFillsTheRoomAndComesBackToFiveLines() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, _) = await mountCompress(backend, room: 520, height: 600)
        defer { bench.close() }
        let area = try #require(instructions(bench))
        let rest = try #require(area.enclosingScrollView).frame.height
        #expect(abs(rest - (CompressCard.restHeight - 14)) < 1, "five lines at rest")
        #expect(bench.has("state rest"))

        await bench.click("Fill the window")
        await bench.waitForLabel("Back to five lines")
        #expect(bench.has("state full"))
        let filled = try #require(area.enclosingScrollView).frame.height
        #expect(filled > rest + 150, "the instructions take the room: \(filled) from \(rest)")
        let handle = try #require(bench.control("Resize the compress card"))
        let card = try #require(bench.frame(handle))
        #expect(abs((600 - 16 - 1) - card.minY - 4 - 520) < 12, "the card is as tall as its room")
        bench.snapshot("compress-full")

        await bench.click("Back to five lines")
        await bench.waitForLabel("Fill the window")
        #expect(bench.has("state rest"))
        #expect(abs(try #require(area.enclosingScrollView).frame.height - rest) < 1)
    }
}
