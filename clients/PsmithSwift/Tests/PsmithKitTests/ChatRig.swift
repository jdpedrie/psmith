import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers
@testable import PsmithKit
import PsmithKitTestHarness

/// A signed-in user with a fake provider, a profile, a conversation and
/// its view model: the setup most view-model tests start from.
@MainActor
struct ChatRig {
    let client: PsmithClient
    let user: PsmithUser
    let fake: FakeProvider
    let provider: PsmithUserModelProvider
    let model: PsmithUserModel
    let profile: PsmithProfile
    let conversation: PsmithConversation
    let hub: StreamHub
    let vm: ConversationViewModel
    /// Counts `onTerminal` calls: the terminal handler keeps working
    /// after the stream row clears, and this is how a test knows it got
    /// that far.
    let terminals: Flag

    static func make(
        server: TestPsmithdServer,
        prefix: String,
        replyText: String = "hello",
        withCache: Bool = false,
        outboundQueue: OutboundQueue? = nil,
        connectivity: ConnectivityMonitor? = nil,
        onTerminal: @MainActor @escaping () async -> Void = {},
        onAssistantTurnComplete: ConversationViewModel.AssistantTurnCompleteHandler? = nil,
        localTitler: LocalTitler? = nil
    ) async throws -> ChatRig {
        let (client, user) = try await TestSession.freshUser(server: server, usernamePrefix: prefix, withCache: withCache)
        let seeded = try await Fixtures.seedReadyToChat(client: client, replyText: replyText)
        let conv = try await client.conversations.create(profileID: seeded.profile.id)
        let hub = StreamHub(subscriber: client.streams, defaults: UserDefaults(suiteName: UUID().uuidString)!)
        let terminals = Flag()
        let vm = ConversationViewModel(
            conversation: conv,
            client: client,
            hub: hub,
            outboundQueue: outboundQueue,
            connectivity: connectivity,
            onTerminal: { terminals.set(); await onTerminal() },
            onAssistantTurnComplete: onAssistantTurnComplete,
            localTitler: localTitler
        )
        return ChatRig(
            client: client, user: user, fake: seeded.fake, provider: seeded.provider,
            model: seeded.model, profile: seeded.profile, conversation: conv, hub: hub, vm: vm,
            terminals: terminals
        )
    }

    /// Sends `text` and waits for the reply to settle into `messages`.
    func send(_ text: String) async {
        vm.draft = text
        let before = terminals.count
        await vm.send()
        await settle(after: before)
    }

    /// Waits for the reply to land and the terminal handler's tail
    /// (list refresh, turn-complete, auto-speak, titling) to run.
    func settle(after before: Int? = nil) async {
        await waitUntil { vm.streamRunID == nil && !vm.sending && (before.map { terminals.count > $0 } ?? true) }
        try? await Task.sleep(nanoseconds: 100_000_000)
    }
}

/// Suspends until `predicate` holds or the deadline passes. Suspends
/// rather than spins: the view models' continuations run on the main
/// actor this is called from.
@MainActor
func waitUntil(seconds: Double = 15, _ predicate: @MainActor () -> Bool) async {
    let limit = Date().addingTimeInterval(seconds)
    while Date() < limit {
        if predicate() { return }
        try? await Task.sleep(nanoseconds: 10_000_000)
    }
}

/// A solid-colour image in the given format.
func makeTestImageData(width: Int = 64, height: Int = 48, type: UTType = .png, red: CGFloat = 0.4) -> Data {
    let context = CGContext(
        data: nil, width: width, height: height,
        bitsPerComponent: 8, bytesPerRow: width * 4,
        space: CGColorSpaceCreateDeviceRGB(),
        bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
    )!
    context.setFillColor(red: red, green: 0.6, blue: 0.8, alpha: 1)
    context.fill(CGRect(x: 0, y: 0, width: width, height: height))
    let mutable = NSMutableData()
    let dest = CGImageDestinationCreateWithData(mutable, type.identifier as CFString, 1, nil)!
    CGImageDestinationAddImage(dest, context.makeImage()!, nil)
    CGImageDestinationFinalize(dest)
    return mutable as Data
}
