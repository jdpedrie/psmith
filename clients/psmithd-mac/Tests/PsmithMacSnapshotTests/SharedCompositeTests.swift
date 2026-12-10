import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
@testable import PsmithKit
import PsmithUI

/// The PsmithUI views both clients can show (the shared onboarding, the
/// elicitation form, the compression bar and card, pane chrome, the
/// toast, the welcome reveal), hosted on the Mac and driven for real.
///
/// These views use the system's button styles, which on the Mac are
/// AppKit buttons: one tracks a mouse press in its own event loop, and a
/// synthetic press never ends. They are pressed through accessibility,
/// which runs the same action. Plain-styled controls are clicked.
@Suite(.serialized)
@MainActor
struct SharedCompositeTests {
    // MARK: Shared onboarding

    private func mountOnboarding(_ backend: FakeBackend) async -> (Bench, BenchWorld) {
        let world = BenchWorld(backend: backend)
        let bench = await world.mount(OnboardingView(), size: CGSize(width: 900, height: 700))
        return (bench, world)
    }

    private func config(_ req: Psmith_V1_CreateUserModelProviderRequest) -> [String: String] {
        (try? JSONSerialization.jsonObject(with: req.config) as? [String: String]) ?? [:]
    }

    @Test
    func theSharedOnboardingAddsAProviderAndEnablesTheModelsLeftTicked() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        OnboardingTests.serve(backend, models: OnboardingTests.models)
        let (bench, world) = await mountOnboarding(backend)
        defer { bench.close() }
        await world.app.providers.load()
        await bench.waitForLabel(containing: "Groq")
        #expect(bench.has("Welcome to Psmith"))
        #expect(bench.has("Choose a provider"))
        bench.snapshot("provider")

        await bench.click(try #require(bench.control(containing: "Groq")))
        await bench.waitForLabel("Add Provider")
        #expect(bench.field("e.g. Anthropic")?.stringValue == "Groq")
        #expect(bench.field("https://api.example.com/v1")?.stringValue == "https://api.groq.com/openai/v1")
        #expect(bench.has("Often set via the GROQ_API_KEY environment variable."))
        #expect(bench.has("Required for OpenAI-compatible providers."))
        #expect(!bench.isEnabled("Add Provider"))
        await bench.fill("sk-…", "gsk-test")
        #expect(bench.isEnabled("Add Provider"))
        bench.snapshot("credentials")

        await bench.press("Add Provider")
        await bench.waitForLabel("Enable models")
        let sent = try #require(backend.requests("ModelProvidersService/CreateUserModelProvider", as: Psmith_V1_CreateUserModelProviderRequest.self).first)
        #expect(sent.type == "openai-compatible" && sent.label == "Groq")
        #expect(config(sent) == ["api_key": "gsk-test", "base_url": "https://api.groq.com/openai/v1", "preset_id": "groq"])
        await bench.waitForLabel(containing: "Llama 3.3 70B")
        #expect(bench.has(containing: "(already enabled)"))
        #expect(!Bench.isEnabled(bench.control(containing: "Gemma 2")), "a model already on isn't a choice")
        bench.snapshot("models")

        // Untick the preselected one, tick the other.
        await bench.click(try #require(bench.control(containing: "Llama 3.3 70B")))
        #expect(!bench.isEnabled("Finish setup"), "nothing ticked")
        await bench.click(try #require(bench.control(containing: "Whisper Large")))
        await bench.press("Finish setup")
        await bench.waitFor("the models were never enabled") { backend.count("ModelProvidersService/EnableModels") == 1 }
        #expect(backend.requests("ModelProvidersService/EnableModels", as: Psmith_V1_EnableModelsRequest.self).first?.modelIds == ["whisper-large"])
        await bench.waitFor("the gate never lifted") { !world.app.providers.needsOnboarding }
    }

    @Test
    func theSharedOnboardingKeepsItsPlaceWhenTheServerRefuses() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        OnboardingTests.serve(backend, models: OnboardingTests.models)
        backend.fail("ModelProvidersService/CreateUserModelProvider", code: "invalid_argument", "the key was rejected")
        let (bench, _) = await mountOnboarding(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Anthropic")
        await bench.click(try #require(bench.control(containing: "Anthropic")))
        await bench.waitForLabel("Add Provider")
        #expect(bench.field("https://api.example.com/v1") == nil, "a native driver has no base URL")
        await bench.fill("sk-…", "bad")
        await bench.press("Add Provider")
        await bench.waitForLabel(containing: "Couldn't add provider")
        #expect(bench.has(containing: "the key was rejected"))
        #expect(bench.has("Add Provider"))
        await bench.press("Back")
        await bench.waitForLabel("Choose a provider")
        #expect(!bench.has(containing: "Couldn't add provider"))

        // A custom endpoint needs its address before it can be added.
        await bench.click(try #require(bench.control(containing: "Custom endpoint")))
        await bench.fill("sk-…", "key")
        #expect(!bench.isEnabled("Add Provider"))
        await bench.fill("https://api.example.com/v1", "http://localhost:11434/v1")
        #expect(bench.isEnabled("Add Provider"))
    }

    @Test
    func theSharedOnboardingRetriesAFailedListingAndReportsAFailedEnable() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        OnboardingTests.serve(backend, models: OnboardingTests.models)
        backend.fail("ModelProvidersService/DiscoverModels", code: "unavailable", "the provider timed out")
        backend.fail("ModelProvidersService/EnableModels", code: "internal", "the catalog is locked")
        let (bench, world) = await mountOnboarding(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Groq")
        await bench.click(try #require(bench.control(containing: "Groq")))
        await bench.fill("sk-…", "gsk-test")
        await bench.press("Add Provider")
        await bench.waitForLabel("Retry discovery")
        #expect(bench.has(containing: "Provider added, but model discovery failed"))
        #expect(world.app.providers.providers.map(\.id) == ["provider-new"])

        await bench.press("Retry discovery")
        await bench.waitForLabel(containing: "Discovery failed")
        var found = Psmith_V1_DiscoverModelsResponse()
        found.models = OnboardingTests.models
        backend.stub("ModelProvidersService/DiscoverModels", found)
        await bench.press("Retry discovery")
        await bench.waitForLabel(containing: "Llama 3.3 70B")

        await bench.click(try #require(bench.control(containing: "Llama 3.3 70B")))
        await bench.press("Finish setup")
        await bench.waitForLabel(containing: "Couldn't enable models")
        #expect(bench.has(containing: "the catalog is locked"))
        await bench.press("Back")
        await bench.waitForLabel("Add Provider")
    }

    @Test
    func theSharedOnboardingWaitsForItsTemplates() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, _) = await mountOnboarding(backend)
        defer { bench.close() }
        #expect(bench.has("Choose a provider"))
        #expect(bench.views(NSProgressIndicator.self).count == 1, "a spinner stands in for the grid")
        #expect(backend.count("ModelProvidersService/ListProviderTemplates") == 1)
    }

    // MARK: The elicitation form

    private func mountSheet(_ app: AppModel, schema: Data = ComposerSlotsTests.schema) async -> Bench {
        let pending = ComposerSlotsTests.pending(schema: schema)
        return await Bench.mount(
            BenchWorld().wrap(ElicitSheet(conversationID: "conv-1", pending: pending).shellStage(), app: app),
            size: CGSize(width: 480, height: 440))
    }

    @Test
    func theFormSendsTypedValuesOnceTheRequiredFieldIsFilled() async throws {
        let server = try SlotsJSONServer()
        defer { server.stop() }
        let app = ComposerSlotsTests.elicitApp(server)
        let bench = await mountSheet(app)
        defer { bench.close() }
        #expect(bench.has("GitHub needs input"))
        #expect(bench.has("GitHub needs a token to list your repositories."))
        #expect(bench.has("Api Key") && bench.has("Org Name") && bench.has("Port") && bench.has("Remember"))
        #expect(bench.all("required", text: true).count == 2, "the key and the switch are marked")
        #expect(bench.has("From the developer console"))
        #expect(!bench.isEnabled("Submit"))
        bench.snapshot("form")

        let fields = bench.fields()
        #expect(fields.count == 3)
        #expect(fields[0] is NSSecureTextField)
        await bench.type("ghp_1", into: fields[0])
        await bench.type("acme", into: fields[1])
        await bench.type("8080", into: fields[2])
        #expect(bench.isEnabled("Submit"))
        let toggle = try #require(bench.views(NSSwitch.self).first)
        toggle.performClick(nil)
        await bench.pump(0.2)

        await bench.press("Submit")
        await bench.waitFor("the answer never reached the server") { server.calls.count == 1 }
        let call = try #require(server.calls.first)
        #expect(call.path == "/conversations/conv-1/elicitations/elicit-1/respond")
        #expect(call.json["action"] as? String == "accept")
        let content = try #require(call.json["content"] as? [String: Any])
        #expect(content["api_key"] as? String == "ghp_1")
        #expect(content["org_name"] as? String == "acme")
        #expect(content["port"] as? Int == 8080)
        #expect(content["remember"] as? Bool == true)
        await bench.waitFor("the request stayed pending") { ComposerSlotsTests.waiting(app).isEmpty }
    }

    @Test
    func theFormsDeclineAndCancelSendNoContentAndAGoneRequestIsCleared() async throws {
        for (button, action, status) in [("Decline", "decline", 200), ("Cancel", "cancel", 204), ("Cancel", "cancel", 404)] {
            let server = try SlotsJSONServer()
            defer { server.stop() }
            server.status.value = status
            let app = ComposerSlotsTests.elicitApp(server)
            let bench = await mountSheet(app)
            defer { bench.close() }
            await bench.press(button)
            await bench.waitFor("\(button) never reached the server") { server.calls.count == 1 }
            #expect(server.calls.first?.json["action"] as? String == action)
            #expect(server.calls.first?.json["content"] == nil)
            await bench.waitFor("the request stayed pending after \(button) (\(status))") { ComposerSlotsTests.waiting(app).isEmpty }
        }
    }

    @Test
    func theFormShowsAServerErrorAndKeepsTheRequest() async throws {
        let server = try SlotsJSONServer()
        defer { server.stop() }
        server.status.value = 500
        server.reply.value = "elicit store unavailable"
        let app = ComposerSlotsTests.elicitApp(server)
        // A schema with nothing required: Submit is on from the start.
        let bench = await mountSheet(app, schema: Data(#"{"properties":{"note":{"type":"string"},"count":{"type":"number"}}}"#.utf8))
        defer { bench.close() }
        #expect(bench.isEnabled("Submit"))
        await bench.press("Submit")
        await bench.waitForLabel(containing: "elicit store unavailable")
        #expect(ComposerSlotsTests.waiting(app) == ["elicit-1"])
        let sent = try #require(server.calls.first?.json["content"] as? [String: Any])
        #expect(sent["note"] as? String == "" && sent["count"] as? Int == 0, "untouched fields go as empty and zero")
    }

    // MARK: The compression review bar

    private func mountBar(_ backend: FakeBackend, finishReason: String? = nil) async -> (Bench, ConversationViewModel, PsmithMessage) {
        let world = BenchWorld(backend: backend)
        let summary = SnapshotFixtures.compressionSummaryMessage(finishReason: finishReason)
        let model = SnapshotStubs.makeConversationViewModel(client: world.app.client, messages: SnapshotFixtures.sampleMessages() + [summary])
        let bench = await world.mount(VStack { Spacer(minLength: 0); CompressionReviewBar(message: summary, model: model) },
                                      size: CGSize(width: 720, height: 110))
        return (bench, model, summary)
    }

    @Test
    func theBarsConfirmPromotesTheSummaryAndATruncatedOneIsFlagged() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var promoted = Psmith_V1_PromoteCompactionToNewContextResponse()
        promoted.context.id = "context-fresh"
        backend.stub("ConversationsService/PromoteCompactionToNewContext", promoted)
        let (cut, _, _) = await mountBar(backend, finishReason: "length")
        #expect(cut.has("Truncated summary awaiting review"))
        #expect(cut.has(containing: "hit the model's output limit"))
        cut.snapshot("bar-truncated")
        cut.close()

        let (bench, model, summary) = await mountBar(backend)
        defer { bench.close() }
        #expect(bench.has("Compression awaiting review"))
        #expect(bench.has("Confirm to continue in a fresh context, or delete to resume here."))
        #expect(bench.isEnabled("Delete"))
        bench.snapshot("bar")
        await bench.press("Confirm")
        await bench.waitFor("the summary was never promoted") { model.lastPromotedContextID == "context-fresh" }
        #expect(backend.requests("ConversationsService/PromoteCompactionToNewContext", as: Psmith_V1_PromoteCompactionToNewContextRequest.self).map(\.messageID) == [summary.id])
        await bench.waitForLabel("Confirm")
    }

    // MARK: The compression summary card

    private func mountCard(_ backend: FakeBackend, _ message: PsmithMessage, height: CGFloat = 260,
                           setup: (ConversationViewModel) -> Void = { _ in }) async -> (Bench, ConversationViewModel) {
        let world = BenchWorld(backend: backend)
        let model = SnapshotStubs.makeConversationViewModel(client: world.app.client, messages: SnapshotFixtures.sampleMessages() + [message])
        setup(model)
        let bench = await world.mount(CompressionSummaryCard(message: message, model: model).padding(20).shellStage(),
                                      size: CGSize(width: 720, height: height))
        return (bench, model)
    }

    private static func summary(error: String? = nil, content: String = "**Summary:** the user asked about snapshot testing.",
                                modelID: String? = "claude-opus-4-7", providerID: String? = "provider-anthropic",
                                usage: PsmithMessageUsage? = nil, finishReason: String? = nil) -> PsmithMessage {
        // The markdown cache is keyed by message id: a text of its own
        // gets an id of its own.
        PsmithMessage(id: "msg-shared-summary-\(content.count)", contextID: "context-conv-1-1", parentID: nil, role: .compressionSummary, content: content,
                      providerID: providerID, modelID: modelID, usage: usage, errorText: error, finishReason: finishReason)
    }

    @Test
    func theCardNamesItsModelAndWhatTheSummaryCost() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, _) = await mountCard(backend, Self.summary(usage: SnapshotFixtures.standardUsage()))
        defer { bench.close() }
        #expect(bench.has("Compression summary"))
        #expect(bench.has("Anthropic Claude Opus 4.7"))
        #expect(bench.has("in: 1,280 (980 cached) · cw: 220 · out: 462 · $0.0595"))
        #expect(!bench.has("Truncated"))
        #expect(!bench.has("Dismiss"), "a clean summary's actions are in the review card, not here")
        await bench.waitForLabel(containing: "the user asked about snapshot testing")
        await bench.pump(0.3)
        bench.snapshot("card")
    }

    @Test
    func theCardsModelLabelFallsBackToWhatItKnows() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        // A model no longer enabled, on a known provider.
        let (a, _) = await mountCard(backend, Self.summary(modelID: "claude-old"))
        #expect(a.has("Anthropic claude-old"))
        a.close()
        // No provider recorded, model known.
        let (b, _) = await mountCard(backend, Self.summary(providerID: nil))
        #expect(b.has("Claude Opus 4.7"))
        b.close()
        // Neither known: the raw id.
        let (c, _) = await mountCard(backend, Self.summary(modelID: "mystery-1", providerID: nil))
        #expect(c.has("mystery-1"))
        c.close()
        // No model at all, and usage with only an output count.
        let usage = PsmithMessageUsage(inputTokens: nil, outputTokens: 462, cacheReadTokens: nil, cacheWriteTokens: nil, reasoningTokens: nil,
                                       inputCostUsd: nil, outputCostUsd: nil, cacheReadCostUsd: nil, cacheWriteCostUsd: nil, totalCostUsd: nil)
        let (d, _) = await mountCard(backend, Self.summary(modelID: nil, usage: usage))
        defer { d.close() }
        #expect(!d.has(containing: "Claude Opus"))
        #expect(d.has("out: 462"))
    }

    @Test
    func aTruncatedSummaryIsBadgedAndWarned() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, _) = await mountCard(backend, Self.summary(finishReason: "max_tokens"))
        defer { bench.close() }
        #expect(bench.has("Truncated"))
        #expect(bench.has(containing: "Cut off at the model's output limit"))
        await bench.waitForLabel(containing: "the user asked about snapshot testing")
        await bench.pump(0.3)
        bench.snapshot("card-truncated")
    }

    @Test
    func aFailedSummaryShowsWhyWithDismissAndRetry() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var run = Psmith_V1_CompactResponse()
        run.streamRun.id = "run-retry"
        backend.stub("ConversationsService/Compact", run)
        let failed = Self.summary(error: "context_length_exceeded: too many tokens", content: "The conversation began with a question about")
        let (bench, model) = await mountCard(backend, failed)
        defer { bench.close() }
        #expect(bench.has("Compression failed"))
        #expect(bench.has("context_length_exceeded: too many tokens"))
        #expect(bench.has("Partial summary streamed before failure"))
        #expect(!bench.has(containing: "The conversation began with a question about"), "the partial text is folded away")
        bench.snapshot("card-failed")

        await bench.press("Retry")
        await bench.waitFor("the retry never reached the server") { backend.count("ConversationsService/Compact") == 1 }
        let retry = try #require(backend.requests("ConversationsService/Compact", as: Psmith_V1_CompactRequest.self).first)
        #expect(retry.conversationID == "conv-1")
        #expect(!retry.hasCompressionGuide, "a retry uses the profile's defaults")
        await bench.waitFor("the retry never started compacting") { model.isCompacting }
        #expect(!bench.isEnabled("Retry"), "one compression at a time")

        await bench.press("Dismiss")
        await bench.waitFor("the dismiss never reached the server") { backend.count("ConversationsService/DeleteMessage") == 1 }
        #expect(backend.requests("ConversationsService/DeleteMessage", as: Psmith_V1_DeleteMessageRequest.self).first?.id == failed.id)
        await bench.waitFor("the failed summary stayed") { !model.messages.contains { $0.id == failed.id } }
    }

    @Test
    func aFailureWithNoPartialTextHasNothingToUnfold() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let (bench, _) = await mountCard(backend, Self.summary(error: "the provider timed out", content: ""))
        defer { bench.close() }
        #expect(bench.has("the provider timed out"))
        #expect(!bench.has("Partial summary streamed before failure"))
    }

    @Test
    func selectionModeShowsDoneInTheHeaderAndItLeavesTheMode() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        let message = Self.summary()
        let (bench, model) = await mountCard(backend, message)
        defer { bench.close() }
        #expect(!bench.has("Done selecting"))
        model.selectingTextMessageID = message.id
        await bench.waitForLabel("Done selecting")
        #expect(bench.views(NSTextView.self).contains { $0.string.contains("the user asked about snapshot testing") },
                "the whole summary is one selectable text view")
        await bench.press("Done selecting")
        #expect(model.selectingTextMessageID == nil)
        await bench.waitForNoLabel("Done selecting")
    }

    // MARK: Pane chrome

    private struct ChromeHost: View {
        @State var adds = 0
        var body: some View {
            VStack(spacing: 0) {
                PaneHeader("Providers", subtitle: "3 configured") {
                    Button("Add") { adds += 1 }
                }
                PaneHeader("Usage")
                PaneHeader("Empty subtitle", subtitle: "")
                EmptyStateView("No providers yet", systemImage: "cpu", description: "Add one to **start chatting**.")
                EmptyStateView("Nothing selected", systemImage: "tray")
                PaneFooter {
                    Text("added \(adds)")
                    Spacer()
                }
            }
        }
    }

    @Test
    func paneHeadersFootersAndEmptyStatesLineUpAndTheTrailingButtonWorks() async throws {
        let bench = await BenchWorld().mount(ChromeHost(), size: CGSize(width: 420, height: 420))
        defer { bench.close() }
        #expect(bench.has("Providers") && bench.has("3 configured"))
        #expect(bench.has("Usage"))
        #expect(bench.has("No providers yet"))
        #expect(bench.has("Add one to start chatting."), "the description takes markdown")
        #expect(bench.has("Nothing selected"))
        #expect(paneHeaderHeight == 36 && paneFooterHeight == 40)
        bench.snapshot("pane-chrome")
        await bench.press("Add")
        await bench.press("Add")
        #expect(bench.has("added 2"))
    }

    // MARK: Toast

    private struct ToastHost: View {
        @State var message: String?
        var body: some View {
            VStack {
                Button("Promote") { message = "Switched to the new context" }
                Color.clear.frame(height: 1).accessibilityElement().accessibilityLabel(message == nil ? "toast none" : "toast set")
                Spacer()
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .toast(message: $message, systemImage: "checkmark.circle", duration: 0.6)
        }
    }

    @Test
    func aToastShowsItsMessageAndClearsItselfAfterItsDuration() async {
        let bench = await Bench.mount(ToastHost(), size: CGSize(width: 420, height: 260))
        defer { bench.close() }
        #expect(bench.has("toast none"))
        #expect(!bench.has("Switched to the new context"))
        await bench.press("Promote")
        await bench.waitForLabel("Switched to the new context", timeout: 2)
        #expect(bench.has("toast set"))
        await bench.waitFor("the toast never cleared its message", timeout: 4) { bench.has("toast none") }
        await bench.waitForNoLabel("Switched to the new context", timeout: 3)
    }

    @Test
    func aToastIsACapsuleWithItsIconAndWrapsToTwoLines() {
        assertViewSnapshot(
            VStack(spacing: 12) {
                Toast(text: "Switched to the new context", systemImage: "checkmark.circle")
                Toast(text: "No icon here")
                Toast(text: "A long confirmation that has to wrap onto a second line because the toast is narrow").frame(width: 260)
            }
            .padding(24).background(Color.gray),
            size: CGSize(width: 360, height: 220))
    }

    // MARK: Welcome reveal

    private struct RevealHost: View {
        let text: String
        let rate: Double
        @State var done = 0
        var body: some View {
            VStack(alignment: .leading) {
                WelcomeReveal(text: text, tokensPerSecond: rate) { done += 1 }
                Color.clear.frame(height: 1).accessibilityElement().accessibilityLabel("done \(done)")
            }
            .padding(20)
            .shellStage()
        }
    }

    @Test
    func theWelcomeIsRevealedWordByWordAndReportsDoneOnce() async {
        let text = "Hello there. Ask me anything about your trip to Lisbon."
        let bench = await BenchWorld().mount(RevealHost(text: text, rate: 4), size: CGSize(width: 520, height: 140), settle: 0.3)
        defer { bench.close() }
        // Ten words at four a second: part way in, only the start shows.
        #expect(bench.has(containing: "Hello"))
        #expect(!bench.has(containing: "Lisbon"), "\(bench.labels())")
        #expect(bench.has("done 0"))
        await bench.waitForLabel(containing: "Lisbon.", timeout: 6)
        #expect(bench.has(containing: text), "every character arrives, spaces included")
        await bench.waitForLabel("done 1", timeout: 2)
        await bench.pump(0.5)
        #expect(bench.has("done 1"))
    }

    @Test
    func aFastRevealOfMultilineTextKeepsItsLineBreaks() async {
        let text = "First line.\n\nSecond paragraph, after a blank line."
        let bench = await BenchWorld().mount(RevealHost(text: text, rate: 400), size: CGSize(width: 520, height: 160))
        defer { bench.close() }
        await bench.waitForLabel("done 1", timeout: 4)
        #expect(bench.has(containing: "First line."))
        #expect(bench.has(containing: "Second paragraph, after a blank line."))
        bench.snapshot("reveal-done")
    }
}
