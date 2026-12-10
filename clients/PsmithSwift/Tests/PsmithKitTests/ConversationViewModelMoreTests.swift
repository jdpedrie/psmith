import Foundation
import Testing
@testable import PsmithKit
import PsmithKitTestHarness

/// The parts of ConversationViewModel that ConversationViewModelTests
/// don't reach: on-device titling, the offline queue, attachments,
/// plugin overrides, manual contexts, continue, and reconnect.
@Suite("ConversationViewModel, second half", .serialized)
@MainActor
struct ConversationViewModelMoreTests {
    let server: TestPsmithdServer

    init() throws {
        self.server = try TestPsmithdServer.shared()
    }

    // MARK: - On-device titling

    final class StubTitler: LocalTitler, @unchecked Sendable {
        enum Mode { case title(String), fail }
        let isAvailable: Bool
        let mode: Mode
        private let lock = NSLock()
        private var _calls: [(transcript: String, guide: String?)] = []
        var calls: [(transcript: String, guide: String?)] { lock.lock(); defer { lock.unlock() }; return _calls }

        init(available: Bool = true, _ mode: Mode) {
            self.isAvailable = available
            self.mode = mode
        }

        private func record(_ transcript: String, _ guide: String?) {
            lock.lock(); _calls.append((transcript, guide)); lock.unlock()
        }

        func generateTitle(transcript: String, guide: String?) async throws -> String {
            record(transcript, guide)
            switch mode {
            case .title(let t): return t
            case .fail: throw NSError(domain: "StubTitler", code: 1)
            }
        }
    }

    func appleProfile(_ rig: ChatRig, guide: String? = nil, parent: String? = nil, kind: String? = "apple_foundation") -> PsmithProfile {
        PsmithProfile(
            id: rig.profile.id, name: rig.profile.name, parentProfileID: parent,
            titleGuide: guide, titleProviderKind: kind
        )
    }

    /// A conversation with one exchange and no title, on a profile that
    /// leaves titling to the client. The server seeds every new
    /// conversation with "Profile (date)", so the title is cleared the
    /// way a user clears it.
    func untitledRig(_ prefix: String, replyText: String = "hello", titler: LocalTitler?) async throws -> ChatRig {
        let rig = try await ChatRig.make(server: server, prefix: prefix, replyText: replyText, localTitler: titler)
        _ = try await rig.client.profiles.update(id: rig.profile.id, patch: PsmithProfilePatch(
            name: rig.profile.name,
            titleProviderID: rig.provider.id,
            titleModelID: rig.model.modelID,
            titleProviderKind: PsmithTitleProviderKind.appleFoundation
        ))
        await rig.vm.load()
        await rig.send("what's the plan?")
        _ = try await rig.client.conversations.updateTitle(id: rig.conversation.id, title: "")
        await rig.vm.load()
        #expect((rig.vm.conversation.title ?? "").isEmpty)
        return rig
    }

    func serverTitle(_ rig: ChatRig) async throws -> String {
        try await rig.client.conversations.get(id: rig.conversation.id).0.title ?? ""
    }

    @Test("an available titler's result is trimmed, saved as the title, and the list is told")
    func localTitleSaved() async throws {
        let titler = StubTitler(.title("  Quarterly plan \n"))
        let rig = try await untitledRig("vm2-title", replyText: "  the reply  ", titler: titler)
        let before = rig.terminals.count

        await rig.vm.maybeGenerateLocalTitle(
            profilesByID: [rig.profile.id: appleProfile(rig, guide: "Keep it short")])

        #expect(titler.calls.count == 1)
        #expect(titler.calls.first?.transcript == "[user]: what's the plan?\n\n[assistant]: the reply")
        #expect(titler.calls.first?.guide == "Keep it short")
        #expect(try await serverTitle(rig) == "Quarterly plan")
        #expect(rig.terminals.count == before + 1)

        // One attempt per open: a second call doesn't ask the model again.
        _ = try await rig.client.conversations.updateTitle(id: rig.conversation.id, title: "")
        await rig.vm.load()
        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: appleProfile(rig)])
        #expect(titler.calls.count == 1)
    }

    @Test("kind and guide resolve up the parent chain, from the map cached by an earlier call")
    func localTitleParentChainAndCachedMap() async throws {
        let titler = StubTitler(.title("From parent"))
        let rig = try await ChatRig.make(server: server, prefix: "vm2-title-chain", localTitler: titler)
        _ = try await rig.client.profiles.update(id: rig.profile.id, patch: PsmithProfilePatch(
            name: rig.profile.name, titleProviderKind: PsmithTitleProviderKind.appleFoundation))
        await rig.vm.load()

        let parent = PsmithProfile(
            id: "parent-id", name: "Parent", titleGuide: "Parent guide", titleProviderKind: "apple_foundation")
        let child = appleProfile(rig, parent: "parent-id", kind: nil)
        // Too early to title, but the map is remembered.
        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: child, "parent-id": parent])
        #expect(titler.calls.isEmpty)

        await rig.send("hi")
        _ = try await rig.client.conversations.updateTitle(id: rig.conversation.id, title: "")
        await rig.vm.load()
        await rig.vm.maybeGenerateLocalTitle(profilesByID: [:])
        #expect(titler.calls.count == 1)
        #expect(titler.calls.first?.guide == "Parent guide")
        #expect(try await serverTitle(rig) == "From parent")
    }

    @Test("no profile map at all: nothing is attempted, and a later call still can")
    func localTitleEmptyMap() async throws {
        let titler = StubTitler(.title("Later"))
        let rig = try await untitledRig("vm2-title-empty", titler: titler)

        await rig.vm.maybeGenerateLocalTitle(profilesByID: [:])
        #expect(titler.calls.isEmpty)

        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: appleProfile(rig)])
        #expect(titler.calls.count == 1)
        #expect(try await serverTitle(rig) == "Later")
    }

    @Test("a profile whose kind isn't apple_foundation, or that isn't in the map, is not titled here")
    func localTitleOtherKinds() async throws {
        let titler = StubTitler(.title("Unwanted"))
        let rig = try await untitledRig("vm2-title-kind", titler: titler)
        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: appleProfile(rig, kind: "something_else")])
        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: appleProfile(rig, kind: nil)])
        await rig.vm.maybeGenerateLocalTitle(profilesByID: ["other": appleProfile(rig)])
        await rig.vm.maybeGenerateLocalTitle(
            profilesByID: [rig.profile.id: appleProfile(rig, parent: "missing-parent", kind: nil)])
        #expect(titler.calls.isEmpty)
        #expect(try await serverTitle(rig).isEmpty)
    }

    @Test("a conversation that already has a title is left alone")
    func localTitleAlreadyTitled() async throws {
        let titler = StubTitler(.title("Unwanted"))
        let rig = try await untitledRig("vm2-title-has", titler: titler)
        _ = try await rig.client.conversations.updateTitle(id: rig.conversation.id, title: "Mine")
        await rig.vm.load()

        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: appleProfile(rig)])
        #expect(titler.calls.isEmpty)
        #expect(try await serverTitle(rig) == "Mine")
    }

    @Test("a blank title from the model is not saved")
    func localTitleBlank() async throws {
        let titler = StubTitler(.title("  \n "))
        let rig = try await untitledRig("vm2-title-blank", titler: titler)
        let before = rig.terminals.count
        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: appleProfile(rig)])
        #expect(titler.calls.count == 1)
        #expect(rig.terminals.count == before)
        #expect(try await serverTitle(rig).isEmpty)
    }

    @Test("an unavailable titler hands titling to the server", arguments: [true, false])
    func localTitleCloudFallback(titlerPresent: Bool) async throws {
        let titler = StubTitler(available: false, .title("never"))
        let rig = try await untitledRig(
            "vm2-title-cloud", replyText: "Cloud made title", titler: titlerPresent ? titler : nil)
        let before = rig.terminals.count
        let chatsBefore = rig.fake.recordedChatRequests().count

        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: appleProfile(rig)])

        #expect(titler.calls.isEmpty)
        // The server asked the model for a title: one more upstream call.
        #expect(rig.fake.recordedChatRequests().count == chatsBefore + 1)
        #expect(try await serverTitle(rig) == "Cloud made title")
        #expect(rig.terminals.count == before + 1)
    }

    @Test("a titler that throws falls back to the server too")
    func localTitleFailureFallsBack() async throws {
        let titler = StubTitler(.fail)
        let rig = try await untitledRig("vm2-title-fail", replyText: "Fallback title", titler: titler)
        let before = rig.terminals.count

        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: appleProfile(rig)])
        #expect(titler.calls.count == 1)
        #expect(try await serverTitle(rig) == "Fallback title")
        #expect(rig.terminals.count == before + 1)
    }

    @Test("when the server can't title it either, the list isn't told and nothing surfaces", arguments: [true, false])
    func localTitleCloudFallbackFails(titlerThrows: Bool) async throws {
        let titler = StubTitler(.fail)
        let rig = try await untitledRig("vm2-title-dead", titler: titlerThrows ? titler : nil)
        let before = rig.terminals.count
        try await rig.client.conversations.delete(id: rig.conversation.id)

        await rig.vm.maybeGenerateLocalTitle(profilesByID: [rig.profile.id: appleProfile(rig)])
        #expect(titler.calls.count == (titlerThrows ? 1 : 0))
        #expect(rig.terminals.count == before)
        #expect(rig.vm.loadError == nil)
    }

    // MARK: - Offline queue

    func isolatedQueue() -> (OutboundQueue, () -> Void) {
        let suite = "psmith-vm2-queue-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        return (OutboundQueue(userDefaults: defaults, storageKey: "q"), { defaults.removePersistentDomain(forName: suite) })
    }

    @Test("send while offline queues the message instead of calling the server")
    func sendOfflineQueues() async throws {
        let (queue, cleanup) = isolatedQueue()
        defer { cleanup() }
        let offline = ConnectivityMonitor(host: server.baseURL, initialState: .offline)
        let rig = try await ChatRig.make(
            server: server, prefix: "vm2-offline", outboundQueue: queue, connectivity: offline)
        await rig.vm.load()
        await rig.vm.selectModel(providerID: rig.provider.id, modelID: rig.model.modelID)
        let before = rig.vm.messages.count

        rig.vm.draft = "  for later  "
        await rig.vm.send()

        #expect(rig.vm.draft.isEmpty)
        #expect(rig.vm.pendingUserText == nil)
        #expect(rig.vm.streamRunID == nil)
        #expect(rig.vm.messages.count == before)
        #expect(rig.vm.queuedEntries.map(\.content) == ["for later"])
        let entry = try #require(queue.entries.first)
        #expect(entry.conversationID == rig.conversation.id)
        #expect(entry.providerID == rig.provider.id)
        #expect(entry.modelID == rig.model.modelID)
        #expect(entry.parentMessageID == nil)
        #expect(entry.deviceFacts.contains { $0.key == .timezone })
        #expect(rig.fake.recordedChatRequests().isEmpty)

        let server = try await rig.client.conversations.listMessages(contextID: rig.conversation.activeContextID)
        #expect(!server.contains { $0.content == "for later" })
    }

    @Test("a send that can't reach the server is queued, not surfaced as an error")
    func sendNetworkFailureQueues() async throws {
        let (queue, cleanup) = isolatedQueue()
        defer { cleanup() }
        let port = try pickFreePort()
        let dead = PsmithClient(
            host: URL(string: "http://127.0.0.1:\(port)")!,
            tokenStore: InMemoryTokenStore(initial: "t"), authState: AuthState())
        let conv = PsmithConversation(
            id: UUID().uuidString, profileID: "p", title: nil, activeContextID: "ctx",
            ownerUserID: "u", createdAt: Date(), updatedAt: Date())
        let vm = ConversationViewModel(
            conversation: conv, client: dead,
            hub: StreamHub(subscriber: dead.streams, defaults: UserDefaults(suiteName: UUID().uuidString)!),
            outboundQueue: queue, onTerminal: {})
        #expect(vm.queuedEntries.isEmpty)

        vm.draft = "into the void"
        await vm.send()

        #expect(queue.entries.map(\.content) == ["into the void"])
        #expect(vm.queuedEntries.count == 1)
        #expect(vm.loadError == nil)
        #expect(vm.draft.isEmpty)
        #expect(vm.pendingUserText == nil)
    }

    @Test("without a queue, the same failure restores the draft and shows the error")
    func sendNetworkFailureNoQueue() async throws {
        let port = try pickFreePort()
        let dead = PsmithClient(
            host: URL(string: "http://127.0.0.1:\(port)")!,
            tokenStore: InMemoryTokenStore(initial: "t"), authState: AuthState())
        let conv = PsmithConversation(
            id: UUID().uuidString, profileID: "p", title: nil, activeContextID: "ctx",
            ownerUserID: "u", createdAt: Date(), updatedAt: Date())
        let vm = ConversationViewModel(
            conversation: conv, client: dead,
            hub: StreamHub(subscriber: dead.streams, defaults: UserDefaults(suiteName: UUID().uuidString)!),
            onTerminal: {})
        defer { DraftStore.clear(conversationID: conv.id) }

        vm.draft = "keep me"
        await vm.send()
        #expect(vm.draft == "keep me")
        #expect(vm.loadError != nil)
        #expect(DraftStore.load(conversationID: conv.id) == "keep me")
        #expect(vm.queuedEntries.isEmpty)
    }

    @Test("a send the server rejects is not queued: draft and chips come back with the error")
    func sendRejectedRestores() async throws {
        let (queue, cleanup) = isolatedQueue()
        defer { cleanup() }
        let rig = try await ChatRig.make(server: server, prefix: "vm2-reject", outboundQueue: queue)
        await rig.vm.load()
        defer { DraftStore.clear(conversationID: rig.conversation.id) }
        let chip = PendingAttachment(
            fileID: UUID().uuidString, mimeType: "image/jpeg", originalFilename: "ghost.jpg",
            previewData: Data(), width: 1, height: 1)
        rig.vm.pendingAttachments = [chip]

        rig.vm.draft = "with a file that isn't there"
        await rig.vm.send()

        #expect(queue.isEmpty)
        #expect(rig.vm.draft == "with a file that isn't there")
        #expect(rig.vm.pendingAttachments == [chip])
        #expect(rig.vm.loadError != nil)
        #expect(rig.vm.pendingUserText == nil)
        #expect(DraftStore.load(conversationID: rig.conversation.id) == "with a file that isn't there")
        #expect(rig.fake.recordedChatRequests().isEmpty)
    }

    // MARK: - Attachments

    @Test("attachImage uploads the processed image once and send carries it")
    func attachImage() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-img")
        await rig.vm.load()
        let png = makeTestImageData(width: 120, height: 80)

        await rig.vm.attachImage(data: png, originalFilename: "shot.png")
        #expect(rig.vm.loadError == nil)
        #expect(rig.vm.attachmentUploadCount == 0)
        let chip = try #require(rig.vm.pendingAttachments.first)
        #expect(chip.mimeType == "image/jpeg")
        #expect(chip.originalFilename == "shot.png")
        #expect(chip.width == 120 && chip.height == 80)
        #expect(!chip.previewData.isEmpty)
        #expect(chip.id == chip.fileID)

        // Same bytes again: the server dedups to the same file, one chip.
        await rig.vm.attachImage(data: png, originalFilename: "shot.png")
        #expect(rig.vm.pendingAttachments.count == 1)
        let files = try await rig.client.files.list()
        #expect(files.map(\.id) == [chip.fileID])

        // Attachment-only send is allowed.
        rig.vm.draft = ""
        let before = rig.terminals.count
        await rig.vm.send()
        await rig.settle(after: before)
        #expect(rig.vm.pendingAttachments.isEmpty)
        let userMsg = try #require(rig.vm.messages.last { $0.role == .user })
        #expect(userMsg.attachments.map(\.fileID) == [chip.fileID])
    }

    @Test("attachImage with bytes that aren't an image shows an error and adds nothing")
    func attachImageBadBytes() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-img-bad")
        await rig.vm.attachImage(data: Data("not an image".utf8), originalFilename: nil)
        #expect(rig.vm.pendingAttachments.isEmpty)
        #expect(rig.vm.loadError != nil)
        #expect(rig.vm.attachmentUploadCount == 0)
        #expect(try await rig.client.files.list().isEmpty)
    }

    @Test("attachFile uploads the bytes verbatim with a MIME type from the extension")
    func attachFile() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-file")
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-attach-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let pdf = dir.appendingPathComponent("report.pdf")
        let bytes = Data("%PDF-1.4 fake body".utf8)
        try bytes.write(to: pdf)

        await rig.vm.attachFile(from: pdf)
        #expect(rig.vm.loadError == nil)
        let chip = try #require(rig.vm.pendingAttachments.first)
        #expect(chip.mimeType == "application/pdf")
        #expect(chip.originalFilename == "report.pdf")
        #expect(chip.previewData.isEmpty)
        #expect(chip.width == 0 && chip.height == 0)
        let stored = try #require(try await rig.client.files.list().first)
        #expect(stored.sizeBytes == Int64(bytes.count))

        await rig.vm.attachFile(from: pdf)
        #expect(rig.vm.pendingAttachments.count == 1)

        rig.vm.removePendingAttachment(fileID: "someone-else")
        #expect(rig.vm.pendingAttachments.count == 1)
        rig.vm.removePendingAttachment(fileID: chip.fileID)
        #expect(rig.vm.pendingAttachments.isEmpty)
    }

    @Test("attachFile on a path that can't be read shows an error")
    func attachFileMissing() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-file-missing")
        await rig.vm.attachFile(from: URL(fileURLWithPath: "/nonexistent/\(UUID().uuidString).pdf"))
        #expect(rig.vm.pendingAttachments.isEmpty)
        #expect(rig.vm.loadError != nil)
        #expect(rig.vm.attachmentUploadCount == 0)
    }

    @Test("a conversation whose provider takes no attachments refuses both paths before uploading")
    func attachRefusedByHarness() async throws {
        let (client, _) = try await TestSession.freshUser(server: server, usernamePrefix: "vm2-harness")
        let bound = PsmithConversation(
            id: UUID().uuidString, profileID: "p", title: nil, activeContextID: "ctx",
            ownerUserID: "u", createdAt: Date(), updatedAt: Date(),
            harness: PsmithHarnessBinding(providerID: "prov", providerLabel: "Codex", driverType: "codex-app-server"))
        let vm = ConversationViewModel(
            conversation: bound, client: client,
            hub: StreamHub(subscriber: client.streams, defaults: UserDefaults(suiteName: UUID().uuidString)!),
            onTerminal: {})
        #expect(!vm.canAttachFiles)
        let message = "Codex cannot receive attachments. Send the text on its own, or paste the relevant part into the message."

        await vm.attachImage(data: makeTestImageData(), originalFilename: "a.png")
        #expect(vm.loadError == message)
        vm.loadError = nil
        await vm.attachFile(from: URL(fileURLWithPath: "/tmp/a.pdf"))
        #expect(vm.loadError == message)
        #expect(vm.pendingAttachments.isEmpty)
        #expect(try await client.files.list().isEmpty)
    }

    // MARK: - Conversation plugin overrides

    static let choicesConfig = Fixtures.letteredChoicesPlugin().config

    @Test("plugin overrides can't be changed before they've loaded")
    func overridesNeedLoad() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-plug-unloaded")
        await rig.vm.upsertConversationPluginOverride(pluginName: "lettered_choices", config: Self.choicesConfig)
        #expect(rig.vm.settingsError?.contains("didn't load") == true)
        #expect(rig.vm.conversationPluginOverrides.isEmpty)
        #expect(try await rig.client.conversations.getPlugins(conversationID: rig.conversation.id).isEmpty)
    }

    @Test("upsert adds then replaces an override; remove and clear take it away again")
    func overridesUpsertRemoveClear() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-plug-upsert")
        await rig.vm.prepareSettingsView()
        #expect(rig.vm.settingsError == nil)
        #expect(rig.vm.resolvedPluginPipeline.isEmpty)

        await rig.vm.upsertConversationPluginOverride(pluginName: "lettered_choices", config: Self.choicesConfig)
        #expect(rig.vm.settingsError == nil)
        #expect(rig.vm.conversationPluginOverrides.map(\.pluginName) == ["lettered_choices"])
        #expect(rig.vm.resolvedPluginPipeline.map(\.pluginName) == ["lettered_choices"])
        var stored = try await rig.client.conversations.getPlugins(conversationID: rig.conversation.id)
        #expect(stored.map(\.pluginName) == ["lettered_choices"])
        #expect(stored.first?.disabled == false)

        // Disable it (an enabled override becomes a disabled row), then
        // upsert again: same ordinal, enabled, new config.
        await rig.vm.toggleConversationDisableInherited(pluginName: "lettered_choices")
        stored = try await rig.client.conversations.getPlugins(conversationID: rig.conversation.id)
        #expect(stored.first?.disabled == true)
        #expect(rig.vm.resolvedPluginPipeline.isEmpty)

        await rig.vm.upsertConversationPluginOverride(pluginName: "lettered_choices", config: Self.choicesConfig)
        stored = try await rig.client.conversations.getPlugins(conversationID: rig.conversation.id)
        #expect(stored.count == 1)
        #expect(stored.first?.disabled == false)
        #expect(stored.first?.ordinal == 0)

        await rig.vm.removeConversationOverride(pluginName: "lettered_choices")
        #expect(rig.vm.conversationPluginOverrides.isEmpty)
        #expect(try await rig.client.conversations.getPlugins(conversationID: rig.conversation.id).isEmpty)

        await rig.vm.upsertConversationPluginOverride(pluginName: "lettered_choices", config: Self.choicesConfig)
        await rig.vm.clearAllConversationOverrides()
        #expect(rig.vm.conversationPluginOverrides.isEmpty)
        #expect(rig.vm.resolvedPluginPipeline.isEmpty)
        #expect(try await rig.client.conversations.getPlugins(conversationID: rig.conversation.id).isEmpty)
    }

    @Test("toggling an inherited plugin subtracts it for this conversation, toggling again restores it")
    func overridesToggleInherited() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-plug-toggle")
        _ = try await rig.client.profiles.setProfilePlugins(
            profileID: rig.profile.id, plugins: [Fixtures.letteredChoicesPlugin()])
        await rig.vm.prepareSettingsView()
        #expect(rig.vm.resolvedPluginPipeline.map(\.pluginName) == ["lettered_choices"])
        #expect(rig.vm.conversationPluginOverrides.isEmpty)

        await rig.vm.toggleConversationDisableInherited(pluginName: "lettered_choices")
        #expect(rig.vm.conversationPluginOverrides.map(\.disabled) == [true])
        #expect(rig.vm.resolvedPluginPipeline.isEmpty)
        #expect(try await rig.client.conversations.resolvePipeline(conversationID: rig.conversation.id).isEmpty)

        await rig.vm.toggleConversationDisableInherited(pluginName: "lettered_choices")
        #expect(rig.vm.conversationPluginOverrides.isEmpty)
        #expect(rig.vm.resolvedPluginPipeline.map(\.pluginName) == ["lettered_choices"])
    }

    @Test("a rejected override leaves local state alone and reports in settings, not the transcript")
    func overridesRejected() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-plug-bad")
        await rig.vm.prepareSettingsView()
        await rig.vm.upsertConversationPluginOverride(pluginName: "no_such_plugin", config: Data("{}".utf8))
        #expect(rig.vm.settingsError != nil)
        #expect(rig.vm.loadError == nil)
        #expect(rig.vm.conversationPluginOverrides.isEmpty)
    }

    @Test("prepareSettingsView on a conversation that's gone reports and marks the failure")
    func prepareSettingsGone() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-settings-gone")
        try await rig.client.conversations.delete(id: rig.conversation.id)
        await rig.vm.prepareSettingsView()
        #expect(rig.vm.settingsError != nil)
        #expect(!rig.vm.preparingSettingsView)
    }

    // MARK: - Contexts

    @Test("createContextManual starts a new active context seeded with the message; deleteContext removes the old one")
    func manualContextAndDelete() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-ctx")
        await rig.vm.load()
        await rig.send("first context")
        let oldID = try #require(rig.vm.activeContext?.id)

        await rig.vm.createContextManual(initialUserMessage: "carry this over", mode: .replace)
        #expect(rig.vm.loadError == nil)
        let newID = try #require(rig.vm.activeContext?.id)
        #expect(newID != oldID)
        #expect(rig.vm.contexts.count == 2)
        #expect(rig.vm.contextNumber(for: oldID) == 1)
        #expect(rig.vm.contextNumber(for: newID) == 2)
        #expect(rig.vm.contextNumber(for: "nope") == nil)
        #expect(rig.vm.messages.contains { $0.role == .user && $0.content == "carry this over" })
        #expect(!rig.vm.messages.contains { $0.content == "first context" })
        #expect(rig.vm.tokenCount == nil)

        // The active context can't be deleted.
        await rig.vm.deleteContext(newID)
        #expect(rig.vm.loadError != nil)
        #expect(rig.vm.contexts.count == 2)
        rig.vm.loadError = nil

        let key = TokenCountCache.Key(contextID: oldID, leafID: "l", providerID: "p", modelID: "m")
        TokenCountCache.shared.store(key, tokenCount: 5, contextWindow: 10)
        await rig.vm.deleteContext(oldID)
        #expect(rig.vm.loadError == nil)
        #expect(rig.vm.contexts.map(\.id) == [newID])
        #expect(TokenCountCache.shared.lookup(key) == nil)
        #expect(try await rig.client.conversations.listContexts(conversationID: rig.conversation.id).map(\.id) == [newID])
    }

    @Test("createContextManual and activateContext on a conversation that's gone surface the error")
    func contextErrors() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-ctx-gone")
        await rig.vm.load()
        try await rig.client.conversations.delete(id: rig.conversation.id)

        await rig.vm.createContextManual(initialUserMessage: "x", mode: .replace)
        #expect(rig.vm.loadError != nil)
        rig.vm.loadError = nil
        await rig.vm.activateContext(UUID().uuidString)
        #expect(rig.vm.loadError != nil)
        // A failed refresh keeps the list it had.
        let had = rig.vm.contexts.map(\.id)
        await rig.vm.loadContexts()
        #expect(rig.vm.contexts.map(\.id) == had)
    }

    @Test("refreshTokenCount reads a cached count for the same context, tip and model")
    func tokenCountFromCache() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-tokens")
        await rig.vm.load()
        await rig.send("hi")
        let ctx = try #require(rig.vm.activeContext)
        let leaf = try #require(rig.vm.messages.last)
        let key = TokenCountCache.Key(
            contextID: ctx.id, leafID: leaf.id, providerID: rig.provider.id, modelID: rig.model.modelID)
        TokenCountCache.shared.store(key, tokenCount: 4321, contextWindow: 200_000)
        defer { TokenCountCache.shared.invalidate(contextID: ctx.id) }

        rig.vm.tokenCount = nil
        await rig.vm.refreshTokenCount()
        #expect(rig.vm.tokenCount == 4321)
        #expect(rig.vm.contextWindow == 200_000)
        #expect(rig.vm.contextTokens == 4321)
        #expect(rig.vm.contextMeter(warningLevel: 4000).state == .over)
        #expect(rig.vm.contextMeter(warningLevel: 8642).fraction == 0.5)
        #expect(rig.vm.contextWarning(threshold: 4000) != nil)
        #expect(rig.vm.contextWarning(threshold: 0) == nil)
    }

    // MARK: - Continue

    @Test("continueDiscussion adds another assistant turn and no user row")
    func continueDiscussion() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-continue")
        await rig.vm.load()
        await rig.send("q")
        let users = rig.vm.messages.filter { $0.role == .user }.count
        let assistants = rig.vm.messages.filter { $0.role == .assistant }.count
        #expect(assistants == 1)

        await rig.vm.continueDiscussion()
        await waitUntil { rig.vm.streamRunID == nil && rig.vm.messages.filter { $0.role == .assistant }.count == 2 }
        #expect(rig.vm.loadError == nil)
        #expect(rig.vm.messages.filter { $0.role == .assistant }.count == 2)
        #expect(rig.vm.messages.filter { $0.role == .user }.count == users)
        #expect(!rig.vm.sending)
    }

    @Test("continueDiscussion does nothing unless the transcript ends on an assistant turn")
    func continueNeedsAssistantLeaf() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-continue-no")
        await rig.vm.load()
        await rig.vm.continueDiscussion()
        #expect(rig.vm.streamRunID == nil)
        #expect(rig.vm.loadError == nil)
        #expect(rig.fake.recordedChatRequests().isEmpty)
    }

    @Test("continuing from a leaf another client already moved past reloads and reports")
    func continueStaleLeaf() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-continue-stale")
        await rig.vm.load()
        await rig.send("q")
        let staleCount = rig.vm.messages.count

        // Another device takes the next turn; this view model hasn't heard.
        let other = try await TestSession.secondClient(server: server, for: rig.user)
        let (_, run) = try await other.conversations.sendMessage(conversationID: rig.conversation.id, content: "elsewhere")
        for await event in other.streams.subscribe(streamRunID: run.id) {
            if case .terminal = event { break }
        }
        #expect(rig.vm.messages.count == staleCount)

        await rig.vm.continueDiscussion()
        #expect(rig.vm.loadError != nil)
        #expect(rig.vm.messages.contains { $0.content == "elsewhere" })
        #expect(rig.vm.streamRunID == nil)
    }

    // MARK: - Reload, branches, reconnect

    @Test("reloadLastUser regenerates under the last user message; descendant counts follow the tree")
    func reloadLastUserAndDescendants() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-reload")
        await rig.vm.load()
        await rig.vm.reloadLastUser()
        #expect(rig.fake.recordedChatRequests().isEmpty)

        await rig.send("q")
        let user = try #require(rig.vm.messages.last { $0.role == .user })
        let firstReply = try #require(rig.vm.messages.last { $0.role == .assistant })
        await waitUntil { rig.vm.hasDescendants(user.id) }
        #expect(rig.vm.hasDescendants(user.id))
        #expect(rig.vm.descendantCount(of: user.id) == 1)
        #expect(!rig.vm.hasDescendants(firstReply.id))
        #expect(rig.vm.descendantCount(of: firstReply.id) == 0)
        #expect(rig.vm.descendantCount(of: "unknown") == 0)
        #expect(rig.vm.branchInfo(for: firstReply.id) == nil)

        await rig.vm.reloadLastUser()
        await waitUntil { rig.vm.streamRunID == nil && rig.vm.descendantCount(of: user.id) == 2 }
        let secondReply = try #require(rig.vm.messages.last { $0.role == .assistant })
        #expect(secondReply.id != firstReply.id)
        #expect(secondReply.parentID == user.id)
        #expect(rig.vm.messages.filter { $0.role == .user }.count == 1)
        #expect(rig.vm.descendantCount(of: user.id) == 2)
        let info = try #require(rig.vm.branchInfo(for: secondReply.id))
        #expect(info.siblingIDs == [firstReply.id, secondReply.id])
        #expect(info.index == 1)
    }

    @Test("switchToBranch to a message the server doesn't know surfaces the error and keeps the chain")
    func switchToBranchError() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-branch-err")
        await rig.vm.load()
        await rig.send("q")
        let before = rig.vm.messages.map(\.id)
        await rig.vm.switchToBranch(siblingID: UUID().uuidString)
        #expect(rig.vm.loadError != nil)
        #expect(rig.vm.messages.map(\.id) == before)
    }

    @Test("reloadAfterReconnect fills what an offline entry left empty")
    func reloadAfterReconnect() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-reconnect")
        _ = try await rig.client.conversations.sendMessage(conversationID: rig.conversation.id, content: "sent earlier")
        #expect(rig.vm.messages.isEmpty && rig.vm.availableModels.isEmpty && rig.vm.contexts.isEmpty)

        await rig.vm.reloadAfterReconnect()
        #expect(rig.vm.messages.contains { $0.content == "sent earlier" })
        #expect(rig.vm.availableModels.map(\.modelID) == ["fake-model-1"])
        #expect(rig.vm.contexts.count == 1)
        #expect(rig.vm.panelPlugins.contains { $0.name == "context_packs" })
        #expect(rig.vm.panelPlugins.allSatisfy { $0.panel != nil })
    }

    @Test("a draft reconnect loads only the model catalog")
    func reloadAfterReconnectDraft() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-reconnect-draft")
        let draft = ConversationViewModel.draft(
            client: rig.client,
            hub: StreamHub(subscriber: rig.client.streams, defaults: UserDefaults(suiteName: UUID().uuidString)!),
            onTerminal: {})
        await draft.chooseDraftProfile(rig.profile)
        draft.availableModels = []
        #expect(draft.isDraft)
        await draft.reloadAfterReconnect()
        #expect(draft.availableModels.map(\.modelID) == ["fake-model-1"])
        #expect(draft.contexts.isEmpty)
        await draft.loadPanels()
        #expect(draft.panelPlugins.isEmpty)
        await draft.refreshCostForecast()
        #expect(draft.costForecast == nil)
    }

    @Test("loadPanels narrows to the conversation's enabled overrides when it has any")
    func loadPanelsNarrowsToOverrides() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-panels")
        await rig.vm.loadPanels()
        let all = rig.vm.panelPlugins.map(\.name)
        #expect(all.contains("context_packs"))

        _ = try await rig.client.conversations.setPlugins(
            conversationID: rig.conversation.id,
            plugins: [PsmithConversationPlugin(pluginName: "lettered_choices", ordinal: 0, config: Self.choicesConfig)])
        await rig.vm.loadPanels()
        #expect(rig.vm.panelPlugins.isEmpty)

        let packs = Data(#"{"packs":[{"id":"a","name":"A","description":"d","body":"BODY"}]}"#.utf8)
        _ = try await rig.client.conversations.setPlugins(
            conversationID: rig.conversation.id,
            plugins: [PsmithConversationPlugin(pluginName: "context_packs", ordinal: 0, config: packs)])
        await rig.vm.loadPanels()
        #expect(rig.vm.panelPlugins.map(\.name) == ["context_packs"])

        _ = try await rig.client.conversations.setPlugins(
            conversationID: rig.conversation.id,
            plugins: [PsmithConversationPlugin(pluginName: "context_packs", ordinal: 0, config: Data(), disabled: true)])
        await rig.vm.loadPanels()
        #expect(rig.vm.panelPlugins.isEmpty)
    }

    // MARK: - Turn-complete preview

    @Test("the turn-complete handler gets the reply, cut to 140 characters with an ellipsis when longer")
    func turnCompletePreview() async throws {
        let long = String(repeating: "word ", count: 60)
        var calls: [(conversationID: String, messageID: String, preview: String)] = []
        let rig = try await ChatRig.make(
            server: server, prefix: "vm2-preview", replyText: long,
            onAssistantTurnComplete: { conversationID, _, messageID, preview in
                calls.append((conversationID, messageID, preview))
            })
        await rig.vm.load()
        await rig.send("go")
        await waitUntil { !calls.isEmpty }
        let first = try #require(calls.first)
        #expect(first.conversationID == rig.conversation.id)
        #expect(first.messageID == rig.vm.latestAssistantMessageID)
        #expect(first.preview == String(long.prefix(140)).trimmingCharacters(in: .whitespaces) + "…")

        rig.fake.setReplyText("short")
        await rig.send("again")
        await waitUntil { calls.count == 2 }
        #expect(calls.last?.preview == "short")
    }

    // MARK: - Stale refresh and model pin

    @Test("refreshIfStale picks up a turn another client added, and leaves an unchanged transcript alone")
    func refreshIfStale() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-stale")
        await rig.vm.load()
        await rig.send("mine")
        let settled = rig.vm.messages.map(\.id)

        await rig.vm.refreshIfStale()
        #expect(rig.vm.messages.map(\.id) == settled)

        let other = try await TestSession.secondClient(server: server, for: rig.user)
        let (_, run) = try await other.conversations.sendMessage(conversationID: rig.conversation.id, content: "theirs")
        for await event in other.streams.subscribe(streamRunID: run.id) {
            if case .terminal = event { break }
        }
        await rig.vm.refreshIfStale()
        #expect(rig.vm.messages.contains { $0.content == "theirs" })
        #expect(rig.vm.messages.count == settled.count + 2)
    }

    @Test("selectModel on a conversation that's gone keeps the pick and shows the error")
    func selectModelPersistFails() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-select-gone")
        await rig.vm.load()
        try await rig.client.conversations.delete(id: rig.conversation.id)
        await rig.vm.selectModel(providerID: "prov-x", modelID: "model-x")
        #expect(rig.vm.selectedProviderID == "prov-x")
        #expect(rig.vm.selectedModelID == "model-x")
        #expect(rig.vm.loadError != nil)

        rig.vm.loadError = nil
        await rig.vm.useProfileModel()
        #expect(rig.vm.loadError != nil)
        #expect(rig.vm.selectedModelID == "model-x")
    }

    @Test("a draft pins a model only once the user picks one")
    func draftModelPin() async throws {
        let rig = try await ChatRig.make(server: server, prefix: "vm2-draft-pin")
        let draft = ConversationViewModel.draft(
            client: rig.client,
            hub: StreamHub(subscriber: rig.client.streams, defaults: UserDefaults(suiteName: UUID().uuidString)!),
            onTerminal: {})
        await draft.chooseDraftProfile(rig.profile)
        draft.availableModels = []
        await draft.loadAvailableModels()
        #expect(draft.selectedModelID == "fake-model-1")
        #expect(!draft.pinsModel)

        await draft.selectModel(providerID: rig.provider.id, modelID: "fake-model-1")
        #expect(draft.pinsModel)

        await draft.useProfileModel()
        #expect(!draft.pinsModel)
        #expect(draft.selectedModelID == "fake-model-1")
    }
}
