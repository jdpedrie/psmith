import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// Transcript rows on a fake server: what each kind of message shows, and
/// what its buttons and its menu's items (run as the accessibility actions
/// that mirror them) send and change.
@Suite(.serialized)
@MainActor
struct MessageRowTests {
    /// The rows as the transcript stacks them.
    private struct Rows: View {
        let model: ConversationViewModel
        var body: some View {
            let changed = model.modelChangeMessageIDs
            let firstMetered = model.firstMeteredReplyID
            let byID = Dictionary(model.messages.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
            ScrollView {
                VStack(alignment: .leading, spacing: 14) {
                    ForEach(model.messages) { msg in
                        MessageRow(message: msg, previousMessage: msg.parentID.flatMap { byID[$0] }, model: model,
                                   modelChanged: changed.contains(msg.id), isFirstMeteredReply: msg.id == firstMetered)
                    }
                }
                .padding(24)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            .environment(\.chatPaneWidth, 632)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    @MainActor
    struct Scene {
        let fake: ConversationFake
        let model: ConversationViewModel
        let world: BenchWorld
        let bench: Bench
        let clipboard: RecordingClipboard
        let opener: RecordingOpener
        func close() {
            bench.close()
            fake.stop()
        }
    }

    private func mount(_ messages: [PsmithMessage], tree: [PsmithMessage]? = nil, height: CGFloat = 640,
                       prefs: AppPreferences? = nil, prepare: (ConversationFake, ConversationViewModel) -> Void = { _, _ in }) async throws -> Scene {
        let fake = try ConversationFake(messages: messages, tree: tree)
        let model = fake.model(messages: messages, tree: tree)
        prepare(fake, model)
        let world = BenchWorld(backend: fake.backend, connectivity: .online)
        let clipboard = RecordingClipboard()
        let opener = RecordingOpener()
        var view = AnyView(Rows(model: model).environment(\.clipboard, clipboard).environment(\.openURL, opener.action))
        // Inside the world's own preferences, so these are the ones the rows read.
        if let prefs { view = AnyView(world.wrap(view.environment(prefs))) } else { view = AnyView(world.wrap(view)) }
        let bench = await Bench.mount(view, size: CGSize(width: 680, height: height))
        return Scene(fake: fake, model: model, world: world, bench: bench, clipboard: clipboard, opener: opener)
    }

    private func sends(_ fake: ConversationFake) -> [Psmith_V1_SendMessageRequest] {
        fake.backend.requests("ConversationsService/SendMessage", as: Psmith_V1_SendMessageRequest.self)
    }

    private static func usage(input: Int32 = 12_480, read: Int32? = 11_731, write: Int32? = 0, cost: Double? = 0.045) -> PsmithMessageUsage {
        PsmithMessageUsage(inputTokens: input, outputTokens: 214, cacheReadTokens: read, cacheWriteTokens: write, totalCostUsd: cost)
    }

    // MARK: Copy

    @Test
    func copyWritesWhatTheRowShowsToTheInjectedClipboard() async throws {
        var messages = ConversationFake.twoTurns()
        // The transformed text is what is on screen, so it is what copies.
        messages[2] = PsmithMessage(id: "m3", contextID: ConversationFake.contextID, parentID: "m2", role: .user,
                                    content: "<grounding>today</grounding>And the summary card?", displayContent: "And the summary card?")
        let s = try await mount(messages)
        defer { s.close() }
        // The newest reply keeps its actions up without a hover.
        await s.bench.click("Copy", index: s.bench.all("Copy").count - 1)
        #expect(s.clipboard.written == ["Yes, and it is worse there. The card is taller than the row it replaces."])

        await s.bench.choose("Copy", onRowContaining: "And the summary card?")
        #expect(s.clipboard.written.last == "And the summary card?")
    }

    // MARK: Delete

    @Test
    func deleteAsksInTheRowAndCancelSendsNothing() async throws {
        let s = try await mount(ConversationFake.twoTurns())
        defer { s.close() }
        await s.bench.choose("Delete…", onRowContaining: "Because the settled message")
        await s.bench.waitForLabel(containing: "Delete this reply?")
        #expect(s.bench.has(containing: "Replies after it attach to the message before."))
        s.bench.snapshot("delete-confirm")
        await s.bench.click("Cancel")
        await s.bench.waitFor("the strip stayed after Cancel") { !s.bench.has(containing: "Delete this reply?") }
        #expect(s.fake.backend.count("ConversationsService/DeleteMessage") == 0)
        #expect(s.model.messages.count == 4)

        // A user message words it differently.
        await s.bench.choose("Delete…", onRowContaining: "Why does the stream jump")
        await s.bench.waitForLabel(containing: "Delete this message?")
        await s.bench.click("Cancel")
    }

    @Test
    func deleteOneMessageSendsAStitchDeleteAndTheRowGoes() async throws {
        let s = try await mount(ConversationFake.twoTurns())
        defer { s.close() }
        await s.bench.choose("Delete…", onRowContaining: "Because the settled message")
        await s.bench.waitForLabel(containing: "Delete this reply?")
        await s.bench.click("Delete")
        await s.bench.waitFor("the delete never reached the server") { s.fake.backend.count("ConversationsService/DeleteMessage") == 1 }
        let sent = try #require(s.fake.backend.requests("ConversationsService/DeleteMessage", as: Psmith_V1_DeleteMessageRequest.self).first)
        #expect(sent.id == "m2")
        #expect(!sent.cascade)
        await s.bench.waitFor("the deleted reply is still on screen") { !s.bench.has(containing: "Because the settled message") }
        #expect(s.model.messages.map(\.id) == ["m1", "m3", "m4"])
        #expect(s.bench.has(containing: "And the compression summary card"), "the rest of the chain stays")
    }

    @Test
    func deleteFromHereCountsWhatGoesAndSendsACascade() async throws {
        let s = try await mount(ConversationFake.twoTurns())
        defer { s.close() }
        #expect(s.bench.actionNames(onRowContaining: "Yes, and it is worse there").contains("Delete From Here…") == false,
                "the last message has nothing under it")
        await s.bench.choose("Delete From Here…", onRowContaining: "Because the settled message")
        await s.bench.waitForLabel(containing: "Delete from here?")
        #expect(s.bench.has(containing: "This message and the 2 replies under it go."))
        await s.bench.click("Cancel")

        await s.bench.choose("Delete From Here…", onRowContaining: "And the compression summary card")
        await s.bench.waitForLabel(containing: "This message and the 1 reply under it go.")
        await s.bench.click("Delete")
        await s.bench.waitFor("the cascade never reached the server") { s.fake.backend.count("ConversationsService/DeleteMessage") == 1 }
        let sent = try #require(s.fake.backend.requests("ConversationsService/DeleteMessage", as: Psmith_V1_DeleteMessageRequest.self).first)
        #expect(sent.id == "m3")
        #expect(sent.cascade)
        // A cascade reloads from the server: the screen shows what it holds now.
        await s.bench.waitFor("the transcript still shows the deleted turn") { s.model.messages.map(\.id) == ["m1", "m2"] }
        await s.bench.waitFor("the deleted rows are still drawn") { !s.bench.has(containing: "And the compression summary card") }
    }

    // MARK: Edit, select

    @Test
    func editOpensTheEditorOnThatMessageAndEndsASelection() async throws {
        let s = try await mount(ConversationFake.twoTurns())
        defer { s.close() }
        s.model.selectingTextMessageID = "m2"
        await s.bench.pump(0.3)
        await s.bench.choose("Edit", onRowContaining: "Why does the stream jump")
        #expect(s.model.editingMessage?.id == "m1")
        #expect(s.model.selectingTextMessageID == nil)
    }

    @Test
    func selectTextSwapsTheBodyForTheTextViewAndTheIBeamEndsIt() async throws {
        let s = try await mount(ConversationFake.twoTurns())
        defer { s.close() }
        #expect(s.bench.control("Done selecting") == nil)
        await s.bench.choose("Select Text", onRowContaining: "Because the settled message")
        #expect(s.model.selectingTextMessageID == "m2")
        await s.bench.waitFor("no selectable text view") { !s.bench.views(NSTextView.self) { $0.isSelectable && !$0.isEditable }.isEmpty }
        // The row's actions come up while it is selecting, the I-beam with them.
        await s.bench.waitFor("no Done selecting button") { s.bench.control("Done selecting") != nil }
        await s.bench.click("Done selecting")
        #expect(s.model.selectingTextMessageID == nil)
        await s.bench.waitFor("the I-beam stayed") { s.bench.control("Done selecting") == nil }
    }

    // MARK: Regenerate, retry

    @Test
    func regenerateAsksForASiblingReplyUnderTheSameQuestion() async throws {
        let s = try await mount(ConversationFake.twoTurns())
        defer { s.close() }
        let buttons = s.bench.all("Regenerate from here (a new branch)")
        #expect(buttons.count == 1, "only the newest reply keeps its actions up without a hover")
        await s.bench.click(try #require(buttons.last))
        await s.bench.waitFor("no regenerate request") { sends(s.fake).count == 1 }
        let sent = try #require(sends(s.fake).first)
        #expect(sent.regenerate)
        #expect(sent.parentMessageID == "m3")
        #expect(sent.conversationID == ConversationFake.conversationID)
        #expect(sent.modelID == ConversationFake.modelID)
        #expect(sent.content.isEmpty)
        // The run is live now, so regenerating again is off.
        await s.bench.waitFor("the stream never registered") { s.model.isStreaming }
        await s.bench.waitFor("regenerate stayed on offer during the stream") {
            s.bench.all("Regenerate from here (a new branch)").allSatisfy { !Bench.isEnabled($0) }
        }
        // A second ask while one is running sends nothing.
        await s.bench.choose("Regenerate From Here", onRowContaining: "Because the settled message")
        await s.bench.pump(0.3)
        #expect(sends(s.fake).count == 1)
    }

    @Test
    func regenerateFromTheMenuOnAnOlderReplyForksThere() async throws {
        let s = try await mount(ConversationFake.twoTurns())
        defer { s.close() }
        await s.bench.choose("Regenerate From Here", onRowContaining: "Because the settled message")
        await s.bench.waitFor("no regenerate request") { sends(s.fake).count == 1 }
        #expect(sends(s.fake).first?.parentMessageID == "m1")
        #expect(sends(s.fake).first?.regenerate == true)
    }

    @Test
    func aFailedReplyShowsItsErrorAndRetryRunsTheTurnAgain() async throws {
        let messages = [ConversationFake.user("m1", "Try again with the full trace."),
                        ConversationFake.reply("m2", parent: "m1", "Partial", errorText: "Anthropic returned 529: the API is overloaded.")]
        let s = try await mount(messages)
        defer { s.close() }
        #expect(s.bench.has("FAILED"))
        #expect(s.bench.has("ASSISTANT"), "a failed turn names its role even with turn details off")
        #expect(s.bench.has("Anthropic returned 529: the API is overloaded."))
        #expect(s.bench.has(containing: "Partial output streamed before failure"))
        #expect(s.bench.control("Read aloud") == nil, "nothing to read on a failed turn")
        s.bench.snapshot("failed-reply")
        await s.bench.click("Retry")
        await s.bench.waitFor("no retry request") { sends(s.fake).count == 1 }
        #expect(sends(s.fake).first?.regenerate == true)
        #expect(sends(s.fake).first?.parentMessageID == "m1")
    }

    // MARK: Branches

    @Test
    func theBranchSwitcherMovesToTheSiblingsNewestLeafAndWraps() async throws {
        // m2 and m2b answer m1; m2b has its own follow-up.
        let onA = [ConversationFake.user("m1", "Why does the stream jump?"),
                   ConversationFake.reply("m2", parent: "m1", "First answer: the swap and the pin land together.")]
        let m2b = ConversationFake.reply("m2b", parent: "m1", "Second answer: layout ran before the stream end was heard.")
        let m3b = ConversationFake.user("m3b", parent: "m2b", "Show me the fix.")
        let tree = onA + [m2b, m3b]
        let s = try await mount(onA, tree: tree) { fake, _ in
            fake.state.value.branches["m3b"] = [onA[0], m2b, m3b].map(ConversationFake.proto)
            fake.state.value.branches["m2"] = onA.map(ConversationFake.proto)
        }
        defer { s.close() }
        #expect(s.bench.has("1/2"))
        #expect(s.bench.all("Next branch").count == 1, "only the forked message has a switcher")
        s.bench.snapshot("branch-switcher")

        await s.bench.click("Next branch")
        await s.bench.waitFor("the switch never reached the server") { s.fake.backend.count("ConversationsService/SetCurrentLeaf") == 1 }
        let sent = try #require(s.fake.backend.requests("ConversationsService/SetCurrentLeaf", as: Psmith_V1_SetCurrentLeafRequest.self).first)
        #expect(sent.contextID == ConversationFake.contextID)
        #expect(sent.messageID == "m3b", "the sibling's deepest message, not the sibling itself")
        await s.bench.waitForLabel("2/2")
        #expect(s.bench.has(containing: "Second answer"))
        #expect(s.bench.has(containing: "Show me the fix."))
        #expect(!s.bench.has(containing: "First answer"))

        // Next from the last sibling wraps to the first.
        await s.bench.click("Next branch")
        await s.bench.waitForLabel("1/2")
        #expect(s.fake.backend.requests("ConversationsService/SetCurrentLeaf", as: Psmith_V1_SetCurrentLeafRequest.self).last?.messageID == "m2")
        // And Previous from the first wraps to the last.
        await s.bench.click("Previous branch")
        await s.bench.waitForLabel("2/2")
    }

    // MARK: Framing rows

    @Test
    func systemAndContextRowsFoldToOneLineAndOpenOnAClick() async throws {
        let messages = [
            PsmithMessage(id: "sys", contextID: ConversationFake.contextID, role: .system,
                          content: "# You are a careful reviewer\nAnswer with the cause first, then the fix."),
            PsmithMessage(id: "ctx", contextID: ConversationFake.contextID, parentID: "sys", role: .context, content: "\n- Today is Wednesday."),
            PsmithMessage(id: "blank", contextID: ConversationFake.contextID, parentID: "ctx", role: .context, content: "   \nsecond line"),
            ConversationFake.user("m1", parent: "blank", "Why does the stream jump?"),
        ]
        let s = try await mount(messages)
        defer { s.close() }
        // The first line, its markdown leader dropped.
        let system = try #require(s.bench.control(containing: "You are a careful reviewer"))
        #expect(MacE2E.name(system).contains("SYSTEM"))
        #expect(!MacE2E.name(system).contains("#"))
        #expect(!s.bench.has(containing: "Answer with the cause first"), "folded: the body is not drawn")
        #expect(s.bench.control(containing: "Today is Wednesday.").map(MacE2E.name)?.contains("CONTEXT") == true)
        #expect(s.bench.has(containing: "(empty)"), "a blank first line reads as empty, not as nothing")
        s.bench.snapshot("framing-folded")

        await s.bench.click(system)
        #expect(s.model.expandedHeaderMessageIDs == ["sys"])
        await s.bench.waitForLabel(containing: "Answer with the cause first")
        s.bench.snapshot("framing-open")
        // Open, the role label is the fold button.
        let fold = try #require(s.bench.all("SYSTEM").first)
        await s.bench.click(fold)
        #expect(s.model.expandedHeaderMessageIDs.isEmpty)
        await s.bench.waitFor("the system row never folded") { !s.bench.has(containing: "Answer with the cause first") }
    }

    // MARK: Signals and details

    @Test
    func theCacheDotGradesOnlyPromptsBigEnoughToCache() async throws {
        let q = ConversationFake.user("q", "A question.")
        var last = "q"
        func r(_ id: String, _ text: String, _ usage: PsmithMessageUsage?, finish: String? = nil) -> PsmithMessage {
            defer { last = id }
            return ConversationFake.reply(id, parent: last, text, usage: usage, finishReason: finish)
        }
        let messages = [
            q,
            r("first", "First metered reply, nothing cached.", Self.usage(read: 0)),
            r("excellent", "Excellent hit.", Self.usage()),
            r("partial", "Partial hit.", Self.usage(read: 6_240)),
            r("poor", "Poor hit.", Self.usage(read: 0)),
            r("small", "Small prompt.", Self.usage(input: 1_280, read: 1_000)),
            r("separate", "Cached reported apart from input.", Self.usage(input: 1_000, read: 9_000)),
            r("silent", "No cache fields at all.", Self.usage(read: nil, write: nil)),
            r("cut", "Stopped early.", nil, finish: "max_tokens"),
            r("clean", "Stopped cleanly.", nil, finish: "end_turn"),
        ]
        let s = try await mount(messages, height: 900)
        defer { s.close() }
        let shown = s.bench.labels().filter { $0.hasSuffix("% cached") }
        #expect(shown == ["94% cached", "50% cached", "0% cached", "90% cached"],
                "no dot for the first metered reply, a prompt under the floor, or a provider that reports no caching")
        #expect(s.bench.has("Stopped: max tokens"))
        #expect(s.bench.labels().filter { $0.hasPrefix("Stopped:") }.count == 1, "a clean stop says nothing")
        s.bench.snapshot("signals")
    }

    @Test
    func turnDetailsShowRoleModelUsageAndWhenAndTakeTheDotsPlace() async throws {
        let defaults = UserDefaults.standard
        let key = "psmith.appPrefs.showTurnDetails"
        let saved = defaults.object(forKey: key)
        defer { if let saved { defaults.set(saved, forKey: key) } else { defaults.removeObject(forKey: key) } }
        let prefs = AppPreferences()
        prefs.showTurnDetails = true

        let cal = Calendar.current
        let today = cal.date(bySettingHour: 9, minute: 5, second: 0, of: Date())!
        let yesterday = cal.date(byAdding: .day, value: -1, to: today)!
        let older = cal.date(from: DateComponents(year: 2026, month: 4, day: 2, hour: 15, minute: 47))!
        let messages = [
            ConversationFake.user("m1", "Why does the stream jump?"),
            ConversationFake.reply("m2", parent: "m1", "Because of the swap.", usage: Self.usage(write: 220), editedAt: older, createdAt: today),
            ConversationFake.reply("m3", parent: "m2", "An older reply.", usage: PsmithMessageUsage(outputTokens: 12), modelID: "unlisted-model", createdAt: yesterday),
            ConversationFake.reply("m4", parent: "m3", "The oldest reply.", createdAt: older),
        ]
        let s = try await mount(messages, prefs: prefs)
        defer { s.close() }
        #expect(s.bench.has("USER"))
        #expect(s.bench.all("ASSISTANT", text: true).count == 3)
        #expect(s.bench.has("edited"))
        #expect(s.bench.has(containing: "Anthropic Claude Opus 4.7"), "provider and model, from the catalog")
        #expect(s.bench.has(containing: "Anthropic unlisted-model"), "a model the catalog doesn't know shows its id")
        #expect(s.bench.has("in 12,480 (11,731 cached) · cache write 220 · out 214 · $0.0450"))
        #expect(s.bench.has("out 12"), "only what was reported")
        #expect(!s.bench.has(containing: "% cached"), "the usage line replaces the dot")
        let time = { (d: Date) in d.formatted(date: .omitted, time: .shortened) }
        #expect(s.bench.has(time(today)))
        #expect(s.bench.has("Yesterday \(time(yesterday))"))
        #expect(s.bench.has("\(older.formatted(date: .abbreviated, time: .omitted)) · \(time(older))"))
    }

    @Test
    func aModelChangeIsNamedOnTheReplyEvenWithDetailsOff() async throws {
        let messages = [
            ConversationFake.user("m1", "Why does the stream jump?"),
            ConversationFake.reply("m2", parent: "m1", "Opus answers."),
            ConversationFake.reply("m3", parent: "m2", "Haiku answers.", modelID: "claude-haiku-4-5"),
        ]
        let s = try await mount(messages) { _, model in
            model.availableModels = [SnapshotFixtures.userModel(), SnapshotFixtures.userModel(modelID: "claude-haiku-4-5", displayName: "Claude Haiku 4.5")]
        }
        defer { s.close() }
        #expect(s.bench.has(containing: "Anthropic Claude Haiku 4.5"))
        #expect(!s.bench.has(containing: "Anthropic Claude Opus 4.7"), "the first answering model is what the header already says")
        #expect(!s.bench.has("ASSISTANT"))
        s.bench.snapshot("model-changed")
    }

    @Test
    func anEmptyReplySaysSoAndADraftRowOffersNoActions() async throws {
        let s = try await mount([ConversationFake.user("m1", "Say nothing."), ConversationFake.reply("m2", parent: "m1", "")])
        #expect(s.bench.has("(empty)"))
        s.close()

        // A new conversation's seed rows: no action row, no menu.
        let fake = try ConversationFake(messages: [])
        defer { fake.stop() }
        let draft = ConversationViewModel.draft(client: fake.client(), hub: StreamHub(subscriber: fake.client().streams), onTerminal: {})
        draft.messages = [ConversationFake.user("seed", "A seeded opening line.")]
        let bench = await BenchWorld(backend: fake.backend, connectivity: .online).mount(Rows(model: draft), size: CGSize(width: 680, height: 300))
        defer { bench.close() }
        #expect(bench.has(containing: "A seeded opening line."))
        #expect(bench.control("Copy") == nil)
        #expect(bench.actionNames(onRowContaining: "A seeded opening line.").isEmpty)
    }

    // MARK: Thinking and tools

    @Test
    func thinkingAndToolPillsOpenOnAClickAndTheModelRemembersWhich() async throws {
        let reply = PsmithMessage(id: "m2", contextID: ConversationFake.contextID, parentID: "m1", role: .assistant,
                                  content: "The same fix covers it.", providerID: ConversationFake.providerID, modelID: ConversationFake.modelID,
                                  thinkingRenderedText: "The swap and the pin land in one update.", thinkingDurationMs: 6_200,
                                  toolCalls: SnapshotFixtures.sampleToolCalls())
        let s = try await mount([ConversationFake.user("m1", "Same problem?"), reply])
        defer { s.close() }
        await s.bench.click(try #require(s.bench.control(containing: "Thought for 6.2s")))
        #expect(s.model.expandedThinkingMessageIDs == ["m2"])
        await s.bench.waitForLabel("The swap and the pin land in one update.")

        await s.bench.click(try #require(s.bench.control(containing: "web_search failed")))
        #expect(s.model.expandedToolCallKeys == ["m2:1"], "keyed by message and position: two calls share a name")
        await s.bench.waitForLabel("upstream rate-limited")
        s.bench.snapshot("thinking-and-tools-open")

        await s.bench.click(try #require(s.bench.control(containing: "web_search failed")))
        #expect(s.model.expandedToolCallKeys.isEmpty)
        await s.bench.click(try #require(s.bench.control(containing: "Thought for 6.2s")))
        #expect(s.model.expandedThinkingMessageIDs.isEmpty)
    }

    // MARK: Attachments

    private static func attachment(_ id: String, _ kind: String, _ mime: String, name: String?, bytes: Int64 = 2_048) -> PsmithMessageAttachment {
        PsmithMessageAttachment(fileID: id, kind: kind, mimeType: mime, sha256: "", originalFilename: name, roleHint: "user_supplied", sizeBytes: bytes)
    }

    @Test
    func aSentImageOpensAsAPageAndFilesShowAsChips() async throws {
        let png = try Self.swatch()
        let user = PsmithMessage(id: "m1", contextID: ConversationFake.contextID, role: .user, content: "What does this chart say?",
                                 attachments: [Self.attachment("file-img", "image", "image/png", name: "tidal-chart.png"),
                                               Self.attachment("file-broken", "image", "image/png", name: nil),
                                               Self.attachment("file-pdf", "document", "application/pdf", name: "report.pdf", bytes: 1_048_576),
                                               Self.attachment("file-audio", "audio", "audio/mp4", name: nil),
                                               Self.attachment("file-video", "video", "video/mp4", name: nil),
                                               Self.attachment("file-other", "blob", "application/octet-stream", name: nil)])
        let s = try await mount([user]) { fake, _ in
            fake.backend.on("FilesService/GetFileURL") { (req: Psmith_V1_GetFileURLRequest) in
                guard req.fileID == "file-img" else { throw FakeBackend.Failure("not_found", "no such file") }
                var out = Psmith_V1_GetFileURLResponse()
                out.url = png.absoluteString
                return out
            }
        }
        defer { s.close() }
        await s.bench.waitFor("the image's URL was never asked for") { s.fake.backend.count("FilesService/GetFileURL") >= 2 }
        #expect(s.bench.has(containing: "report.pdf"))
        #expect(s.bench.has(containing: ByteCountFormatter.string(fromByteCount: 1_048_576, countStyle: .file)))
        // A file with no name is called by its kind.
        for name in ["Audio", "Video", "File"] { #expect(s.bench.has(name), "\(name) chip") }
        await s.bench.pump(0.6)
        s.bench.snapshot("attachments")

        // The image that failed to resolve is not a way into a page.
        await s.bench.press(try #require(s.bench.control("Image")))
        #expect(s.world.navigator.page == nil)

        await s.bench.click("tidal-chart.png")
        #expect(s.world.navigator.page == .image(messageID: "m1", fileID: "file-img", filename: "tidal-chart.png"))
    }

    @Test
    func theImagePageLoadsTheFileAndItsBreadcrumbLeadsBack() async throws {
        let png = try Self.swatch()
        let fake = try ConversationFake(messages: [])
        defer { fake.stop() }
        fake.backend.on("FilesService/GetFileURL") { (req: Psmith_V1_GetFileURLRequest) in
            guard req.fileID == "file-img" else { throw FakeBackend.Failure("not_found", "no such file") }
            var out = Psmith_V1_GetFileURLResponse()
            out.url = png.absoluteString
            return out
        }
        let world = BenchWorld(backend: fake.backend, connectivity: .online)
        var went = 0
        var bench = await world.mount(ImagePage(fileID: "file-img", filename: "tidal-chart.png", back: { went += 1 }, backTitle: "Scroll architecture review"),
                                      size: CGSize(width: 640, height: 480), settle: 1.2)
        #expect(fake.backend.requests("FilesService/GetFileURL", as: Psmith_V1_GetFileURLRequest.self).first?.fileID == "file-img")
        #expect(bench.has("tidal-chart.png"))
        #expect(bench.has("Double-click to zoom · Escape to go back"))
        #expect(!bench.has("Couldn’t load the image"))
        bench.snapshot("image-page")
        await bench.click("Scroll architecture review")
        #expect(went == 1)
        bench.close()

        bench = await world.mount(ImagePage(fileID: "file-gone", filename: "gone.png", back: {}, backTitle: "Scroll architecture review"),
                                  size: CGSize(width: 640, height: 480), settle: 0.8)
        await bench.waitForLabel("Couldn’t load the image")
        bench.snapshot("image-page-failed")
        bench.close()
    }

    private static func swatch() throws -> URL {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 32, pixelsHigh: 32, bitsPerSample: 8, samplesPerPixel: 4,
                                   hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        NSColor(deviceRed: 0.2, green: 0.5, blue: 0.8, alpha: 1).setFill()
        NSRect(x: 0, y: 0, width: 32, height: 32).fill()
        NSGraphicsContext.restoreGraphicsState()
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-row-tests", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let url = dir.appendingPathComponent("tidal-chart.png")
        try rep.representation(using: .png, properties: [:])!.write(to: url)
        return url
    }

    // MARK: Fragments in a reply

    private static let choices = PluginRendererTests.fragment("card_list", """
        {"items":[{"title":"Send B now","action":"send:B"},
                  {"title":"Put a note in the composer","action":"compose:Tell me more about B"},
                  {"title":"Arm the fractions pack","action":"plugin:arm?id=fractions"},
                  {"title":"Read the chart","url":"https://example.test/chart"}]}
        """, plugin: "context_packs")

    @Test
    func aChoiceOnTheNewestReplySendsAndAComposeChoiceAddsToTheDraft() async throws {
        let messages = [ConversationFake.user("m1", "What now?"),
                        ConversationFake.reply("m2", parent: "m1", "Pick one.", fragments: [Self.choices])]
        let s = try await mount(messages)
        defer { s.close() }
        #expect(!s.bench.has("Pick one."), "fragments replace the markdown body")
        s.bench.snapshot("fragments")

        await s.bench.click(try #require(s.bench.control(containing: "Put a note in the composer")))
        #expect(s.model.draft == "Tell me more about B")
        await s.bench.click(try #require(s.bench.control(containing: "Put a note in the composer")))
        #expect(s.model.draft == "Tell me more about B\nTell me more about B", "a second compose adds a line; it doesn't replace what was typed")
        #expect(sends(s.fake).isEmpty)

        await s.bench.click(try #require(s.bench.control(containing: "Send B now")))
        await s.bench.waitFor("the choice was never sent") { sends(s.fake).count == 1 }
        let sent = try #require(sends(s.fake).first)
        #expect(sent.content == "B")
        #expect(!sent.hasParentMessageID, "from the tip: an ordinary send")
        #expect(!s.bench.has(containing: "from this earlier reply"))
    }

    @Test
    func aChoiceOnAnEarlierReplyAsksBeforeForkingThere() async throws {
        let messages = [ConversationFake.user("m1", "What now?"),
                        ConversationFake.reply("m2", parent: "m1", "Pick one.", fragments: [Self.choices]),
                        ConversationFake.user("m3", parent: "m2", "A"),
                        ConversationFake.reply("m4", parent: "m3", "You chose A.")]
        let s = try await mount(messages)
        defer { s.close() }
        await s.bench.click(try #require(s.bench.control(containing: "Send B now")))
        await s.bench.waitForLabel(containing: "Send “B” from this earlier reply?")
        #expect(s.bench.has(containing: "It starts a new branch here. The current one stays."))
        #expect(sends(s.fake).isEmpty, "nothing goes until confirmed")
        s.bench.snapshot("fork-confirm")
        await s.bench.click("Cancel")
        await s.bench.waitFor("the strip stayed") { !s.bench.has(containing: "from this earlier reply") }
        #expect(sends(s.fake).isEmpty)

        await s.bench.click(try #require(s.bench.control(containing: "Send B now")))
        await s.bench.click("Fork and Send")
        await s.bench.waitFor("the fork was never sent") { sends(s.fake).count == 1 }
        let sent = try #require(sends(s.fake).first)
        #expect(sent.content == "B")
        #expect(sent.parentMessageID == "m2", "parented to the reply that offered the choice")
        await s.bench.waitFor("the new branch never showed") { s.model.messages.map(\.id).prefix(2) == ["m1", "m2"] && s.model.messages.count == 3 }
        #expect(!s.bench.has(containing: "You chose A."), "the old branch is off screen")
    }

    @Test
    func aPluginActionGoesToItsPluginAndALinkGoesToTheInjectedOpener() async throws {
        let messages = [ConversationFake.user("m1", "What now?"),
                        ConversationFake.reply("m2", parent: "m1", "Pick one.", fragments: [Self.choices])]
        let s = try await mount(messages)
        defer { s.close() }
        await s.bench.click(try #require(s.bench.control(containing: "Arm the fractions pack")))
        await s.bench.waitFor("the action never reached the plugin") { s.fake.backend.count("ConversationsService/InvokePluginAction") == 1 }
        let sent = try #require(s.fake.backend.requests("ConversationsService/InvokePluginAction", as: Psmith_V1_InvokePluginActionRequest.self).first)
        #expect(sent.pluginName == "context_packs")
        #expect(sent.action == "arm")
        #expect(sent.params == ["id": "fractions"])
        #expect(sent.conversationID == ConversationFake.conversationID)
        // The transcript reloads to show the action's effect.
        let loadsBefore = s.fake.backend.count("ConversationsService/GetConversation")
        #expect(loadsBefore >= 1)

        let link = try #require(s.bench.elements().first { MacE2E.role($0) == "AXButton" && MacE2E.name($0) == "arrow.up.right.square" })
        await s.bench.press(link)
        #expect(s.opener.opened == [URL(string: "https://example.test/chart")!])
    }

    @Test
    func aPluginActionWithNoOwnerDoesNothingInATranscript() async throws {
        let orphan = PluginRendererTests.fragment("card_list", #"{"items":[{"title":"Orphan action","action":"plugin:arm?id=o"}]}"#)
        let s = try await mount([ConversationFake.user("m1", "What now?"), ConversationFake.reply("m2", parent: "m1", "x", fragments: [orphan])])
        defer { s.close() }
        await s.bench.click(try #require(s.bench.control(containing: "Orphan action")))
        await s.bench.pump(0.4)
        #expect(s.fake.backend.count("ConversationsService/InvokePluginAction") == 0)
        #expect(sends(s.fake).isEmpty)
        #expect(s.model.draft.isEmpty)
    }

    // MARK: Welcome

    @Test
    func aWelcomeMessageRevealsOnceAndIsMarkedPlayed() async throws {
        let welcome = PsmithMessage(id: "w1", contextID: ConversationFake.contextID, role: .assistant,
                                    content: "Ahoy. Ask me about fractions.", isWelcome: true)
        let s = try await mount([welcome])
        defer { s.close() }
        await s.bench.waitFor("the reveal never finished", timeout: 8) { s.model.welcomePlayed.contains("w1") }
        await s.bench.waitForLabel(containing: "Ahoy. Ask me about fractions.")
    }
}
