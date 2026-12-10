import Testing
import AppKit
import SwiftUI
import MarkdownUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The row-level views both apps share (PsmithUI/Composite and Atomic),
/// mounted on their own: what each shows for its inputs and what a click
/// on it changes.
@Suite(.serialized)
@MainActor
struct SharedRowViewTests {
    /// State a hosted view writes through a binding, readable by the test.
    @MainActor
    @Observable
    final class Box {
        var on = false
        var other = false
        var count = 0
        var strings: [String] = []
        var token: String?
    }

    private func mount<V: View>(_ view: V, size: CGSize = CGSize(width: 520, height: 360)) async -> Bench {
        await BenchWorld().mount(view.padding(16).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading), size: size)
    }

    private func frame(_ bench: Bench, _ label: String) -> CGRect? {
        bench.elements().first { MacE2E.name($0) == label }.flatMap(bench.frame)
    }

    // MARK: ToolCallSettledDisclosure

    private struct SettledHost: View {
        let call: PsmithToolCall
        @Bindable var box: Box
        var body: some View { ToolCallSettledDisclosure(call: call, isExpanded: $box.on) }
    }

    @Test
    func aSettledToolCallOpensOnAClickToItsInputAndOutput() async throws {
        let call = PsmithToolCall(id: "c1", name: "web_search", input: Data(#"{"query":"derby","count":3}"#.utf8),
                                  output: Data(#"{"results":[{"title":"Chart"}]}"#.utf8), error: nil, elapsedMs: 412, providerOpaque: nil)
        let box = Box()
        let bench = await mount(SettledHost(call: call, box: box))
        defer { bench.close() }
        #expect(bench.has(containing: "Used web_search (0.4s)"))
        #expect(!bench.has("INPUT"), "folded until asked")

        await bench.click(try #require(bench.control(containing: "Used web_search")))
        #expect(box.on)
        await bench.waitForLabel("INPUT")
        // Keys sorted, so the same call reads the same every time.
        #expect(bench.has("{\n  \"count\" : 3,\n  \"query\" : \"derby\"\n}"))
        #expect(bench.has("OUTPUT"))
        #expect(bench.has(containing: "\"title\" : \"Chart\""))
        bench.snapshot("tool-call-open")

        await bench.click(try #require(bench.control(containing: "Used web_search")))
        #expect(!box.on)
        await bench.waitForNoLabel("INPUT")
    }

    @Test
    func aFailedToolCallShowsItsErrorInPlaceOfOutputAndOddPayloadsStayReadable() async throws {
        let failed = PsmithToolCall(id: "c2", name: "web_search", input: Data("not json at all".utf8), output: Data(),
                                    error: "upstream rate-limited", elapsedMs: 1_240, providerOpaque: nil)
        let box = Box()
        box.on = true
        var bench = await mount(SettledHost(call: failed, box: box))
        #expect(bench.has(containing: "web_search failed (1.2s)"))
        #expect(bench.has("ERROR"))
        #expect(bench.has("upstream rate-limited"))
        #expect(!bench.has("OUTPUT"))
        #expect(bench.has("not json at all"), "input that isn't JSON shows as it came")
        bench.snapshot("tool-call-failed")
        bench.close()

        let empty = PsmithToolCall(id: "c3", name: "noop", input: Data(), output: Data([0xFF, 0xFE, 0xFD]), error: nil, elapsedMs: 0, providerOpaque: nil)
        bench = await mount(SettledHost(call: empty, box: box))
        #expect(bench.has("(empty)"))
        #expect(bench.has("(unreadable: 3 bytes)"))
        bench.close()
    }

    // MARK: ToolCallLivePill

    private struct LiveHost: View {
        let call: LiveToolCall
        @Bindable var box: Box
        var expandable = true
        var body: some View {
            if expandable { ToolCallLivePill(call: call, isExpanded: $box.on) } else { ToolCallLivePill(call: call) }
        }
    }

    private static func live(_ name: String, input: String = "", argsDone: Bool = false, result: Bool = false,
                             output: Data? = nil, error: String? = nil, elapsedMs: Int64? = nil) -> LiveToolCall {
        let start = Date().addingTimeInterval(-5)
        var c = LiveToolCall(id: "live-\(name)", name: name, startedAt: start)
        c.input = input
        if argsDone { c.argsCompletedAt = start.addingTimeInterval(1) }
        if result { c.resultArrivedAt = start.addingTimeInterval(3) }
        c.output = output
        c.error = error
        c.elapsedMs = elapsedMs
        return c
    }

    @Test
    func aLiveToolCallNamesItsPhaseAndOpensOnWhatHasArrivedSoFar() async throws {
        let box = Box()
        var bench = await mount(LiveHost(call: Self.live("grep"), box: box))
        #expect(bench.has(containing: "Using grep ("))
        await bench.click(try #require(bench.control(containing: "Using grep")))
        #expect(box.on)
        await bench.waitForLabel("INPUT")
        #expect(bench.all("(streaming…)", text: true).count == 2, "neither the arguments nor the result have arrived")
        bench.close()

        box.on = true
        bench = await mount(LiveHost(call: Self.live("grep", input: #"{"pattern":"TODO"}"#, argsDone: true), box: box))
        #expect(bench.has(containing: "Processing grep result ("))
        #expect(bench.has("{\n  \"pattern\" : \"TODO\"\n}"))
        #expect(bench.has("(streaming…)"), "the output is still on its way")
        bench.close()

        bench = await mount(LiveHost(call: Self.live("grep", input: #"{"pattern":"TODO"}"#, argsDone: true, result: true,
                                                     output: Data(#"{"hits":2}"#.utf8), elapsedMs: 1_500), box: box))
        #expect(bench.has(containing: "Used grep (1.5s)"), "the server's own timing wins")
        #expect(bench.has("{\n  \"hits\" : 2\n}"))
        bench.snapshot("live-tool-done-open")
        await bench.click(try #require(bench.control(containing: "Used grep")))
        #expect(!box.on)
        bench.close()

        box.on = true
        // No server timing: result minus the end of the arguments.
        bench = await mount(LiveHost(call: Self.live("grep", argsDone: true, result: true, error: "no such directory"), box: box))
        #expect(bench.has(containing: "grep failed (2.0s)"))
        #expect(bench.has("ERROR"))
        #expect(bench.has("no such directory"))
        bench.close()

        // A result with no bytes and no arguments timing: counted from the start.
        bench = await mount(LiveHost(call: Self.live("grep", result: true), box: box))
        #expect(bench.has(containing: "Used grep (3.0s)"))
        #expect(bench.has("(empty)"))
        bench.close()
    }

    @Test
    func aLivePillWithNoBindingIsNotAControl() async {
        let box = Box()
        box.on = true
        let bench = await mount(LiveHost(call: Self.live("grep", input: #"{"a":1}"#, argsDone: true), box: box, expandable: false))
        defer { bench.close() }
        #expect(bench.has(containing: "Processing grep result"))
        #expect(bench.control(containing: "Processing grep result") == nil)
        #expect(!bench.has("INPUT"))
    }

    // MARK: StreamingRow

    private struct StreamHost: View {
        var text = ""
        var thinking = ""
        var started: Date?
        var finished: Date?
        var calls: [LiveToolCall] = []
        var compression = false
        var components: [PsmithStreamingComponentTag] = []
        var expiring: PsmithInlineExpiringTag?
        var foldable = false
        var toolsExpandable = false
        @Bindable var box: Box
        var body: some View {
            StreamingRow(text: text, thinkingText: thinking, thinkingStartedAt: started, thinkingFinishedAt: finished,
                         thinkingExpanded: $box.on, liveThinkingFolded: foldable ? $box.other : nil, toolCalls: calls,
                         toolCallExpansionBinding: toolsExpandable ? { _ in $box.on } : nil,
                         isCompression: compression, streamingComponents: components, inlineExpiringTag: expiring)
        }
    }

    @Test
    func aStreamWithNothingYetShowsAnEllipsisAndTextReplacesIt() async {
        let box = Box()
        var bench = await mount(StreamHost(box: box))
        #expect(bench.has("ASSISTANT"))
        #expect(bench.has("…"))
        bench.close()
        bench = await mount(StreamHost(text: "Entry anchors at the newest message.", box: box))
        #expect(bench.has(containing: "Entry anchors at the newest message."))
        #expect(!bench.has("…"))
        bench.close()
        // A tool call in flight is activity enough: no placeholder.
        bench = await mount(StreamHost(calls: [Self.live("grep")], box: box))
        #expect(bench.has(containing: "Using grep"))
        #expect(!bench.has("…"))
        #expect(bench.control(containing: "Using grep") == nil, "pills aren't controls unless the owner asks")
        bench.close()
    }

    @Test
    func aCompressionStreamWearsTheSummaryHeader() async {
        let box = Box()
        let bench = await mount(StreamHost(text: "The conversation reviews why the transcript jumps.", compression: true, box: box))
        defer { bench.close() }
        #expect(bench.has("Compression summary"))
        #expect(!bench.has("ASSISTANT"))
        #expect(bench.has(containing: "The conversation reviews why"))
        bench.snapshot("streaming-compression")
    }

    @Test
    func streamedComponentBlocksRenderLiveAndAnOpenOneWaitsAsAnEllipsis() async throws {
        let tags = [PsmithStreamingComponentTag(tag: "choices", component: "choice_list"),
                    PsmithStreamingComponentTag(tag: "say", component: "text")]
        let box = Box()
        let closed = """
            Pick one, <b>boldly</b>:
            <choices>{"items":[{"label":"A. Attack the gate","action":"send:A"}]}</choices>
            <say>Folded into the prose.</say> Done.
            """
        var bench = await mount(StreamHost(text: closed, components: tags, box: box))
        #expect(bench.has(containing: "Pick one"))
        #expect(bench.has(containing: "A. Attack the gate"), "the closed block draws as its component")
        #expect(bench.has(containing: "Folded into the prose."), "a text component's body joins the prose")
        #expect(!bench.has(containing: "<choices>"))
        #expect(!bench.has(containing: "\"items\""), "no JSON flashes mid-stream")
        bench.close()

        // Open tag, no close yet.
        bench = await mount(StreamHost(text: "Pick one:\n<choices>{\"items\":[{\"la", components: tags, box: box))
        #expect(bench.has(containing: "Pick one:"))
        #expect(bench.has("…"))
        #expect(!bench.has(containing: "items"))
        bench.close()

        // The tag itself still being typed.
        bench = await mount(StreamHost(text: "Pick one:\n<choi", components: tags, box: box))
        #expect(bench.has("…"))
        #expect(!bench.has(containing: "<choi"))
        bench.close()

        // A closed block whose body isn't JSON holds its place and the stream carries on.
        bench = await mount(StreamHost(text: "Before. <choices>just words</choices> After.", components: tags, box: box))
        #expect(bench.has("…"))
        #expect(bench.has(containing: "After."))
        #expect(!bench.has(containing: "just words"))
        bench.close()

        // With no components declared, angle brackets are just text.
        bench = await mount(StreamHost(text: "Generics look like Array<Int> here.", box: box))
        #expect(bench.has(containing: "Array<Int>"))
        bench.close()
    }

    @Test
    func liveThinkingIsOpenWhileTheModelThinksAndAClickFoldsItForTheReply() async throws {
        let box = Box()
        // No pinned clock here, so the pill ticks on its own timeline.
        var bench = await mount(StreamHost(thinking: "Weighing the swap against the pin.", started: Date().addingTimeInterval(-2),
                                           foldable: true, box: box))
        #expect(bench.has(containing: "Thinking… ("))
        #expect(bench.has("Weighing the swap against the pin."), "thinking shows as it arrives")
        await bench.click(try #require(bench.control(containing: "Thinking…")))
        #expect(box.other, "the fold is remembered for this reply")
        await bench.waitForNoLabel("Weighing the swap against the pin.")
        #expect(!box.on, "the settled disclosure's own flag is untouched")
        bench.close()

        // The answer has started: the pill settles and follows `thinkingExpanded`.
        let start = Date().addingTimeInterval(-10)
        bench = await mount(StreamHost(text: "Here is the answer.", thinking: "Weighing the swap against the pin.",
                                       started: start, finished: start.addingTimeInterval(6.2), foldable: true, box: box))
        #expect(bench.has(containing: "Thought for 6.2s"))
        #expect(!bench.has("Weighing the swap against the pin."))
        await bench.click(try #require(bench.control(containing: "Thought for 6.2s")))
        #expect(box.on)
        await bench.waitForLabel("Weighing the swap against the pin.")
        bench.close()
    }

    @Test
    func theOwnersBindingMakesLiveToolPillsExpandable() async throws {
        let box = Box()
        let bench = await mount(StreamHost(calls: [Self.live("grep", input: #"{"pattern":"TODO"}"#, argsDone: true)],
                                           toolsExpandable: true, box: box))
        defer { bench.close() }
        await bench.click(try #require(bench.control(containing: "Processing grep result")))
        #expect(box.on)
        await bench.waitForLabel("INPUT")
    }

    @Test
    func theInlineExpiringTagIsUnwrappedWhileStreamingOnlyWhenTheConversationUsesIt() async {
        let box = Box()
        let text = "Kept line.\n<expires after=\"2\">Shown for now.</expires>\nTail."
        var bench = await mount(StreamHost(text: text, expiring: PsmithInlineExpiringTag(defaultAfter: 2, hiddenByDefault: false), box: box))
        #expect(bench.has(containing: "Shown for now."))
        #expect(!bench.has(containing: "<expires"))
        bench.close()
        bench = await mount(StreamHost(text: text, box: box))
        #expect(bench.has(containing: "<expires"), "without the rule the tag is ordinary text")
        bench.close()
    }

    // MARK: ContextRow and FlowHStack

    private static func context(title: String?, active: Date? = nil, messages: Int = 6, tokens: Int64 = 1_240, cost: Double = 0.0123) -> PsmithContext {
        SnapshotFixtures.context(id: "ctx-row", title: title, createdAt: SnapshotFixtures.referenceDate,
                                 activationTime: active, messageCount: messages, lastMessageTotalTokens: tokens, cumulativeCostUsd: cost)
    }

    // No snapshot: the row is drawn on Liquid Glass, which an offscreen
    // window renders as a white or near-black plate.
    @Test
    func aContextRowShowsItsFactsAndAClickActivatesIt() async throws {
        let box = Box()
        let ctx = Self.context(title: "After first compaction", active: SnapshotFixtures.referenceDate.addingTimeInterval(86_400 * 2))
        var bench = await mount(ContextRow(context: ctx, number: 2, parentLabel: "From 1. Initial discussion", isActive: false) { box.count += 1 })
        let row = try #require(bench.control(containing: "2. After first compaction"))
        let name = MacE2E.name(row)
        #expect(name.contains("From 1. Initial discussion"))
        #expect(name.contains("6 msgs"))
        #expect(name.contains("1,240 tok"))
        #expect(name.contains("$0.0123"))
        #expect(name.contains("Created"))
        #expect(name.contains("Updated"))
        #expect(!name.contains("Active"))
        await bench.click(row)
        #expect(box.count == 1)
        bench.close()

        // The active row, untitled, with one message and nothing spent.
        bench = await mount(ContextRow(context: Self.context(title: nil, messages: 1, tokens: 0, cost: 0), number: 1, parentLabel: nil, isActive: true) {})
        let active = MacE2E.name(try #require(bench.control(containing: "1. Untitled")))
        #expect(active.contains("Active"))
        #expect(active.contains("1 msg"))
        #expect(!active.contains("1 msgs"))
        #expect(!active.contains("tok"), "no token chip before the first reply")
        #expect(!active.contains("$"), "no cost chip at zero")
        #expect(!active.contains("Updated"))
        bench.close()
    }

    @Test
    func aFlowStackWrapsWhenTheNextItemWouldNotFit() async throws {
        let chips = FlowHStack(spacing: 6, lineSpacing: 4) {
            ForEach(["one", "two", "three", "four"], id: \.self) { name in
                Color.gray.frame(width: 100, height: 20).accessibilityElement().accessibilityLabel(name)
            }
        }
        // 250 wide: two 100pt chips and a gap fit; a third does not.
        var bench = await BenchWorld().mount(chips.frame(width: 250, alignment: .topLeading).frame(maxWidth: .infinity, alignment: .topLeading), size: CGSize(width: 400, height: 200))
        let one = try #require(frame(bench, "one")), two = try #require(frame(bench, "two"))
        let three = try #require(frame(bench, "three")), four = try #require(frame(bench, "four"))
        #expect(one.minY == two.minY)
        #expect(two.minX == one.maxX + 6)
        #expect(three.minX == one.minX, "the third chip starts a new row at the leading edge")
        #expect(three.minY == one.maxY + 4)
        #expect(four.minY == three.minY)
        bench.close()

        // Wide enough for all four: one row.
        bench = await BenchWorld().mount(chips.frame(width: 430, alignment: .topLeading), size: CGSize(width: 460, height: 200))
        let ys = Set(try ["one", "two", "three", "four"].map { try #require(frame(bench, $0)).minY })
        #expect(ys.count == 1)
        bench.close()

        // Narrower than one chip: each takes a row of its own.
        bench = await BenchWorld().mount(chips.frame(width: 60, alignment: .topLeading).frame(maxWidth: .infinity, alignment: .topLeading), size: CGSize(width: 400, height: 200))
        let rows = try ["one", "two", "three", "four"].map { try #require(frame(bench, $0)).minY }
        #expect(rows == rows.sorted() && Set(rows).count == 4)
        bench.close()
    }

    // MARK: ConversationRow

    @Test
    func aConversationRowSaysWhatItsConversationIsDoing() async {
        let plain = SnapshotFixtures.conversation(title: "Trip to Lisbon")
        var bench = await mount(ConversationRow(conversation: plain, profileChainName: "Travel Planner (Base)"))
        #expect(bench.has("Trip to Lisbon"))
        #expect(bench.has("Travel Planner (Base)"))
        #expect(!bench.has("Pinned"))
        bench.close()

        let pinned = PsmithConversation(id: "c", profileID: "p", title: "", activeContextID: "x", ownerUserID: "u",
                                        createdAt: SnapshotFixtures.referenceDate, updatedAt: SnapshotFixtures.referenceDate,
                                        pinnedAt: SnapshotFixtures.referenceDate)
        bench = await mount(ConversationRow(conversation: pinned, isGenerating: true, isUnseen: true))
        #expect(bench.has("Untitled"), "an empty title reads as Untitled")
        #expect(bench.has("Pinned"))
        #expect(bench.has("Generating"))
        #expect(bench.has("Generating…"), "with no profile line the caption says so")
        #expect(!bench.has("New message"), "the spinner already has the eye")
        bench.close()

        bench = await mount(ConversationRow(conversation: plain, profileChainName: "", isUnseen: true))
        #expect(bench.has("New message"))
        #expect(!bench.has("Generating…"))
        bench.close()

        bench = await mount(VStack(alignment: .leading, spacing: 10) {
            ConversationRow(conversation: plain, profileChainName: "Travel Planner (Base)")
            ConversationRow(conversation: pinned, isUnseen: true)
            ConversationRow(conversation: plain, profileChainName: "Travel Planner", isGenerating: true)
        }, size: CGSize(width: 300, height: 160))
        bench.snapshot("conversation-rows")
        bench.close()
    }

    @Test
    func theProfileChainNameWalksParentsAndStopsOnACycle() {
        let base = SnapshotFixtures.profile(id: "base", name: "Base")
        let mid = SnapshotFixtures.profile(id: "mid", name: "Tutor", parent: base)
        let leaf = SnapshotFixtures.profile(id: "leaf", name: "Pirate Tutor", parent: mid)
        func conv(_ profile: String) -> PsmithConversation { SnapshotFixtures.conversation(profileID: profile) }
        #expect(profileChainName(for: conv("leaf"), profiles: [base, mid, leaf]) == "Pirate Tutor (Tutor, Base)")
        #expect(profileChainName(for: conv("base"), profiles: [base, mid, leaf]) == "Base")
        #expect(profileChainName(for: conv("gone"), profiles: [base, mid, leaf]) == nil)
        // A parent that was deleted ends the chain where it is.
        #expect(profileChainName(for: conv("leaf"), profiles: [mid, leaf]) == "Pirate Tutor (Tutor)")
        // Two profiles naming each other don't loop forever.
        let a = SnapshotFixtures.profile(id: "a", name: "A", parent: SnapshotFixtures.profile(id: "b"))
        let b = SnapshotFixtures.profile(id: "b", name: "B", parent: a)
        #expect(profileChainName(for: conv("a"), profiles: [a, b]) == "A (B)")
    }

    // MARK: PendingUserRow

    @Test
    func aPendingMessageSitsOnTheRightCappedToThePaneAndCarriesItsBadge() async throws {
        let long = "A queued message long enough to wrap: " + String(repeating: "the eager stack makes every offset exact. ", count: 6)
        let rows = VStack(spacing: 12) {
            PendingUserRow(text: "On its way.")
            PendingUserRow(text: long, badge: "Queued", style: .themed)
        }
        .environment(\.chatPaneWidth, 400)
        let bench = await BenchWorld().mount(rows.frame(width: 400).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading), size: CGSize(width: 520, height: 300))
        defer { bench.close() }
        #expect(bench.has("USER"), "the classic style keeps the role label")
        #expect(bench.all("USER", text: true).count == 1, "the themed style has none")
        #expect(bench.has("Queued"))
        let text = try #require(bench.elements().first { MacE2E.name($0).hasPrefix("A queued message") }.flatMap(bench.frame))
        #expect(text.width <= 400 * 0.85, "the bubble takes at most 85% of the pane")
        #expect(text.maxX <= 400)
        #expect(text.minX >= 400 * 0.15 - 1, "and hugs the trailing edge")
        bench.snapshot("pending-rows")
    }

    @Test
    func withNoPaneWidthAPendingMessageUsesTheDefaultCap() async throws {
        let long = String(repeating: "No pane width was measured yet. ", count: 40)
        let bench = await BenchWorld().mount(PendingUserRow(text: long), size: CGSize(width: 1000, height: 300))
        defer { bench.close() }
        let text = try #require(bench.elements().first { MacE2E.name($0).hasPrefix("No pane width") }.flatMap(bench.frame))
        #expect(text.width <= 720)
        #expect(text.width > 600)
    }

    // MARK: LoadMoreFooter

    private struct FooterHost: View {
        @Bindable var box: Box
        var body: some View {
            VStack {
                Text("rows")
                LoadMoreFooter(token: box.token) { box.count += 1 }
            }
        }
    }

    @Test
    func theLoadMoreFooterFiresOncePerPageTokenAndLeavesWithTheLastPage() async {
        let box = Box()
        let bench = await mount(FooterHost(box: box))
        defer { bench.close() }
        #expect(!bench.has("Loading more"))
        #expect(box.count == 0, "no further page, nothing to fetch")

        box.token = "page-2"
        await bench.waitFor("the first page never asked for the next") { box.count == 1 }
        #expect(bench.has("Loading more"))
        await bench.pump(0.3)
        #expect(box.count == 1, "one fetch per token")

        box.token = "page-3"
        await bench.waitFor("a new token never re-armed the footer") { box.count == 2 }

        box.token = nil
        await bench.waitForNoLabel("Loading more")
        #expect(box.count == 2)
    }

    // MARK: Markdown budget

    @Test
    func aHeadPreviewCutsOnALineAndClosesAFenceItLeftOpen() {
        #expect(MarkdownBudget.head("short", limit: 10) == nil, "within the budget there is nothing to cut")
        let lines = (1...10).map { "line number \($0)" }.joined(separator: "\n")
        let head = MarkdownBudget.head(lines, limit: 40)
        #expect(head == "line number 1\nline number 2", "whole lines only, under the limit")

        let fenced = "intro\n```swift\nlet a = 1\nlet b = 2\nlet c = 3\n```\nafter"
        #expect(MarkdownBudget.head(fenced, limit: 30) == "intro\n```swift\nlet a = 1\n```", "a cut inside a fence closes it")
        let tilde = "~~~\ncode one\ncode two\ncode three\n~~~"
        #expect(MarkdownBudget.head(tilde, limit: 14) == "~~~\ncode one\n~~~")

        // One line longer than the budget is cut mid-line.
        #expect(MarkdownBudget.head(String(repeating: "x", count: 100), limit: 25) == String(repeating: "x", count: 25))
    }

    @Test
    func chunksJoinBackToTheSourceAndCloseOnlyAtSafeBoundaries() {
        #expect(MarkdownBudget.chunks("") == [""])
        #expect(MarkdownBudget.chunks("one paragraph") == ["one paragraph"])

        let para = String(repeating: "word ", count: 30).trimmingCharacters(in: .whitespaces)
        let doc = (1...6).map { "Paragraph \($0). \(para)" }.joined(separator: "\n\n")
        let parts = MarkdownBudget.chunks(doc, target: 200)
        #expect(parts.joined() == doc)
        #expect(parts.count > 1)
        #expect(parts.dropLast().allSatisfy { $0.hasSuffix("\n\n") }, "a chunk closes on a blank line")
        #expect(parts.allSatisfy { $0.count < 400 })

        // Appending never moves a boundary already decided.
        let longer = MarkdownBudget.chunks(doc + "\n\nA new tail paragraph.", target: 200)
        #expect(Array(longer.prefix(parts.count - 1)) == Array(parts.dropLast()))

        // A fence is never split, however long.
        let code = "```\n" + (1...40).map { "let line\($0) = \($0)" }.joined(separator: "\n") + "\n```"
        let fenced = MarkdownBudget.chunks("Intro paragraph.\n\n\(code)\n\nOutro paragraph.", target: 100)
        #expect(fenced.joined().contains(code))
        #expect(fenced.contains { $0.contains(code) }, "the whole fence sits in one chunk")

        // A blank line before an indented continuation is not a boundary.
        let list = "- item one " + para + "\n\n  continuation of item one " + para + "\n\nNext paragraph."
        let listParts = MarkdownBudget.chunks(list, target: 100)
        #expect(listParts.joined() == list)
        #expect(!listParts.dropFirst().contains { $0.hasPrefix("  continuation") }, "a continuation stays with its item")

        // A run with no blank lines falls back to a column-0 line at twice the target.
        let tight = (1...40).map { "- tight item \($0) of a long list" }.joined(separator: "\n")
        let tightParts = MarkdownBudget.chunks(tight, target: 100)
        #expect(tightParts.joined() == tight)
        #expect(tightParts.count > 1)
        #expect(tightParts.dropLast().allSatisfy { $0.count >= 200 })

        // Table rows never open a chunk: a body row without its header is prose.
        let table = "| a | b |\n|---|---|\n" + (1...60).map { "| row \($0) | value \($0) |" }.joined(separator: "\n")
        #expect(MarkdownBudget.chunks(table, target: 100) == [table])

        // Indented lines with no blank between them close only at four times the target.
        let indented = (1...60).map { "    indented line \($0)" }.joined(separator: "\n")
        let indentedParts = MarkdownBudget.chunks(indented, target: 100)
        #expect(indentedParts.joined() == indented)
        #expect(indentedParts.count > 1)
        #expect(indentedParts.dropLast().allSatisfy { $0.count >= 400 })

        // One enormous line is cut into target-sized pieces.
        let monster = "Lead-in.\n" + String(repeating: "m", count: 950) + "\nTail."
        let monsterParts = MarkdownBudget.chunks(monster, target: 200)
        #expect(monsterParts.joined() == monster)
        #expect(monsterParts.first == "Lead-in.\n")
        #expect(monsterParts.dropFirst().dropLast().allSatisfy { $0.count == 200 })

        // Trailing blank lines after the last block don't open an empty chunk.
        let trailing = para + "\n\n" + para + "\n\n\n"
        #expect(MarkdownBudget.chunks(trailing, target: 100).joined() == trailing)
    }

    @Test
    func aBodyPastItsBudgetShowsAPreviewAndHandsTheWholeTextToTheHost() async throws {
        let body = (1...30).map { "Paragraph \($0) of the long reply, with enough words to take a line." }.joined(separator: "\n\n")
        let box = Box()
        let view = BoundedMarkdownText(body, cacheKey: "shared-row-bounded", documentTitle: "Reply to the review", limit: 300)
            .environment(\.openFullText) { title, text in box.strings = [title, text] }
        let bench = await mount(view, size: CGSize(width: 520, height: 420))
        defer { bench.close() }
        #expect(bench.has(containing: "Paragraph 1 of the long reply"))
        #expect(!bench.has(containing: "Paragraph 30 of the long reply"), "the tail is behind the button")
        let size = ByteCountFormatter.string(fromByteCount: Int64(body.utf8.count), countStyle: .file)
        bench.snapshot("bounded-preview")
        // A bordered button tracks the mouse in AppKit's own loop; pressed
        // through accessibility instead.
        await bench.press("Show full text (\(size))")
        #expect(box.strings == ["Reply to the review", body])
    }

    @Test
    func aBodyWithinItsBudgetRendersWholeWithNoButton() async {
        let body = "## Heading\n\nA short reply, **nothing** to cut.\n\n#### Small heading\n\n##### Smaller\n\n###### Smallest"
        let bench = await mount(BoundedMarkdownText(body, cacheKey: "shared-row-whole"))
        defer { bench.close() }
        #expect(bench.has(containing: "A short reply"))
        #expect(bench.has(containing: "Smallest"))
        #expect(bench.control(containing: "Show full text") == nil)
    }

    @Test
    func theDocumentReaderShowsEveryChunk() async {
        let body = (1...12).map { "Paragraph \($0). " + String(repeating: "Layout cost is linear in the document. ", count: 12) }.joined(separator: "\n\n")
        #expect(MarkdownBudget.chunks(body).count > 1)
        var bench = await BenchWorld().mount(MarkdownDocumentView(body, cacheKey: "shared-row-doc", title: "Full text"), size: CGSize(width: 640, height: 2_600))
        #expect(bench.has(containing: "Paragraph 1."))
        #expect(bench.has(containing: "Paragraph 12."))
        bench.close()
        bench = await BenchWorld().mount(MarkdownDocumentView("Uncached and short."), size: CGSize(width: 640, height: 700))
        #expect(bench.has(containing: "Uncached and short."))
        bench.close()
    }

    @Test
    func aLongStreamRendersWholeThroughStackedChunks() async {
        let body = (1...14).map { "Paragraph \($0). " + String(repeating: "Only the growing tail re-parses. ", count: 12) }.joined(separator: "\n\n")
        #expect(MarkdownBudget.chunks(body).count > 1)
        let bench = await BenchWorld().mount(ScrollView { ChunkedMarkdownText(body, cacheKey: "shared-row-chunked").padding(16) },
                                             size: CGSize(width: 640, height: 2_400))
        defer { bench.close() }
        #expect(bench.has(containing: "Paragraph 1."))
        #expect(bench.has(containing: "Paragraph 14."))
    }

    // MARK: Markdown cache

    @Test
    func theMarkdownCacheKeepsAParseUntilItIsInvalidatedOrCleared() async {
        let cache = MarkdownCache.shared
        cache.clear()
        let first = cache.parsed(forKey: "k1", source: "one **bold** line")
        // The key wins over the source until someone invalidates it.
        #expect(cache.parsed(forKey: "k1", source: "different text") == first)
        cache.invalidate("k1")
        let second = cache.parsed(forKey: "k1", source: "different text")
        #expect(second != first)
        #expect(second == MarkdownContent("different text"))
        cache.clear()
        #expect(cache.parsed(forKey: "k1", source: "one **bold** line") == first)

        // Prewarm parses off the main thread and fills only what is missing.
        cache.clear()
        _ = cache.parsed(forKey: "warm-held", source: "held")
        cache.prewarm([(key: "warm-held", source: "ignored: already cached"), (key: "warm-new", source: "line one\nline two")])
        let end = Date().addingTimeInterval(3)
        var warmed = MarkdownContent("")
        let expected = MarkdownContent(MarkdownText.hardenLineBreaks("line one\nline two"))
        while Date() < end {
            try? await Task.sleep(for: .milliseconds(40))
            // A miss here would parse this sentinel instead of the prewarmed source.
            cache.invalidate("probe")
            warmed = cache.parsed(forKey: "warm-new", source: "line one\nline two")
            if warmed == expected { break }
        }
        #expect(warmed == expected)
        #expect(cache.parsed(forKey: "warm-held", source: "x") == MarkdownContent("held"))
        cache.prewarm([(key: "warm-held", source: "nothing missing, nothing to do")])
        cache.clear()
    }

    @Test
    func hardLineBreaksAreAddedOutsideFencesOnly() {
        #expect(MarkdownText.hardenLineBreaks("a\nb") == "a  \nb")
        #expect(MarkdownText.hardenLineBreaks("a\n\nb") == "a\n\nb", "a blank line is already a paragraph break")
        #expect(MarkdownText.hardenLineBreaks("a  \nb") == "a  \nb", "already hard")
        #expect(MarkdownText.hardenLineBreaks("```\nx\ny\n```\nz") == "```\nx\ny\n```  \nz", "code lines keep their endings")
        #expect(MarkdownText.hardenLineBreaks("a\n") == "a\n")
    }
}
