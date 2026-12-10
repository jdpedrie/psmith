import Testing
import AppKit
import Foundation
@testable import PsmithMac
import PsmithKit

/// Expiring blocks in the Mac app against a real server and the fake
/// model: four turns typed into the composer, each reply carrying a shown
/// status block and a hidden plan, both `after="1"`, streamed five
/// characters at a time so every tag arrives in pieces.
///
/// The window must never show a tag or a hidden word, while a reply
/// arrives or after, and must keep every shown block readable. The
/// provider must get each block back while it is live and not once two
/// later replies exist.
@Suite(.serialized, .enabled(if: MacE2E.enabled))
@MainActor
struct ExpiringBlocksE2ETests {
    func requests(containing needle: String) async throws -> [String] {
        let base = MacE2E.server().llm.replacingOccurrences(of: "/v1", with: "")
        var comps = URLComponents(string: base + "/requests")!
        comps.queryItems = [URLQueryItem(name: "contains", value: needle)]
        let (data, _) = try await URLSession.shared.data(from: comps.url!)
        struct Reply: Decodable { let requests: [String] }
        return try JSONDecoder().decode(Reply.self, from: data).requests
    }

    @Test func fourTurnsShowStripAndKeepBlocks() async throws {
        try await MacE2E.run { e in
            // An unpriced model strips a block the moment it expires. A
            // priced one on a warm cache waits, and four turns would show
            // nothing.
            _ = try await e.app.client.modelProviders.addManualModel(
                providerID: e.seed.provider.id, modelID: "model-free", displayName: "Model Free", contextWindow: 32_000,
                maxOutputTokens: nil, pricing: nil, modalities: ["text"],
                capabilities: PsmithModelCapabilities(streaming: true, thinking: false, toolUse: false, vision: false, promptCaching: false),
                knowledgeCutoff: nil, defaultSettings: nil)
            _ = try await e.app.client.profiles.setProfilePlugins(
                profileID: e.seed.alpha.id,
                plugins: [PsmithProfilePlugin(pluginName: "expiring_blocks", ordinal: 0, config: Data("{}".utf8))])
            let conv = try await e.app.client.conversations.create(
                profileID: e.seed.alpha.id, title: "Expiring \(e.seed.tag)",
                settings: PsmithConversationSettings(defaultProviderID: e.seed.provider.id, defaultModelID: "model-free"))
            #expect(conv.inlineExpiringTag != nil, "the conversation doesn't know the tag is on")
            await e.mountHome()
            await e.open(conv)
            let run = "run\(e.seed.tag.lowercased())"
            let leaks = ["expires", "SECRET", "after=", "</", "hidden"]
            // The transcript's own text: the conversation list beside it
            // shows the title, and the composer what was typed.
            let spoken: @MainActor () -> String = { e.labels().joined(separator: "\n") }

            for k in 1...4 {
                await e.typeAndSend("expiring \(k) \(run)")
                var looks = 0, sawPartial = false
                let deadline = Date().addingTimeInterval(40)
                while Date() < deadline {
                    let said = spoken()
                    looks += 1
                    for leak in leaks where said.contains(leak) {
                        Issue.record("turn \(k), look \(looks): the window says “\(leak)”:\n\(said)")
                        return
                    }
                    if said.contains("Status \(k)") && !said.contains("DONE\(k)") { sawPartial = true }
                    if let m = e.model, !m.isStreaming, m.messages.last?.role == .assistant,
                       m.messages.last?.content.contains("DONE\(k)") == true { break }
                    try? await Task.sleep(nanoseconds: 60_000_000)
                }
                #expect(e.model?.messages.last?.content.contains("DONE\(k)") == true, "turn \(k) never settled. \(e.state())")
                #expect(sawPartial, "turn \(k): no look caught the reply mid-stream (\(looks) looks)")
                await e.spin(0.6)
                let said = spoken()
                #expect(said.contains("Status \(k): marker STATUS\(k) here."), "turn \(k): the status block isn't in the window:\n\(said)")
                #expect(said.contains("Answer \(k) is DONE\(k)."), "turn \(k): the answer isn't in the window")
                for leak in leaks where said.contains(leak) { Issue.record("turn \(k), settled: the window says “\(leak)”") }
                #expect(e.model?.messages.last?.content.contains("<expires after=\"1\" hidden>") == true,
                        "turn \(k): the stored reply lost its tags")
                await e.spin(0.4)
            }

            // On the glass too, read back off the rendered window.
            let seen = e.screenText()
            #expect(seen.contains("status 4") && seen.contains("done4"), "the last reply isn't in the rendered window: \(seen)")
            #expect(!seen.contains("secret") && !seen.contains("expires"), "the rendered window shows a hidden word or a tag: \(seen)")

            // What the provider was sent. Turn 3 goes out with replies 1
            // and 2 behind it: reply 1 has one later reply and is live.
            // Turn 4 has replies 1 to 3: reply 1 has two later replies and
            // is expired.
            @MainActor func sent(_ k: Int) async throws -> String {
                let all = try await requests(containing: "expiring \(k) \(run)")
                let own = all.filter { !$0.contains("expiring \(k + 1) \(run)") }
                return try #require(own.last, "the fake model has no request for turn \(k)")
            }
            let two = try await sent(2), three = try await sent(3), four = try await sent(4)
            for want in ["STATUS1", "SECRET1"] { #expect(two.contains(want), "turn 2's request lacks \(want)") }
            for want in ["STATUS1", "SECRET1", "STATUS2", "SECRET2", "DONE1"] {
                #expect(three.contains(want), "turn 3's request lacks \(want): after=\"1\" keeps a block through one later reply")
            }
            for want in ["STATUS2", "SECRET2", "STATUS3", "SECRET3", "DONE1", "DONE2", "DONE3"] {
                #expect(four.contains(want), "turn 4's request lacks \(want)")
            }
            for gone in ["STATUS1", "SECRET1"] {
                #expect(!four.contains(gone), "turn 4's request still carries \(gone): two later replies expire it")
            }
        }
    }
}
