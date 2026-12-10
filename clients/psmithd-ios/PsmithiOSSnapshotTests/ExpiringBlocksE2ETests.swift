import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
import PsmithKit

/// Expiring blocks in the iOS app against a real server and the fake
/// model: four turns from the composer, each reply carrying a shown status
/// block and a hidden plan, both `after="1"`, streamed five characters at
/// a time so every tag arrives in pieces.
///
/// The screen must never show a tag or a hidden word, while a reply
/// arrives or after, and must keep every shown block readable. The
/// provider must get each block back while it is live and not once two
/// later replies exist.
@MainActor
final class ExpiringBlocksE2ETests: E2ETestCase {
    /// Everything the window says, as an assistive client reads it.
    private func spoken() -> String { labels().joined(separator: "\n") }

    private func requests(containing needle: String) async throws -> [String] {
        let s = try server()
        let base = s.llm.replacingOccurrences(of: "/v1", with: "")
        var comps = URLComponents(string: base + "/requests")!
        comps.queryItems = [URLQueryItem(name: "contains", value: needle)]
        let (data, _) = try await URLSession.shared.data(from: comps.url!)
        struct Reply: Decodable { let requests: [String] }
        return try JSONDecoder().decode(Reply.self, from: data).requests
    }

    func testFourTurnsShowStripAndKeepBlocks() async throws {
        let (app, convos, seeded) = try await signedIn()
        // An unpriced model strips a block the moment it expires. A priced
        // one on a warm cache waits, and four turns would show nothing.
        _ = try await app.client.modelProviders.addManualModel(
            providerID: seeded.provider.id, modelID: "model-free", displayName: "Model Free", contextWindow: 32_000,
            maxOutputTokens: nil, pricing: nil, modalities: ["text"],
            capabilities: PsmithModelCapabilities(streaming: true, thinking: false, toolUse: false, vision: false, promptCaching: false),
            knowledgeCutoff: nil, defaultSettings: nil)
        _ = try await app.client.profiles.setProfilePlugins(
            profileID: seeded.alpha.id,
            plugins: [PsmithProfilePlugin(pluginName: "expiring_blocks", ordinal: 0, config: Data("{}".utf8))])
        let conv = try await app.client.conversations.create(
            profileID: seeded.alpha.id, title: "Expiring \(seeded.tag)",
            settings: PsmithConversationSettings(defaultProviderID: seeded.provider.id, defaultModelID: "model-free"))
        XCTAssertNotNil(conv.inlineExpiringTag, "the conversation doesn't know the tag is on")
        await convos.refresh()
        let w = mountStack(.conversation(conv), app: app, convos: convos)
        await waitFor("the conversation never loaded", timeout: 20) {
            built.last.map { !$0.0.loading && $0.0.hasLoadedFromServer } ?? false
        }
        let (vm, ui) = built.last!
        let run = "run\(seeded.tag.lowercased())"
        let leaks = ["expires", "SECRET", "after=", "</", "hidden"]

        for k in 1...4 {
            vm.draft = "expiring \(k) \(run)"
            Composer(model: vm, ui: ui).send()
            var looks = 0, sawPartial = false
            let deadline = Date().addingTimeInterval(40)
            while Date() < deadline {
                let said = spoken()
                looks += 1
                for leak in leaks where said.contains(leak) {
                    return XCTFail("turn \(k), look \(looks): the screen says “\(leak)”:\n\(said)")
                }
                if said.contains("Status \(k)") && !said.contains("DONE\(k)") { sawPartial = true }
                if !vm.isStreaming, vm.messages.last?.role == .assistant, vm.messages.last?.content.contains("DONE\(k)") == true { break }
                try? await Task.sleep(nanoseconds: 60_000_000)
            }
            XCTAssertTrue(vm.messages.last?.content.contains("DONE\(k)") == true, "turn \(k) never settled. \(state())")
            XCTAssertTrue(sawPartial, "turn \(k): no look caught the reply mid-stream (\(looks) looks)")
            // Settled: the shown block and the answer are on screen, the
            // hidden one and the tags are not.
            await spin(0.6)
            let said = spoken()
            XCTAssertTrue(said.contains("Status \(k): marker STATUS\(k) here."), "turn \(k): the status block isn't on screen:\n\(said)")
            XCTAssertTrue(said.contains("Answer \(k) is DONE\(k)."), "turn \(k): the answer isn't on screen")
            for leak in leaks where said.contains(leak) {
                XCTFail("turn \(k), settled: the screen says “\(leak)”")
            }
            // The stored message keeps everything: that is what Edit shows.
            XCTAssertTrue(vm.messages.last?.content.contains("<expires after=\"1\" hidden>") == true,
                          "turn \(k): the stored reply lost its tags")
            await spin(0.4)
        }

        // On the glass too, read back off the rendered window.
        let seen = screenText()
        XCTAssertTrue(seen.contains("status 4") && seen.contains("done4"), "the last reply isn't on the rendered screen: \(seen)")
        XCTAssertFalse(seen.contains("secret") || seen.contains("expires"), "the rendered screen shows a hidden word or a tag: \(seen)")

        // Reopened from the server, every shown block is still there.
        let w2 = mountStack(.conversation(conv), app: app, convos: convos)
        _ = w2
        await waitFor("the reopened conversation never loaded", timeout: 20) {
            built.last.map { !$0.0.loading && $0.0.hasLoadedFromServer && $0.0.messages.count >= 8 } ?? false
        }
        await spin(0.8)
        // Read off the rendered window: the accessibility tree of a window
        // mounted a moment ago doesn't have the transcript's rows yet.
        let reopened = screenText()
        for k in 1...4 {
            XCTAssertTrue(reopened.contains("status \(k): marker status\(k) here."),
                          "reopened: turn \(k)'s status block is gone. \(state())\n\(reopened)")
        }
        for leak in ["secret", "expires", "after="] where reopened.contains(leak) {
            XCTFail("reopened: the screen shows “\(leak)”")
        }
        _ = w

        // What the provider was sent. Turn 3 goes out with replies 1 and 2
        // behind it: reply 1 has one later reply and is live. Turn 4 has
        // replies 1 to 3: reply 1 has two later replies and is expired.
        func sent(_ k: Int) async throws -> String {
            let all = try await requests(containing: "expiring \(k) \(run)")
            let own = all.filter { !$0.contains("expiring \(k + 1) \(run)") }
            return try XCTUnwrap(own.last, "the fake model has no request for turn \(k)")
        }
        let two = try await sent(2), three = try await sent(3), four = try await sent(4)
        for want in ["STATUS1", "SECRET1"] { XCTAssertTrue(two.contains(want), "turn 2's request lacks \(want)") }
        for want in ["STATUS1", "SECRET1", "STATUS2", "SECRET2", "DONE1"] {
            XCTAssertTrue(three.contains(want), "turn 3's request lacks \(want): after=\"1\" keeps a block through one later reply")
        }
        for want in ["STATUS2", "SECRET2", "STATUS3", "SECRET3", "DONE1", "DONE2", "DONE3"] {
            XCTAssertTrue(four.contains(want), "turn 4's request lacks \(want)")
        }
        for gone in ["STATUS1", "SECRET1"] {
            XCTAssertFalse(four.contains(gone), "turn 4's request still carries \(gone): two later replies expire it")
        }
    }
}
