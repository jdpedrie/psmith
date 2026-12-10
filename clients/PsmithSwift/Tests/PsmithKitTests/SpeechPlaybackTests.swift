import AVFoundation
import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// SpeechPlaybackModel with its two audio sinks replaced by recorders,
/// so both playback paths run without the host making a sound. The
/// cloud path goes through a real psmithd whose speech driver points at
/// a loopback server standing in for the voice provider.
@Suite("Speech playback", .serialized)
@MainActor
struct SpeechPlaybackTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    // MARK: - Recorders

    final class FakeSpeaker: LocalSpeaking {
        var onFinish: (@MainActor () -> Void)?
        var spoken: [(text: String, voice: String, speed: Double)] = []
        var stops = 0
        func speak(_ text: String, voice: String, speed: Double) { spoken.append((text, voice, speed)) }
        func stop() { stops += 1 }
    }

    final class FakePlayer: PCMPlaying {
        var onFinished: (() -> Void)?
        var fed = Data()
        var started = false
        var finished = false
        var stopped = false
        var failStart = false
        func start() throws {
            if failStart { throw NSError(domain: "FakePlayer", code: 7, userInfo: [NSLocalizedDescriptionKey: "no output device"]) }
            started = true
        }
        func feed(_ data: Data) { fed.append(data) }
        func finish() { finished = true }
        func stop() { stopped = true; onFinished = nil }
    }

    final class Sinks {
        let speaker = FakeSpeaker()
        var players: [FakePlayer] = []
        var failNextStart = false
    }

    func model(_ client: PsmithClient) -> (SpeechPlaybackModel, Sinks) {
        let sinks = Sinks()
        let model = SpeechPlaybackModel(client: client, localSpeaker: sinks.speaker, makePlayer: {
            let p = FakePlayer()
            p.failStart = sinks.failNextStart
            sinks.players.append(p)
            return p
        })
        return (model, sinks)
    }

    static let pcm = Data((0..<4000).map { UInt8($0 % 251) })

    /// A chat with one reply, and the account's speech pointed at a
    /// loopback voice provider that answers with `pcm`.
    func cloudRig(_ prefix: String, withCache: Bool = false) async throws -> (ChatRig, RecordingHTTPServer, PsmithMessage) {
        let rig = try await ChatRig.make(server: server, prefix: prefix, replyText: "Read **this** aloud.", withCache: withCache)
        await rig.vm.load()
        await rig.send("say something")
        let reply = try #require(rig.vm.messages.last { $0.role == .assistant })
        let voice = RecordingHTTPServer()
        try voice.start()
        voice.script(pathPrefix: "/v1/audio/speech", .init(contentType: "audio/pcm", body: Self.pcm))
        _ = try await rig.client.speech.update(
            kind: "openai-compatible", voice: "alloy", model: "tts-1", baseURL: voice.baseURL.absoluteString)
        return (rig, voice, reply)
    }

    // MARK: - On-device path

    @Test("apple_local speaks the stripped text on-device and clears when the speaker finishes")
    func appleLocal() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "play-local")
        let (model, sinks) = model(client)
        #expect(!model.isPlaying(messageID: "m1") && !model.isLoading(messageID: "m1"))

        model.play(messageID: "m1", content: "# Title\n\nSome **bold** text.")
        #expect(model.isLoading(messageID: "m1"))
        await waitUntil { model.playingMessageID == "m1" }

        #expect(model.isPlaying(messageID: "m1"))
        #expect(model.loadingMessageID == nil)
        #expect(sinks.speaker.spoken.count == 1)
        #expect(sinks.speaker.spoken.first?.text == "Title\n\nSome bold text.")
        #expect(sinks.players.isEmpty)

        sinks.speaker.onFinish?()
        #expect(model.playingMessageID == nil)
        // A second finish (cancel after finish) changes nothing.
        sinks.speaker.onFinish?()
        #expect(model.playingMessageID == nil)
    }

    @Test("apple_local passes the configured voice and speed to the speaker")
    func appleLocalVoiceAndSpeed() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "play-voice")
        _ = try await client.speech.update(voice: "com.apple.voice.compact.en-GB.Daniel", speed: 1.5)
        let (model, sinks) = model(client)
        model.play(messageID: "m1", content: "hello")
        await waitUntil { model.playingMessageID == "m1" }
        #expect(sinks.speaker.spoken.first?.voice == "com.apple.voice.compact.en-GB.Daniel")
        #expect(sinks.speaker.spoken.first?.speed == 1.5)
    }

    @Test("toggle starts, toggle again stops, and starting another message replaces the first")
    func toggleAndReplace() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "play-toggle")
        let (model, sinks) = model(client)

        model.toggle(messageID: "m1", content: "one")
        // Still loading: a second tap cancels before any sound.
        model.toggle(messageID: "m1", content: "one")
        #expect(model.loadingMessageID == nil && model.playingMessageID == nil)
        try? await Task.sleep(nanoseconds: 300_000_000)
        #expect(sinks.speaker.spoken.isEmpty)

        model.toggle(messageID: "m1", content: "one")
        await waitUntil { model.playingMessageID == "m1" }
        let stopsBefore = sinks.speaker.stops
        model.toggle(messageID: "m2", content: "two")
        #expect(sinks.speaker.stops == stopsBefore + 1)
        await waitUntil { model.playingMessageID == "m2" }
        #expect(sinks.speaker.spoken.map(\.text) == ["one", "two"])

        model.toggle(messageID: "m2", content: "two")
        #expect(model.playingMessageID == nil)
        #expect(sinks.speaker.spoken.count == 2)
    }

    @Test("with the config unreachable and none seen before, playback falls back to on-device defaults")
    func configUnreachable() async throws {
        let port = try pickFreePort()
        let dead = PsmithClient(
            host: URL(string: "http://127.0.0.1:\(port)")!,
            tokenStore: InMemoryTokenStore(initial: "t"), authState: AuthState())
        let (model, sinks) = model(dead)
        model.play(messageID: "m1", content: "offline words")
        await waitUntil { model.playingMessageID == "m1" }
        #expect(sinks.speaker.spoken.first?.text == "offline words")
        #expect(sinks.speaker.spoken.first?.voice == "")
        #expect(model.playbackError == nil)
    }

    // MARK: - Cloud path

    @Test("a cloud kind streams the provider's PCM into the player and clears when it drains")
    func cloudStream() async throws {
        let (rig, voice, reply) = try await cloudRig("play-cloud")
        let (model, sinks) = model(rig.client)

        model.play(messageID: reply.id, content: reply.content)
        await waitUntil { sinks.players.first?.finished == true }

        let player = try #require(sinks.players.first)
        #expect(player.started)
        #expect(player.fed == Self.pcm)
        #expect(model.playingMessageID == reply.id)
        #expect(model.loadingMessageID == nil)
        #expect(sinks.speaker.spoken.isEmpty)

        // The server sent the reply's text, markdown stripped, to the provider.
        let sent = try #require(voice.requests(pathContaining: "/v1/audio/speech").first)
        let body = try #require(try JSONSerialization.jsonObject(with: sent.body) as? [String: Any])
        #expect(body["input"] as? String == "Read this aloud.")
        #expect(body["voice"] as? String == "alloy")

        player.onFinished?()
        await waitUntil { model.playingMessageID == nil }
        #expect(model.playingMessageID == nil)
    }

    @Test("a finish that arrives after another message took over doesn't silence the new one")
    func staleFinishIgnored() async throws {
        let (rig, voice, reply) = try await cloudRig("play-stale")
        defer { voice.stop() }
        let (model, sinks) = model(rig.client)
        model.play(messageID: reply.id, content: reply.content)
        await waitUntil { sinks.players.first?.finished == true }
        let firstFinished = try #require(sinks.players.first?.onFinished)

        try await rig.client.speech.delete()
        model.play(messageID: "other", content: "local now")
        await waitUntil { model.playingMessageID == "other" }
        #expect(sinks.players.first?.stopped == true)

        firstFinished()
        try? await Task.sleep(nanoseconds: 100_000_000)
        #expect(model.playingMessageID == "other")
    }

    @Test("with a cache, the second play replays stored audio without another synthesis")
    func cloudReplayFromCache() async throws {
        let (rig, voice, reply) = try await cloudRig("play-cache", withCache: true)
        let (model, sinks) = model(rig.client)

        model.play(messageID: reply.id, content: reply.content)
        await waitUntil { sinks.players.first?.finished == true }
        #expect(voice.requests(pathContaining: "/v1/audio/speech").count == 1)
        // The cache write follows finish(); wait for it to land.
        let config = try await rig.client.speech.get()
        let cacheID = SpeechPlaybackModel.cacheID(messageID: reply.id, content: reply.content, config: config)
        let cache = try #require(rig.client.cache)
        for _ in 0..<200 {
            if await cache.get(Data.self, kind: CacheKind.speechAudio, id: cacheID) != nil { break }
            try? await Task.sleep(nanoseconds: 10_000_000)
        }
        #expect(await cache.get(Data.self, kind: CacheKind.speechAudio, id: cacheID) == Self.pcm)

        model.play(messageID: reply.id, content: reply.content)
        await waitUntil { sinks.players.count == 2 && sinks.players[1].started }
        try #require(sinks.players.count == 2)
        #expect(sinks.players[1].fed == Self.pcm)
        #expect(sinks.players[1].finished)
        #expect(model.playingMessageID == reply.id)
        #expect(voice.requests(pathContaining: "/v1/audio/speech").count == 1)

        sinks.players[1].onFinished?()
        await waitUntil { model.playingMessageID == nil }
        #expect(model.playingMessageID == nil)

        // Cached audio the player can't start: the error shows, nothing plays.
        sinks.failNextStart = true
        model.play(messageID: reply.id, content: reply.content)
        await waitUntil { model.playbackError != nil }
        #expect(model.playbackError == "no output device")
        #expect(model.playingMessageID == nil && model.loadingMessageID == nil)
        model.clearError()
        #expect(model.playbackError == nil)
    }

    @Test("a provider failure before any audio shows the server's message")
    func cloudProviderFails() async throws {
        let (rig, voice, reply) = try await cloudRig("play-fail")
        voice.script(pathPrefix: "/v1/audio/speech", .init(status: "500 Internal Server Error", body: Data("boom".utf8)))
        let (model, sinks) = model(rig.client)

        model.play(messageID: reply.id, content: reply.content)
        await waitUntil { model.playbackError != nil }
        #expect(model.playbackError?.isEmpty == false)
        #expect(model.playbackError != "Speech stopped early — the voice service failed mid-message.")
        #expect(model.playingMessageID == nil)
        #expect(model.loadingMessageID == nil)
        #expect(sinks.players.allSatisfy { !$0.started })
    }

    @Test("a player that can't start surfaces its error and leaves nothing playing")
    func cloudPlayerStartFails() async throws {
        let (rig, voice, reply) = try await cloudRig("play-nostart")
        defer { voice.stop() }
        let (model, sinks) = model(rig.client)
        sinks.failNextStart = true
        model.play(messageID: reply.id, content: reply.content)
        await waitUntil { model.playbackError != nil }
        #expect(model.playbackError == "no output device")
        #expect(model.playingMessageID == nil && model.loadingMessageID == nil)
        #expect(sinks.players.first?.stopped == true)
    }

    @Test("a message the server doesn't have maps to an error, not silence")
    func cloudUnknownMessage() async throws {
        let (rig, voice, _) = try await cloudRig("play-404")
        let (model, _) = model(rig.client)
        model.play(messageID: UUID().uuidString, content: "x")
        await waitUntil { model.playbackError != nil }
        #expect(model.playbackError != nil)
        #expect(model.loadingMessageID == nil)
        #expect(voice.requests(pathContaining: "/v1/audio/speech").isEmpty)
    }

    // MARK: - Scripted server: races the real one won't produce on demand

    /// A stand-in psmithd that reports a cloud speech config and answers
    /// POST /tts however the test scripts it.
    func scriptedHost(tts: RecordingHTTPServer.Reply) throws -> (PsmithClient, RecordingHTTPServer) {
        let host = RecordingHTTPServer()
        try host.start()
        var cfg = Psmith_V1_SpeechConfig()
        cfg.kind = "grok"
        cfg.voice = "eve"
        cfg.enabled = true
        cfg.normalizerVersion = 1
        var resp = Psmith_V1_GetSpeechConfigResponse()
        resp.config = cfg
        host.script(
            pathPrefix: "/psmith.v1.SpeechService/GetSpeechConfig",
            .init(contentType: "application/proto", body: try resp.serializedData()))
        host.script(pathPrefix: "/tts", tts)
        let client = PsmithClient(
            host: host.baseURL, tokenStore: InMemoryTokenStore(initial: "tok"), authState: AuthState())
        return (client, host)
    }

    @Test("412 from /tts (the config changed to apple_local underneath) speaks on-device instead")
    func preconditionFailedSpeaksLocally() async throws {
        let (client, host) = try scriptedHost(tts: .init(
            status: "412 Precondition Failed", body: Data(#"{"error":"speech is apple_local"}"#.utf8)))
        let (model, sinks) = model(client)
        model.play(messageID: "m1", content: "*fallback* words")
        await waitUntil { model.playingMessageID == "m1" }
        #expect(sinks.speaker.spoken.map(\.text) == ["fallback words"])
        #expect(model.playbackError == nil)
        #expect(model.loadingMessageID == nil)

        let tts = try #require(host.requests(pathContaining: "/tts").first)
        #expect(tts.method == "POST")
        #expect(tts.headers["authorization"] == "Bearer tok")
        #expect(try JSONDecoder().decode([String: String].self, from: tts.body) == ["message_id": "m1"])
    }

    @Test("a connection cut after audio started says the voice service failed mid-message")
    func truncatedStream() async throws {
        let slab = Data(repeating: 1, count: 20 << 10)
        let (client, host) = try scriptedHost(tts: .init(
            contentType: "application/octet-stream", body: slab, declaredLength: 64 << 10, holdOpen: 0.5))
        defer { host.stop() }
        let (model, sinks) = model(client)
        model.play(messageID: "m1", content: "long")
        await waitUntil { model.playbackError != nil }
        #expect(model.playbackError == "Speech stopped early — the voice service failed mid-message.")
        #expect(model.playingMessageID == nil)
        let player = try #require(sinks.players.first)
        #expect(player.started)
        #expect(player.stopped)
        #expect(!player.finished)
    }

    @Test("a config fetch that fails mid-session reuses the last one seen")
    func lastConfigReused() async throws {
        let (client, host) = try scriptedHost(tts: .init(contentType: "application/octet-stream", body: Self.pcm))
        let (model, sinks) = model(client)
        model.play(messageID: "m1", content: "x")
        await waitUntil { sinks.players.first?.finished == true }
        #expect(sinks.players.count == 1)

        host.script(pathPrefix: "/psmith.v1.SpeechService/GetSpeechConfig", .init(status: "503 Service Unavailable"))
        model.play(messageID: "m2", content: "y")
        await waitUntil { sinks.players.count == 2 && sinks.players[1].finished }
        // Still the cloud path: the remembered config, not the on-device default.
        #expect(sinks.players.count == 2)
        #expect(sinks.speaker.spoken.isEmpty)
        #expect(model.playingMessageID == "m2")
    }

    @Test("stop during a stream leaves no error and nothing playing")
    func stopMidStream() async throws {
        let (client, host) = try scriptedHost(tts: .init(contentType: "application/octet-stream", body: Self.pcm))
        defer { host.stop() }
        let (model, _) = model(client)
        model.play(messageID: "m1", content: "x")
        model.stop()
        try? await Task.sleep(nanoseconds: 300_000_000)
        #expect(model.playingMessageID == nil && model.loadingMessageID == nil)
        #expect(model.playbackError == nil)
    }

    // MARK: - SpeechRepository.synthesize status mapping

    @Test("synthesize maps each failure status to its code and reads the error body", arguments: [
        ("401 Unauthorized", #"{"error":"sign in"}"#, "unauthenticated", "sign in"),
        ("404 Not Found", #"{"error":"no such message"}"#, "not_found", "no such message"),
        ("422 Unprocessable Entity", #"{"error":"nothing to say"}"#, "invalid_argument", "nothing to say"),
        ("502 Bad Gateway", #"{"error":"provider said no"}"#, "internal", "provider said no"),
        ("500 Internal Server Error", "not json", "unavailable", "speech synthesis failed (500)"),
    ])
    func synthesizeStatusMapping(status: String, body: String, code: String, message: String) async throws {
        let (client, host) = try scriptedHost(tts: .init(status: status, body: Data(body.utf8)))
        defer { host.stop() }
        do {
            _ = try await client.speech.synthesize(messageID: "m")
            Issue.record("expected an error for \(status)")
        } catch let PsmithError.rpc(gotCode, gotMessage) {
            #expect(gotCode.name == code)
            #expect(gotMessage == message)
        }
    }

    @Test("synthesize yields the body in 16KB slabs plus the tail")
    func synthesizeSlabs() async throws {
        let audio = Data((0..<40_000).map { UInt8($0 % 256) })
        let (client, host) = try scriptedHost(tts: .init(contentType: "application/octet-stream", body: audio))
        defer { host.stop() }
        var chunks: [Data] = []
        for try await chunk in try await client.speech.synthesize(messageID: "m") { chunks.append(chunk) }
        #expect(chunks.map(\.count) == [16_384, 16_384, 7_232])
        #expect(chunks.reduce(Data(), +) == audio)
    }

    // MARK: - Pure pieces

    @Test("PCM decode: little-endian s16 to floats, with the odd byte carried to the next chunk")
    func pcmDecode() {
        var remainder = Data()
        // 0x0000 = 0, 0x7FFF = max, 0x8000 = min, 0xFFFF = -1, then one stray byte.
        let first = PCMStreamPlayer.decode(
            Data([0x00, 0x00, 0xFF, 0x7F, 0x00, 0x80, 0xFF, 0xFF, 0x00]), remainder: &remainder)
        #expect(first == [0, 32767.0 / 32768.0, -1, -1.0 / 32768.0])
        #expect(remainder == Data([0x00]))

        // The stray 0x00 pairs with 0x40 → 0x4000 = 0.5.
        let second = PCMStreamPlayer.decode(Data([0x40]), remainder: &remainder)
        #expect(second == [0.5])
        #expect(remainder.isEmpty)

        let lone = PCMStreamPlayer.decode(Data([0x12]), remainder: &remainder)
        #expect(lone.isEmpty)
        #expect(remainder == Data([0x12]))
        let nothing = PCMStreamPlayer.decode(Data(), remainder: &remainder)
        #expect(nothing.isEmpty)
        #expect(remainder == Data([0x12]))
    }

    @Test("the real player reports finished only when told there's no more input, and not after stop")
    func pcmPlayerBookkeeping() {
        // Never started: the engine stays off and nothing is audible.
        let empty = PCMStreamPlayer()
        var finishes = 0
        empty.onFinished = { finishes += 1 }
        empty.feed(Data([0x01]))
        #expect(finishes == 0)
        empty.finish()
        #expect(finishes == 1)

        let queued = PCMStreamPlayer()
        var queuedFinishes = 0
        queued.onFinished = { queuedFinishes += 1 }
        queued.feed(Data(repeating: 0, count: 480))
        queued.finish()
        // A buffer is still scheduled on the (stopped) node.
        #expect(queuedFinishes == 0)

        let stopped = PCMStreamPlayer()
        var stoppedFinishes = 0
        stopped.onFinished = { stoppedFinishes += 1 }
        stopped.stop()
        stopped.finish()
        #expect(stoppedFinishes == 0)
    }

    @Test("utterance rate: unset speed keeps the default, others scale it and clamp")
    func utteranceRate() {
        #expect(LocalSpeaker.utteranceRate(forSpeed: 0) == nil)
        #expect(LocalSpeaker.utteranceRate(forSpeed: -1) == nil)
        #expect(LocalSpeaker.utteranceRate(forSpeed: 1) == AVSpeechUtteranceDefaultSpeechRate)
        #expect(LocalSpeaker.utteranceRate(forSpeed: 1.5) == AVSpeechUtteranceDefaultSpeechRate * 1.5)
        #expect(LocalSpeaker.utteranceRate(forSpeed: 100) == AVSpeechUtteranceMaximumSpeechRate)
        #expect(LocalSpeaker.utteranceRate(forSpeed: 0.0001)! >= AVSpeechUtteranceMinimumSpeechRate)
    }

    @Test("auto-speak preference persists in the device's defaults")
    func autoSpeakPreference() {
        let previous = SpeechPreferences.autoSpeakEnabled
        defer { SpeechPreferences.autoSpeakEnabled = previous }
        SpeechPreferences.autoSpeakEnabled = true
        #expect(UserDefaults.standard.bool(forKey: SpeechPreferences.autoSpeakKey))
        #expect(SpeechPreferences.autoSpeakEnabled)
        SpeechPreferences.autoSpeakEnabled = false
        #expect(!SpeechPreferences.autoSpeakEnabled)
    }

    @Test("liteNormalize: tables, links, lists, quotes and runs of blank lines")
    func liteNormalizeMore() {
        let input = """
        > quoted line

        1. first
        - second
        * third

        | a | b |
        |---|---|
        | 1 | 2 |

        See [the docs](https://example.test/docs) and `code`.



        __Done__
        """
        #expect(SpeechText.liteNormalize(input) == """
        quoted line

        first
        second
        third

        Table omitted.

        See the docs and code.

        Done
        """)
        #expect(SpeechText.liteNormalize("  \n\n ") == "")
    }
}
