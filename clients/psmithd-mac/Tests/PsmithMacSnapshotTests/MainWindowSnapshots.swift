import Testing
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI
import SnapshotHarness

/// The main window's boards as snapshots: the list column and reading
/// pane with the boards' content (see BoardProbe), at the default window
/// and the smallest one. Every conversation is from today so no weekday
/// label changes from one day to the next.
@MainActor
struct MainWindowSnapshots {
    private let sizes: [(label: String, size: CGSize)] = [
        ("default", CGSize(width: 1280, height: 800)),
        ("minWindow", CGSize(width: 1080, height: 600)),
    ]

    private static let conversations: [PsmithConversation] = [
        BoardProbe.conversation("c-weekly", "Weekly planning", "p-chief", daysAgo: 0, hour: 0, minute: 1, pinned: true),
        BoardProbe.conversation("c-scroll", "Scroll architecture review", "p-demo", daysAgo: 0, hour: 0, minute: 14),
        BoardProbe.conversation("c-pirate", "Pirate tutor: fractions", "p-pirate", daysAgo: 0, hour: 0, minute: 10),
        BoardProbe.conversation("c-council", "Council: pricing debate", "p-council", daysAgo: 0, hour: 0, minute: 5),
    ]

    private func window(
        selected: String? = "c-scroll",
        messages: [PsmithMessage] = BoardProbe.thread,
        streamingText: String = "",
        thinking: (text: String, finished: Bool)? = nil,
        isCompacting: Bool = false,
        configure: (ConversationViewModel, Navigator) -> Void = { _, _ in }
    ) -> some View {
        let app = SnapshotStubs.makeAppModel(profiles: BoardProbe.profiles, connectivityState: .online)
        let convos = SnapshotStubs.makeConversationsModel(client: app.client, conversations: Self.conversations,
                                                          profiles: BoardProbe.profiles, selectedID: selected)
        let model = SnapshotStubs.makeConversationViewModel(
            conversation: Self.conversations[1], client: app.client, messages: messages,
            contexts: [SnapshotFixtures.context(id: "context-c-scroll-1", conversationID: "c-scroll", messageCount: 92, lastMessageTotalTokens: 151_000, cumulativeCostUsd: 1.92),
                       SnapshotFixtures.context(id: "context-c-scroll-2", conversationID: "c-scroll", parentContextID: "context-c-scroll-1", messageCount: 36, lastMessageTotalTokens: 82_140, cumulativeCostUsd: 0.4183)],
            tokenCount: 82_140,
            streamRunID: streamingText.isEmpty && thinking == nil ? nil : "run",
            streamingText: streamingText,
            streamingThinking: thinking?.text ?? "",
            streamingThinkingStartedAt: thinking == nil ? nil : Self.thinkingStart,
            streamingThinkingFinishedAt: thinking?.finished == true ? Self.thinkingStart.addingTimeInterval(3.2) : nil,
            isCompacting: isCompacting)
        let navigator = Navigator()
        configure(model, navigator)
        return PsmithMacEnvironment(app: app, convos: convos, navigator: navigator, windowState: WindowState()) {
            BoardProbe.Window(convos: convos, model: selected == nil ? nil : model)
                // A ticking pill reads the wall clock; this stops it.
                .environment(\.thinkingClock, Self.thinkingStart.addingTimeInterval(3.2))
                .environment(\.theme, .slate)
                .background(Theme.slate.chrome)
        }
    }

    private static let thinkingStart = Date(timeIntervalSince1970: 1_780_000_000)

    private static let thinkingText = """
        The question is about three rules, so answer in that order: entry, following, parking.

        Entry first. The transcript is an eager stack, so the bottom anchor is exact on the first frame.

        Following: while the viewport sits at the bottom, any growth re-pins it. A scroll gesture lets go at once.

        Parking is the part that causes confusion. While a reply streams its row is clipped to one viewport.

        Then check the sending rule against the code before stating it.
        """

    /// Two providers, so a reply from the second reads as a model change.
    private static func twoProviders(_ m: ConversationViewModel) {
        m.availableModels = [SnapshotFixtures.userModel(),
                             SnapshotFixtures.userModel(providerID: "provider-google", modelID: "gemini-2.5-pro", displayName: "Gemini 2.5 Pro", favorite: false)]
        m.providerLabels = ["provider-anthropic": "Anthropic", "provider-google": "Google AI"]
        m.providerTypes = ["provider-anthropic": "anthropic", "provider-google": "google"]
    }

    @Test func conversation() { assertViewSnapshots(window(), sizes: sizes) }

    // MARK: Parity with iOS (boards Parity…)

    /// Board ParityEdit: a message open in the column's editor.
    @Test func editingAMessage() {
        assertViewSnapshots(window { m, _ in m.editingMessage = BoardProbe.thread[2] }, sizes: sizes)
    }

    /// A framing row has no role to flip and nothing to resend.
    @Test func editingASystemMessage() {
        let system = PsmithMessage(id: "s0", contextID: "context-c-scroll-2", role: .system,
                                   content: "You are a careful reviewer of scroll and layout code. Answer with the cause first, then the fix.")
        assertViewSnapshots(window(messages: [system] + BoardProbe.thread) { m, _ in m.editingMessage = system }, sizes: sizes)
    }

    /// Board ParityLogos: the mark on the header chip, on the line above a
    /// reply from a different model, in its usage panel, and on the
    /// inspector's Model row.
    @Test func providerMarksBesideModelNames() {
        let ctx = "context-c-scroll-2"
        let messages = [
            BoardProbe.thread[0], BoardProbe.thread[1],
            PsmithMessage(id: "g1", contextID: ctx, parentID: "m2", role: .user, content: "Summarize the fix in one line."),
            PsmithMessage(id: "g2", contextID: ctx, parentID: "g1", role: .assistant,
                          content: "End the stream wherever it is first seen, before the follow logic can pin.",
                          providerID: "provider-google", modelID: "gemini-2.5-pro", usage: BoardProbe.usage(cachedPct: 0.94)),
        ]
        assertViewSnapshots(window(messages: messages) { m, n in
            Self.twoProviders(m)
            m.selectedProviderID = "provider-google"
            m.selectedModelID = "gemini-2.5-pro"
            n.inspectorShown = true
            n.inspectorTab = .settings
        }, sizes: sizes)
    }

    /// Board ParityModelPage: the conversation follows its profile, so no
    /// row is checked and the Current row names the model in use.
    @Test func modelPageNamesTheCurrentModel() {
        assertViewSnapshots(window { m, n in
            Self.twoProviders(m)
            n.page = .models
        }, sizes: sizes)
    }

    /// Board ParityThinking: thinking shows under the pill while it arrives.
    @Test func thinkingShowsWhileTheModelThinks() {
        assertViewSnapshots(window(messages: [BoardProbe.thread[0]], thinking: (Self.thinkingText, false)), sizes: sizes)
    }

    /// Folded by a click on the pill, for the rest of that reply.
    @Test func thinkingFoldedWhileTheModelThinks() {
        assertViewSnapshots(window(messages: [BoardProbe.thread[0]], thinking: (Self.thinkingText, false)) { m, _ in
            m.liveThinkingFolded = true
        }, sizes: sizes)
    }

    /// Once the answer starts the thinking closes to "Thought for 3.2s".
    @Test func thinkingClosesWhenTheAnswerStarts() {
        assertViewSnapshots(window(messages: [BoardProbe.thread[0]], streamingText: "Entry anchors at the newest message.",
                                   thinking: (Self.thinkingText, true)), sizes: sizes)
    }

    /// Board ParityCompressFull: the card at the height of a column, its
    /// Instructions box taking everything the card gained.
    @Test func compressCardAtFullHeight() {
        let app = SnapshotStubs.makeAppModel(profiles: BoardProbe.profiles, connectivityState: .online)
        let model = SnapshotStubs.makeConversationViewModel(
            conversation: Self.conversations[1], client: app.client, messages: BoardProbe.thread, tokenCount: 82_140,
            showingCompactView: true,
            compactPromptDraft: "Summarize the conversation so far for a fresh context. Keep decisions, open questions, names and numbers.\n\nKeep the two rejected designs and why each lost.\n\nDrop the back-and-forth about file paths.",
            compactProviderID: "provider-anthropic", compactModelID: "claude-opus-4-7")
        assertViewSnapshots(
            CompressCard(model: model, room: 520, extra: .constant(0), full: .constant(true))
                .padding(20)
                .frame(maxHeight: .infinity, alignment: .bottom)
                .environment(app)
                .environment(\.theme, .slate)
                .background(Theme.slate.chrome),
            sizes: [("column", CGSize(width: 760, height: 560))])
    }

    @Test func inspectorContext() {
        assertViewSnapshots(window { _, n in n.inspectorShown = true; n.inspectorTab = .context }, sizes: sizes)
    }

    @Test func inspectorSettings() {
        assertViewSnapshots(window { _, n in n.inspectorShown = true; n.inspectorTab = .settings }, sizes: sizes)
    }

    @Test func inspectorPlugins() {
        assertViewSnapshots(window { _, n in n.inspectorShown = true; n.inspectorTab = .plugins }, sizes: sizes)
    }

    @Test func nothingOpen() { assertViewSnapshots(window(selected: nil), sizes: sizes) }

    @Test func listHidden() { assertViewSnapshots(window { _, n in n.listShown = false }, sizes: sizes) }

    @Test func compressInTheComposersPlace() {
        assertViewSnapshots(window { m, _ in
            m.showingCompactView = true
            m.compactPromptDraft = "Summarize the conversation so far for a fresh context. Keep decisions, open questions, names and numbers."
        }, sizes: sizes)
    }

    @Test func compacting() {
        assertViewSnapshots(window(streamingText: "The conversation reviews why the transcript jumps.", isCompacting: true), sizes: sizes)
    }

    @Test func summaryAwaitingReview() {
        assertViewSnapshots(window(messages: Array(BoardProbe.thread.prefix(2)) + [SnapshotFixtures.compressionSummaryMessage(contextID: "context-c-scroll-2")]), sizes: sizes)
    }

    @Test func truncatedSummaryAwaitingReview() {
        assertViewSnapshots(window(messages: Array(BoardProbe.thread.prefix(2)) + [SnapshotFixtures.compressionSummaryMessage(contextID: "context-c-scroll-2", finishReason: "max_tokens")]), sizes: sizes)
    }

    /// A compression the user stopped: the card says so instead of offering
    /// the partial text as a finished summary.
    @Test func stoppedSummaryAwaitingReview() {
        assertViewSnapshots(window(messages: Array(BoardProbe.thread.prefix(2)) + [SnapshotFixtures.compressionSummaryMessage(contextID: "context-c-scroll-2", finishReason: "user_cancelled")]), sizes: sizes)
    }

    @Test func streaming() {
        assertViewSnapshots(window(messages: [BoardProbe.thread[0]], streamingText: "Entry anchors at the newest message. While the view sits at the bottom, any growth re-pins it there."), sizes: sizes)
    }

    @Test func lastMessageUnanswered() {
        assertViewSnapshots(window(messages: BoardProbe.thread + [PsmithMessage(id: "m5", contextID: "context-c-scroll-2", parentID: "m4", role: .user, content: "And for the welcome reveal?")]), sizes: sizes)
    }

    @Test func failedReplyAndBanners() {
        let ctx = "context-c-scroll-2"
        assertViewSnapshots(window(messages: [
            BoardProbe.thread[0],
            PsmithMessage(id: "e", contextID: ctx, parentID: "m1", role: .assistant, content: "Partial", providerID: "provider-anthropic", modelID: "claude-opus-4-7",
                          errorText: "Anthropic returned 529: the API is overloaded. Try again in a moment."),
        ]) { m, _ in
            m.loadError = "Couldn’t load newer messages: the request timed out."
            m.compactError = "Claude Haiku 4.5 can’t fit 82,140 tokens."
        }, sizes: sizes)
    }

    @Test func modelPage() { assertViewSnapshots(window { _, n in n.page = .models }, sizes: sizes) }

    @Test func callSettingsPage() { assertViewSnapshots(window { _, n in n.page = .callSettings }, sizes: sizes) }

    @Test func fullTextPage() {
        assertViewSnapshots(window { _, n in
            n.page = .fullText(title: "Full text", markdown: String(repeating: "The eager stack makes every offset exact. ", count: 40))
        }, sizes: sizes)
    }

    @Test func usageDetails() {
        let message = BoardProbe.thread[1]
        let model = SnapshotStubs.makeConversationViewModel(messages: BoardProbe.thread)
        assertViewSnapshots(
            MessageUsageDetails(message: message, model: model).padding(20).environment(\.theme, .slate).background(Theme.slate.chrome),
            sizes: [("column", CGSize(width: 760, height: 160))])
    }
}
