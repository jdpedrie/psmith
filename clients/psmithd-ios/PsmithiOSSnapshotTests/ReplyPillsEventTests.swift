import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The pills above a reply, settled and streaming: each opens its detail
/// under itself and closes again, and the detail says what the tool got
/// and gave back.
@MainActor
final class ReplyPillsEventTests: FakeServerCase {
    private func model(streamRunID: String? = nil, streamingText: String = "", thinking: String = "",
                       thinkingFrom: Date? = nil, thinkingTo: Date? = nil, calls: [LiveToolCall] = []) -> ConversationViewModel {
        SnapshotStubs.makeConversationViewModel(conversation: PagesBoard.conversation, client: app.client,
                                                messages: [], contexts: PagesBoard.contexts,
                                                availableModels: PagesBoard.models, providerLabels: PagesBoard.labels,
                                                providerTypes: PagesBoard.types, streamRunID: streamRunID,
                                                streamingText: streamingText, streamingThinking: thinking,
                                                streamingThinkingStartedAt: thinkingFrom,
                                                streamingThinkingFinishedAt: thinkingTo, streamingToolCalls: calls)
    }

    private func reply() -> PsmithMessage {
        PsmithMessage(
            id: "m2", contextID: "ctx-c-scroll", parentID: "m1", role: .assistant, content: "Done.",
            thinkingRenderedText: "Weighing the two sources.", thinkingDurationMs: 3400,
            toolCalls: [
                PsmithToolCall(id: "t1", name: "web_search", input: Data(#"{"q":"tides"}"#.utf8),
                               output: Data(#"{"hits":3}"#.utf8), elapsedMs: 1200),
                PsmithToolCall(id: "t2", name: "fetch_page", input: Data("plain words".utf8),
                               error: "timed out after 10s"),
            ])
    }

    private func show<V: View>(_ v: V) {
        mount(ScrollView { v.padding(16) }, app: app, convos: convos)
    }

    func testTheThinkingPillOpensWhatTheModelThought() async throws {
        let vm = model()
        show(ReplyPills(message: reply(), model: vm))
        await waitForElement("Thought for 3.4s")
        XCTAssertFalse(screenText().contains("weighing the two sources"))
        await press("Thought for 3.4s")
        XCTAssertTrue(vm.expandedThinkingMessageIDs.contains("m2"))
        await waitForText("Weighing the two sources")  // read off the screen: the block is not an accessibility element
        await press("Thought for 3.4s")
        XCTAssertFalse(vm.expandedThinkingMessageIDs.contains("m2"))
    }

    func testAToolPillShowsItsInputAndOutputOrItsError() async throws {
        let vm = model()
        show(ReplyPills(message: reply(), model: vm))
        await press("Used web_search (1.2s)")
        XCTAssertEqual(vm.expandedToolCallKeys, ["m2:0"])
        await waitForLabel(#"{ "q": "tides" }"#)
        await waitForLabel(#"{ "hits": 3 }"#)

        await press("fetch_page failed")
        XCTAssertEqual(vm.expandedToolCallKeys, ["m2:0", "m2:1"])
        await waitForLabel("timed out after 10s")
        await waitForLabel("plain words")

        await press("Used web_search (1.2s)")
        XCTAssertEqual(vm.expandedToolCallKeys, ["m2:1"])
    }

    func testLivePillsOpenWhileTheReplyStreams() async throws {
        let started = Date().addingTimeInterval(-4)
        var call = LiveToolCall(id: "lt1", name: "web_search", startedAt: started)
        call.argsCompletedAt = started.addingTimeInterval(0.5)
        call.resultArrivedAt = started.addingTimeInterval(1.5)
        call.input = #"{"q":"tides"}"#
        call.output = Data(#"{"hits":3}"#.utf8)
        let vm = model(streamRunID: "run-1", streamingText: "Partly there", thinking: "Checking the tide table.",
                       thinkingFrom: started, thinkingTo: started.addingTimeInterval(2), calls: [call])
        show(StreamingReply(model: vm))
        await waitForLabel("Partly there")
        await waitForElement("Thought for 2.0s")

        await press("Thought for 2.0s")
        XCTAssertTrue(vm.streamingThinkingExpanded)
        await waitForText("Checking the tide table")

        await press(containing: "Used web_search")
        XCTAssertTrue(vm.expandedLiveToolCallIDs.contains("lt1"))
        await waitForLabel(#"{ "hits": 3 }"#)
        await press(containing: "Used web_search")
        XCTAssertFalse(vm.expandedLiveToolCallIDs.contains("lt1"))
    }

    func testAToolStillRunningOrWaitingSaysSo() async throws {
        var call = LiveToolCall(id: "lt1", name: "github", startedAt: Date())
        call.argsCompletedAt = Date()
        let vm = model(streamRunID: "run-1", calls: [call])
        show(StreamingReply(model: vm, waitingOnInput: true))
        await waitForElement("Waiting on github")

        show(StreamingReply(model: vm))
        await waitFor("the running pill never showed") { self.labels().contains { $0.hasPrefix("Processing github (") } }
        await press(containing: "Processing github")
        await waitForLabel("(streaming)")
    }

    func testPrettyPrintingKeepsShortObjectsOnOneLine() {
        XCTAssertEqual(ToolCallDetail.pretty(Data()), "(empty)")
        XCTAssertEqual(ToolCallDetail.pretty(Data("not json".utf8)), "not json")
        XCTAssertEqual(ToolCallDetail.pretty(Data([0xFF, 0xFE])), "(2 bytes)")
        XCTAssertEqual(ToolCallDetail.pretty(Data(#"{"b":1,"a":"x"}"#.utf8)), #"{ "a": "x", "b": 1 }"#)
        XCTAssertEqual(ToolCallDetail.pretty(Data(#"{"list":[1,2]}"#.utf8)), "{\n  \"list\": [\n    1,\n    2\n  ]\n}")
        XCTAssertEqual(PillText.done("x", seconds: 0, failed: false), "Used x")
        XCTAssertEqual(PillText.done("x", seconds: nil, failed: true), "x failed")
        XCTAssertEqual(PillText.seconds(-1), "0.0s")
    }
}
