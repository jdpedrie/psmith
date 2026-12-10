import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// The hub's chunk state machine, fed chunk by chunk. The fake provider
/// only ever streams text, so tool calls, thinking, elicitations and
/// resets are driven here directly on a seeded stream.
@Suite("StreamHub chunks", .serialized)
@MainActor
struct StreamHubChunkTests {

    @MainActor
    struct Rig {
        let hub: StreamHub
        let defaults: UserDefaults
        let suite: String
        func cleanup() { defaults.removePersistentDomain(forName: suite) }
        var stream: StreamHub.ActiveStream? { hub.streams["c1"] }
        func apply(_ type: PsmithChunkType, _ json: String, seq: Int64, runID: String = "run-1", conversationID: String = "c1") {
            hub.applyChunk(PsmithChunk(sequence: seq, type: type, payload: Data(json.utf8)), runID: runID, conversationID: conversationID)
        }
        /// Text and thinking are batched for 100ms before they show.
        /// Waits for `text` to arrive, or just past the batch window
        /// when the point is that nothing should.
        func flush(expecting text: String? = nil) async {
            if let text {
                await waitUntil { stream?.streamingText == text }
            } else {
                try? await Task.sleep(nanoseconds: 400_000_000)
            }
        }
    }

    func rig(dispatcher: Bool = false) -> Rig {
        let suite = "psmith.test.hubchunks.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let client = PsmithClient(
            host: URL(string: "http://127.0.0.1:1")!, tokenStore: InMemoryTokenStore(), authState: AuthState())
        let hub = StreamHub(subscriber: client.streams, defaults: defaults)
        hub.seedForPreview(.init(runID: "run-1", conversationID: "c1", contextID: "ctx", purpose: .assistantResponse))
        return Rig(hub: hub, defaults: defaults, suite: suite)
    }

    @Test("text deltas are batched, then appear in order with the highest sequence")
    func textBatching() async {
        let r = rig()
        defer { r.cleanup() }
        r.apply(.textDelta, #"{"text":"Hel"}"#, seq: 1)
        r.apply(.textDelta, #"{"text":"lo"}"#, seq: 2)
        #expect(r.stream?.streamingText == "")
        await r.flush(expecting: "Hello")
        #expect(r.stream?.streamingText == "Hello")
        #expect(r.stream?.lastSequence == 2)
        #expect(r.hub.activeStream(conversationID: "c1")?.streamingText == "Hello")
        #expect(r.hub.activeConversationIDs == ["c1"])
    }

    @Test("thinking starts its clock on the first delta and stops it when text begins")
    func thinkingClock() async {
        let r = rig()
        defer { r.cleanup() }
        #expect(r.stream?.streamingThinkingStartedAt == nil)
        r.apply(.thinkingDelta, #"{"text":"hmm "}"#, seq: 1)
        let started = r.stream?.streamingThinkingStartedAt
        #expect(started != nil)
        r.apply(.thinkingDelta, #"{"text":"right"}"#, seq: 2)
        #expect(r.stream?.streamingThinkingStartedAt == started)
        #expect(r.stream?.streamingThinkingFinishedAt == nil)

        r.apply(.textDelta, #"{"text":"Answer"}"#, seq: 3)
        // The switch to text flushes the thinking so far and closes its clock.
        #expect(r.stream?.streamingThinking == "hmm right")
        let finished = r.stream?.streamingThinkingFinishedAt
        #expect(finished != nil)
        r.apply(.textDelta, #"{"text":"."}"#, seq: 4)
        #expect(r.stream?.streamingThinkingFinishedAt == finished)
        await r.flush(expecting: "Answer.")
        #expect(r.stream?.streamingText == "Answer.")
        #expect(r.stream?.lastSequence == 4)
    }

    @Test("a tool call gathers its arguments, completes, and takes its result")
    func toolCallLifecycle() async {
        let r = rig()
        defer { r.cleanup() }
        r.apply(.textDelta, #"{"text":"Let me check. "}"#, seq: 1)
        r.apply(.toolUseStart, #"{"id":"tu-1","name":"search"}"#, seq: 2)
        // A non-delta chunk flushes buffered text first, so order holds.
        #expect(r.stream?.streamingText == "Let me check. ")
        #expect(r.stream?.streamingToolCalls.map(\.name) == ["search"])
        #expect(r.stream?.streamingToolCalls.first?.argsCompletedAt == nil)

        r.apply(.toolUseDelta, #"{"partial_json":"{\"q\":"}"#, seq: 3)
        r.apply(.toolUseDelta, #"{"partial_json":"\"cats\"}"}"#, seq: 4)
        #expect(r.stream?.streamingToolCalls.first?.input == #"{"q":"cats"}"#)

        r.apply(.toolUseEnd, "{}", seq: 5)
        #expect(r.stream?.streamingToolCalls.first?.argsCompletedAt != nil)
        #expect(r.stream?.streamingToolCalls.first?.resultArrivedAt == nil)

        r.apply(.toolResult, #"{"tool_use_id":"tu-1","output":{"hits":3},"elapsed_ms":42}"#, seq: 6)
        let call = r.stream?.streamingToolCalls.first
        #expect(call?.resultArrivedAt != nil)
        #expect(call?.elapsedMs == 42)
        #expect(call?.error == nil)
        #expect(String(decoding: call?.output ?? Data(), as: UTF8.self) == #"{"hits":3}"#)
        #expect(r.stream?.lastSequence == 6)
    }

    @Test("a result with no end chunk also completes the arguments; an error result carries its text")
    func toolResultWithoutEnd() {
        let r = rig()
        defer { r.cleanup() }
        r.apply(.toolUseStart, #"{"id":"tu-1","name":"fetch"}"#, seq: 1)
        r.apply(.toolResult, #"{"tool_use_id":"tu-1","error":"timed out","elapsed_ms":9000}"#, seq: 2)
        let call = r.stream?.streamingToolCalls.first
        #expect(call?.error == "timed out")
        #expect(call?.argsCompletedAt != nil)
        #expect(call?.argsCompletedAt == call?.resultArrivedAt)
    }

    @Test("a second result for a call that already has one replaces it, found by id")
    func repeatResultFoundByID() {
        let r = rig()
        defer { r.cleanup() }
        r.apply(.toolUseStart, #"{"id":"a","name":"one"}"#, seq: 1)
        r.apply(.toolUseEnd, "{}", seq: 2)
        r.apply(.toolResult, #"{"tool_use_id":"a","output":"first"}"#, seq: 3)
        r.apply(.toolUseStart, #"{"id":"b","name":"two"}"#, seq: 4)
        r.apply(.toolUseEnd, "{}", seq: 5)
        r.apply(.toolResult, #"{"tool_use_id":"b","output":"second"}"#, seq: 6)
        r.apply(.toolResult, #"{"tool_use_id":"a","output":"again"}"#, seq: 7)
        let calls = r.stream?.streamingToolCalls ?? []
        #expect(calls.map { String(decoding: $0.output ?? Data(), as: UTF8.self) } == [#""again""#, #""second""#])
    }

    @Test("scalar payloads decode instead of crashing: a string result, a numeric input, a string schema")
    func scalarPayloads() {
        func chunk(_ type: PsmithChunkType, _ json: String) -> PsmithChunk {
            PsmithChunk(sequence: 1, type: type, payload: Data(json.utf8))
        }
        let result = chunk(.toolResult, #"{"tool_use_id":"t","output":"plain text"}"#).toolResultInfo
        #expect(String(decoding: result?.output ?? Data(), as: UTF8.self) == #""plain text""#)
        let number = chunk(.toolResult, #"{"tool_use_id":"t","output":42}"#).toolResultInfo
        #expect(String(decoding: number?.output ?? Data(), as: UTF8.self) == "42")
        let flag = chunk(.toolResult, #"{"tool_use_id":"t","output":true}"#).toolResultInfo
        #expect(String(decoding: flag?.output ?? Data(), as: UTF8.self) == "true")
        let null = chunk(.toolResult, #"{"tool_use_id":"t","output":null,"error":""}"#).toolResultInfo
        #expect(null?.output == Data())
        #expect(null?.error == nil)

        let input = chunk(.deviceToolUse, #"{"call_id":"c","tool_name":"n","input":7}"#).deviceToolUseInfo
        #expect(String(decoding: input?.inputJSON ?? Data(), as: UTF8.self) == "7")
        let schema = chunk(.elicit, #"{"elicitation_id":"e","requested_schema":"string"}"#).elicitInfo
        #expect(String(decoding: schema?.schemaJSON ?? Data(), as: UTF8.self) == #""string""#)
        #expect(schema?.message == "")
        #expect(schema?.source == nil)
    }

    @Test("malformed tool chunks and stray deltas change nothing but the sequence")
    func malformedToolChunks() {
        let r = rig()
        defer { r.cleanup() }
        r.apply(.toolUseStart, #"{"name":"no id"}"#, seq: 1)
        r.apply(.toolUseDelta, #"{"partial_json":"orphan"}"#, seq: 2)
        r.apply(.toolUseEnd, "{}", seq: 3)
        r.apply(.toolResult, #"{"output":1}"#, seq: 4)
        r.apply(.toolResult, #"{"tool_use_id":"nobody","output":1}"#, seq: 5)
        r.apply(.textDelta, "", seq: 6)
        #expect(r.stream?.streamingToolCalls.isEmpty == true)
        #expect(r.stream?.lastSequence == 5)
    }

    @Test("a content reset clears the text so far and keeps the tool calls")
    func contentReset() async {
        let r = rig()
        defer { r.cleanup() }
        r.apply(.textDelta, #"{"text":"draft"}"#, seq: 1)
        r.apply(.toolUseStart, #"{"id":"tu","name":"t"}"#, seq: 2)
        r.apply(.contentReset, "{}", seq: 3)
        #expect(r.stream?.streamingText == "")
        #expect(r.stream?.streamingToolCalls.count == 1)
        r.apply(.textDelta, #"{"text":"final"}"#, seq: 4)
        await r.flush(expecting: "final")
        #expect(r.stream?.streamingText == "final")
    }

    @Test("an elicit chunk queues a prompt, and answering it removes only that one")
    func elicitations() {
        let r = rig()
        defer { r.cleanup() }
        r.apply(.elicit, #"{"elicitation_id":"e1","message":"API key?","requested_schema":{"type":"object"},"source":"weather","tool":"lookup"}"#, seq: 1)
        r.apply(.elicit, #"{"elicitation_id":"e2","message":"Confirm?"}"#, seq: 2)
        r.apply(.elicit, #"{"message":"no id"}"#, seq: 3)
        let pending = r.stream?.pendingElicitations ?? []
        #expect(pending.map(\.id) == ["e1", "e2"])
        #expect(pending.first?.message == "API key?")
        #expect(pending.first?.source == "weather")
        #expect(pending.first?.tool == "lookup")
        #expect(pending.first?.title == "weather needs input")
        #expect(pending.last?.title == "Psmith needs input")
        #expect(String(decoding: pending.first?.schemaJSON ?? Data(), as: UTF8.self) == #"{"type":"object"}"#)

        r.hub.clearPendingElicitation(conversationID: "c1", elicitationID: "e1")
        #expect(r.stream?.pendingElicitations.map(\.id) == ["e2"])
        r.hub.clearPendingElicitation(conversationID: "c1", elicitationID: "unknown")
        r.hub.clearPendingElicitation(conversationID: "other", elicitationID: "e2")
        #expect(r.stream?.pendingElicitations.map(\.id) == ["e2"])
    }

    @Test("a device-tool chunk goes to the dispatcher, which runs the handler and answers the server")
    func deviceToolChunk() async throws {
        let recorder = RecordingHTTPServer()
        try recorder.start()
        recorder.script(pathPrefix: "/conversations/", .init(status: "204 No Content"))
        let client = PsmithClient(
            host: recorder.baseURL, tokenStore: InMemoryTokenStore(initial: "tok"), authState: AuthState())
        let registry = DeviceToolRegistry()
        registry.register(name: "ping") { _ in Data(#"{"pong":true}"#.utf8) }

        let r = rig()
        defer { r.cleanup() }
        // No dispatcher wired: the chunk is dropped without a crash.
        r.apply(.deviceToolUse, #"{"call_id":"k0","tool_name":"ping","input":{}}"#, seq: 1)
        r.hub.deviceToolDispatcher = DeviceToolDispatcher(client: client, registry: registry)
        r.apply(.deviceToolUse, #"{"call_id":"k1","tool_name":"ping","input":{}}"#, seq: 2)

        let reqs = await recorder.waitForRequest(pathContaining: "/respond")
        #expect(reqs.map(\.path) == ["/conversations/c1/device-tools/k1/respond"])
        #expect(r.stream?.lastSequence == 2)
    }

    @Test("chunks for another run or an unknown conversation are ignored")
    func staleChunksIgnored() async {
        let r = rig()
        defer { r.cleanup() }
        r.apply(.textDelta, #"{"text":"old run"}"#, seq: 9, runID: "run-0")
        r.apply(.toolUseStart, #"{"id":"x","name":"y"}"#, seq: 10, runID: "run-0")
        r.apply(.textDelta, #"{"text":"nobody"}"#, seq: 11, conversationID: "c2")
        await r.flush()
        #expect(r.stream?.streamingText == "")
        #expect(r.stream?.streamingToolCalls.isEmpty == true)
        #expect(r.stream?.lastSequence == 0)
        #expect(r.hub.streams["c2"] == nil)
    }

    @Test("clear drops buffered text with the stream; reset forgets everything and persists it")
    func clearAndReset() async {
        let r = rig()
        defer { r.cleanup() }
        r.apply(.textDelta, #"{"text":"buffered"}"#, seq: 1)
        r.hub.clear(conversationID: "c1")
        await r.flush()
        #expect(r.hub.streams.isEmpty)
        #expect(r.hub.activeConversationIDs.isEmpty)

        r.hub.seedForPreview(.init(runID: "run-2", conversationID: "c9", contextID: "ctx", purpose: .compression))
        r.hub.markViewing(conversationID: "c9")
        r.defaults.set(["stale"], forKey: "psmith.streamHub.unseenConversationIDs.v1")
        r.hub.reset()
        #expect(r.hub.streams.isEmpty)
        #expect(r.hub.activeConversationIDs.isEmpty)
        #expect(r.hub.viewingConversationIDs.isEmpty)
        #expect(r.hub.unseenConversationIDs.isEmpty)
        #expect(r.defaults.array(forKey: "psmith.streamHub.unseenConversationIDs.v1") as? [String] == [])
    }

    @Test("unseen ids are restored from disk; viewing or marking seen clears one and persists")
    func unseenPersistence() {
        let suite = "psmith.test.hubchunks.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        defaults.set(["a", "b", "c"], forKey: "psmith.streamHub.unseenConversationIDs.v1")
        let client = PsmithClient(
            host: URL(string: "http://127.0.0.1:1")!, tokenStore: InMemoryTokenStore(), authState: AuthState())
        let hub = StreamHub(subscriber: client.streams, defaults: defaults)
        #expect(hub.unseenConversationIDs == ["a", "b", "c"])

        hub.markViewing(conversationID: "a")
        #expect(hub.viewingConversationIDs == ["a"])
        #expect(Set(defaults.array(forKey: "psmith.streamHub.unseenConversationIDs.v1") as? [String] ?? []) == ["b", "c"])
        hub.markSeen(conversationID: "b")
        hub.markSeen(conversationID: "never-unseen")
        #expect(hub.unseenConversationIDs == ["c"])
        #expect(defaults.array(forKey: "psmith.streamHub.unseenConversationIDs.v1") as? [String] == ["c"])
        hub.markStoppedViewing(conversationID: "a")
        #expect(hub.viewingConversationIDs.isEmpty)
    }

    @Test("a change observer hears about its conversation only, until replaced")
    func changeObservers() async {
        let r = rig()
        defer { r.cleanup() }
        let first = Flag()
        let second = Flag()
        r.hub.attachChangeObserver(conversationID: "c1") { first.set() }
        r.hub.notifyConversationChanged(conversationID: "c1")
        r.hub.notifyConversationChanged(conversationID: "c2")
        await waitUntil { first.count == 1 }
        #expect(first.count == 1)

        r.hub.attachChangeObserver(conversationID: "c1") { second.set() }
        r.hub.notifyConversationChanged(conversationID: "c1")
        await waitUntil { second.count == 1 }
        #expect(first.count == 1 && second.count == 1)
    }

    @Test("cancel on a conversation with no stream does nothing")
    func cancelWithoutStream() async {
        let r = rig()
        defer { r.cleanup() }
        await r.hub.cancel(conversationID: "nothing-here")
        #expect(r.stream != nil)
    }

    @Test("subscribing to an unreachable server gives up with a failure after its retries")
    func subscribeUnreachable() async throws {
        let port = try pickFreePort()
        let dead = PsmithClient(
            host: URL(string: "http://127.0.0.1:\(port)")!, tokenStore: InMemoryTokenStore(initial: "t"), authState: AuthState())
        var events: [StreamEvent] = []
        for await event in dead.streams.subscribe(streamRunID: UUID().uuidString) { events.append(event) }
        #expect(events.count == 1)
        guard case .failed = events.first else {
            Issue.record("expected one .failed event, got \(events)")
            return
        }

        // The hub drops a stream whose subscription failed.
        let defaults = UserDefaults(suiteName: UUID().uuidString)!
        let hub = StreamHub(subscriber: dead.streams, defaults: defaults)
        hub.register(runID: UUID().uuidString, conversationID: "c1", contextID: "ctx", purpose: .assistantResponse)
        #expect(hub.streams["c1"] != nil)
        await waitUntil(seconds: 30) { hub.streams["c1"] == nil }
        #expect(hub.streams["c1"] == nil)
        #expect(hub.activeConversationIDs.isEmpty)
    }
}
