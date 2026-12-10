import Foundation
import Observation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// What a streamed chunk invalidates. A text delta arrives ten times a
/// second; a view that only asks "is a reply streaming?" must not be
/// re-evaluated for each one. At 400 messages every reply row asks that
/// question, and re-running them all per chunk stalled the transcript
/// 170ms a chunk (measured 2026-12-10).
@Suite("Stream observation", .serialized)
@MainActor
struct StreamObservationTests {
    @MainActor
    final class Flag { var fired = false }

    func rig() -> (StreamHub, ConversationViewModel, () -> Void) {
        let suite = "psmith.test.streamobs.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let client = PsmithClient(
            host: URL(string: "http://127.0.0.1:1")!, tokenStore: InMemoryTokenStore(), authState: AuthState())
        let hub = StreamHub(subscriber: client.streams, defaults: defaults)
        let conv = PsmithConversation(id: "c1", profileID: "p", title: nil, activeContextID: "ctx",
                                      ownerUserID: "u", createdAt: .distantPast, updatedAt: .distantPast)
        let vm = ConversationViewModel(conversation: conv, client: client, hub: hub, onTerminal: {})
        return (hub, vm, { defaults.removePersistentDomain(forName: suite) })
    }

    /// Whether anything `read` touched changes while `change` runs.
    func invalidated(_ read: @MainActor () -> Void, by change: @MainActor () async -> Void) async -> Bool {
        let flag = Flag()
        withObservationTracking { read() } onChange: { Task { @MainActor in flag.fired = true } }
        await change()
        try? await Task.sleep(nanoseconds: 50_000_000)
        return flag.fired
    }

    func text(_ hub: StreamHub, _ s: String, seq: Int64) async {
        hub.applyChunk(PsmithChunk(sequence: seq, type: .textDelta, payload: Data(#"{"text":"\#(s)"}"#.utf8)),
                       runID: "run-1", conversationID: "c1")
        await waitUntil { hub.streams["c1"]?.lastSequence == seq }
    }

    @Test("a text delta doesn't invalidate what only asks whether a reply is streaming")
    func coarseReadsSurviveDeltas() async {
        let (hub, vm, cleanup) = rig()
        defer { cleanup() }
        hub.seedForPreview(.init(runID: "run-1", conversationID: "c1", contextID: "ctx", purpose: .assistantResponse))
        #expect(vm.isStreaming)
        let fired = await invalidated({
            _ = vm.isStreaming
            _ = vm.isCompacting
            _ = vm.streamRunID
            _ = hub.pendingElicitations(conversationID: "c1")
        }, by: {
            await text(hub, "Hello", seq: 1)
            await text(hub, " there", seq: 2)
        })
        #expect(vm.streamingText == "Hello there")
        #expect(!fired, "a text delta re-evaluated a reader of isStreaming")
    }

    @Test("a text delta still invalidates what reads the text")
    func textReadsFollowDeltas() async {
        let (hub, vm, cleanup) = rig()
        defer { cleanup() }
        hub.seedForPreview(.init(runID: "run-1", conversationID: "c1", contextID: "ctx", purpose: .assistantResponse))
        let fired = await invalidated({ _ = vm.streamingText }, by: { await text(hub, "Hello", seq: 1) })
        #expect(fired)
    }

    @Test("a stream starting and ending invalidates the coarse readers")
    func coarseReadsFollowStartAndEnd() async {
        let (hub, vm, cleanup) = rig()
        defer { cleanup() }
        let started = await invalidated({ _ = vm.isStreaming }, by: {
            hub.seedForPreview(.init(runID: "run-1", conversationID: "c1", contextID: "ctx", purpose: .assistantResponse))
        })
        #expect(started)
        #expect(vm.isStreaming)
        let ended = await invalidated({ _ = vm.isStreaming }, by: { hub.clear(conversationID: "c1") })
        #expect(ended)
        #expect(!vm.isStreaming)
    }

    @Test("an elicitation arriving and being answered invalidates its reader, and only then")
    func elicitationReads() async {
        let (hub, _, cleanup) = rig()
        defer { cleanup() }
        hub.seedForPreview(.init(runID: "run-1", conversationID: "c1", contextID: "ctx", purpose: .assistantResponse,
                                 pendingElicitations: []))
        #expect(hub.pendingElicitations(conversationID: "c1").isEmpty)
        let quiet = await invalidated({ _ = hub.pendingElicitations(conversationID: "c1") },
                                      by: { await text(hub, "Hi", seq: 1) })
        #expect(!quiet)
    }
}
