import Foundation
import AppKit
import SwiftUI
import SwiftProtobuf
import Testing
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// One conversation held by a `FakeBackend`, for the reading pane's
/// tests: the chain and tree it serves, and what the pane's deletes,
/// edits and branch switches do to them, as psmithd would.
final class ConversationFake: @unchecked Sendable {
    struct State {
        var conversation: Psmith_V1_Conversation
        var contexts: [Psmith_V1_Context]
        /// The active branch, root first.
        var chain: [Psmith_V1_Message]
        /// Every message of the active context, all branches.
        var tree: [Psmith_V1_Message]
        /// What a branch switch to a leaf id makes the chain.
        var branches: [String: [Psmith_V1_Message]] = [:]
        var tokens: Int32 = 82_140
        var window: Int32 = 200_000
    }

    static let conversationID = "pane-conv"
    static let contextID = "pane-ctx-2"
    static let providerID = "provider-anthropic"
    static let modelID = "claude-opus-4-7"

    let backend: FakeBackend
    let state: Locked<State>

    var chain: [Psmith_V1_Message] { state.value.chain }

    init(messages: [PsmithMessage], tree: [PsmithMessage]? = nil, title: String = "Scroll architecture review",
         profileID: String = "profile-default", archived: Bool = false, pinsModel: Bool = true) throws {
        backend = try FakeBackend()
        var conv = Psmith_V1_Conversation()
        conv.id = Self.conversationID
        conv.profileID = profileID
        conv.title = title
        conv.activeContextID = Self.contextID
        conv.ownerUserID = "user-fixed-1"
        conv.createdAt = Google_Protobuf_Timestamp(date: SnapshotFixtures.referenceDate)
        conv.updatedAt = conv.createdAt
        conv.lastActivityAt = conv.createdAt
        if pinsModel {
            conv.settings.defaultProviderID = Self.providerID
            conv.settings.defaultModelID = Self.modelID
        }
        // Midday UTC, so the card's date reads the same in any time zone the suite runs in.
        if archived { conv.archivedAt = Google_Protobuf_Timestamp(date: SnapshotFixtures.referenceDate.addingTimeInterval(12 * 3600)) }
        let chain = messages.map(Self.proto)
        state = Locked(State(conversation: conv, contexts: [Self.context(Self.contextID, messages: messages.count)],
                             chain: chain, tree: (tree ?? messages).map(Self.proto)))
        install()
    }

    func stop() { backend.stop() }

    /// A client on this server with no on-disk cache.
    @MainActor
    func client() -> PsmithClient {
        PsmithClient(host: backend.url, tokenStore: InMemoryTokenStore(), authState: AuthState())
    }

    /// The conversation as the list would hand it to the reading pane.
    var conversation: PsmithConversation {
        let c = state.value.conversation
        return PsmithConversation(id: c.id, profileID: c.profileID, title: c.title, activeContextID: c.activeContextID,
                                  ownerUserID: c.ownerUserID, createdAt: c.createdAt.date, updatedAt: c.updatedAt.date,
                                  settings: c.hasSettings ? PsmithConversationSettings(defaultProviderID: c.settings.defaultProviderID,
                                                                                       defaultModelID: c.settings.defaultModelID) : nil,
                                  archivedAt: c.hasArchivedAt ? c.archivedAt.date : nil)
    }

    /// A view model on this server, with the transcript already in hand
    /// the way the screen has it after its first load.
    @MainActor
    func model(messages: [PsmithMessage], tree: [PsmithMessage]? = nil) -> ConversationViewModel {
        let m = SnapshotStubs.makeConversationViewModel(
            conversation: conversation, client: client(), messages: messages,
            contexts: state.value.contexts.map { c in
                SnapshotFixtures.context(id: c.id, conversationID: c.conversationID, title: c.hasTitle ? c.title : nil,
                                         messageCount: Int(c.messageCount), lastMessageTotalTokens: c.lastMessageTotalTokens,
                                         cumulativeCostUsd: c.cumulativeCostUsd)
            },
            tokenCount: state.value.tokens)
        m.treeMessages = tree ?? messages
        return m
    }

    // MARK: Handlers

    private func install() {
        let state = self.state
        backend.on("ConversationsService/GetConversation") { (_: Psmith_V1_GetConversationRequest) in
            var out = Psmith_V1_GetConversationResponse()
            let s = state.value
            out.conversation = s.conversation
            out.activeContext = s.contexts.first { $0.id == s.conversation.activeContextID } ?? s.contexts[0]
            if let leaf = s.chain.last { out.activeContext.currentLeafMessageID = leaf.id }
            return out
        }
        backend.on("ConversationsService/ListMessages") { (req: Psmith_V1_ListMessagesRequest) in
            var out = Psmith_V1_ListMessagesResponse()
            out.messages = req.fullTree ? state.value.tree : state.value.chain
            return out
        }
        backend.on("ConversationsService/ListContexts") { (_: Psmith_V1_ListContextsRequest) in
            var out = Psmith_V1_ListContextsResponse()
            out.contexts = state.value.contexts
            return out
        }
        backend.on("ConversationsService/CountContextTokens") { (_: Psmith_V1_CountContextTokensRequest) in
            var out = Psmith_V1_CountContextTokensResponse()
            out.tokenCount = state.value.tokens
            out.contextWindow = state.value.window
            return out
        }
        backend.on("ConversationsService/DeleteMessage") { (req: Psmith_V1_DeleteMessageRequest) in
            var s = state.value
            if req.cascade, let i = s.chain.firstIndex(where: { $0.id == req.id }) {
                let gone = Set(s.chain[i...].map(\.id))
                s.chain.removeSubrange(i...)
                s.tree.removeAll { gone.contains($0.id) }
            } else {
                s.chain.removeAll { $0.id == req.id }
                s.tree.removeAll { $0.id == req.id }
            }
            state.value = s
            return Psmith_V1_DeleteMessageResponse()
        }
        backend.on("ConversationsService/EditMessage") { (req: Psmith_V1_EditMessageRequest) in
            var s = state.value
            var out = Psmith_V1_EditMessageResponse()
            if let i = s.chain.firstIndex(where: { $0.id == req.id }) {
                s.chain[i].content = req.content
                s.chain[i].displayContent = req.content
                s.chain[i].editedAt = Google_Protobuf_Timestamp(date: SnapshotFixtures.referenceDate)
                out.message = s.chain[i]
            }
            state.value = s
            return out
        }
        backend.on("ConversationsService/SetCurrentLeaf") { (req: Psmith_V1_SetCurrentLeafRequest) in
            var s = state.value
            guard let branch = s.branches[req.messageID] else { throw FakeBackend.Failure("not_found", "no such leaf") }
            s.chain = branch
            state.value = s
            var out = Psmith_V1_SetCurrentLeafResponse()
            out.context = s.contexts[0]
            return out
        }
        backend.on("ConversationsService/SendMessage") { (req: Psmith_V1_SendMessageRequest) in
            var out = Psmith_V1_SendMessageResponse()
            var s = state.value
            if !req.regenerate, !req.continueDiscussion {
                var m = Psmith_V1_Message()
                m.id = "sent-\(s.tree.count + 1)"
                m.contextID = ConversationFake.contextID
                if req.hasParentMessageID {
                    // A fork: the new message replaces what followed its parent.
                    if let i = s.chain.firstIndex(where: { $0.id == req.parentMessageID }) { s.chain.removeSubrange((i + 1)...) }
                    m.parentID = req.parentMessageID
                } else if let leaf = s.chain.last {
                    m.parentID = leaf.id
                }
                m.role = .user
                m.content = req.content
                m.displayContent = req.content
                s.chain.append(m)
                s.tree.append(m)
                out.userMessage = m
                state.value = s
            }
            out.streamRun.id = "run-\(s.tree.count)"
            out.streamRun.conversationID = req.conversationID
            out.streamRun.contextID = ConversationFake.contextID
            return out
        }
        var providers = Psmith_V1_ListUserModelProvidersResponse()
        var p = Psmith_V1_UserModelProvider()
        p.id = Self.providerID
        p.label = "Anthropic"
        p.type = "anthropic"
        providers.providers = [p]
        backend.stub("ModelProvidersService/ListUserModelProviders", providers)
        var models = Psmith_V1_ListUserModelsResponse()
        models.models = [Self.userModel(Self.modelID, "Claude Opus 4.7", favorite: true), Self.userModel("claude-haiku-4-5", "Claude Haiku 4.5")]
        backend.stub("ModelProvidersService/ListUserModels", models)
    }

    // MARK: Protos

    nonisolated static func userModel(_ id: String, _ name: String, favorite: Bool = false, providerID: String = ConversationFake.providerID) -> Psmith_V1_UserModel {
        var m = Psmith_V1_UserModel()
        m.userModelProviderID = providerID
        m.modelID = id
        m.displayName = name
        m.contextWindow = 200_000
        m.pricing.inputPerMillionTokens = 5
        m.pricing.outputPerMillionTokens = 25
        m.favorite = favorite
        return m
    }

    nonisolated static func context(_ id: String, title: String? = nil, messages: Int = 4, tokens: Int64 = 82_140, cost: Double = 0.4183) -> Psmith_V1_Context {
        var c = Psmith_V1_Context()
        c.id = id
        c.conversationID = conversationID
        if let title { c.title = title }
        c.createdAt = Google_Protobuf_Timestamp(date: SnapshotFixtures.referenceDate)
        c.messageCount = Int32(messages)
        c.lastMessageTotalTokens = tokens
        c.cumulativeCostUsd = cost
        return c
    }

    nonisolated static func proto(_ m: PsmithMessage) -> Psmith_V1_Message {
        var p = Psmith_V1_Message()
        p.id = m.id
        p.contextID = m.contextID
        if let parent = m.parentID { p.parentID = parent }
        switch m.role {
        case .system: p.role = .system
        case .context: p.role = .context
        case .user: p.role = .user
        case .assistant: p.role = .assistant
        case .compressionSummary: p.role = .compressionSummary
        case .unknown: p.role = .unspecified
        }
        p.content = m.content
        p.displayContent = m.displayContent ?? m.content
        if let v = m.providerID { p.providerID = v }
        if let v = m.modelID { p.modelID = v }
        if let u = m.usage {
            if let v = u.inputTokens { p.usage.inputTokens = v }
            if let v = u.outputTokens { p.usage.outputTokens = v }
            if let v = u.cacheReadTokens { p.usage.cacheReadTokens = v }
            if let v = u.cacheWriteTokens { p.usage.cacheWriteTokens = v }
            if let v = u.totalCostUsd { p.usage.totalCostUsd = v }
        }
        if let v = m.errorText { p.errorText = v }
        if let v = m.finishReason { p.finishReason = v }
        if let v = m.editedAt { p.editedAt = Google_Protobuf_Timestamp(date: v) }
        if m.createdAt.timeIntervalSince1970 > 0 { p.createdAt = Google_Protobuf_Timestamp(date: m.createdAt) }
        p.uiFragments = m.uiFragments.map { f in
            var u = Psmith_V1_UIFragment()
            u.component = f.component
            u.props = f.props
            u.key = f.key
            if let plugin = f.plugin { u.plugin = plugin }
            return u
        }
        if let persona = m.persona { p.persona = persona }
        return p
    }

    // MARK: Messages

    nonisolated static func user(_ id: String, parent: String? = nil, _ text: String) -> PsmithMessage {
        PsmithMessage(id: id, contextID: contextID, parentID: parent, role: .user, content: text)
    }

    nonisolated static func reply(_ id: String, parent: String?, _ text: String, usage: PsmithMessageUsage? = nil,
                                  modelID: String? = ConversationFake.modelID, finishReason: String? = nil, errorText: String? = nil,
                                  editedAt: Date? = nil, createdAt: Date = Date(timeIntervalSince1970: 0),
                                  fragments: [PsmithUIFragment] = [], attachments: [PsmithMessageAttachment] = []) -> PsmithMessage {
        PsmithMessage(id: id, contextID: contextID, parentID: parent, role: .assistant, content: text, providerID: providerID,
                      modelID: modelID, usage: usage, editedAt: editedAt, errorText: errorText, finishReason: finishReason,
                      createdAt: createdAt, attachments: attachments, uiFragments: fragments)
    }

    /// Two turns: a question, its answer, a follow-up, its answer.
    nonisolated static func twoTurns() -> [PsmithMessage] {
        [user("m1", "Why does the stream jump when a long reply finishes?"),
         reply("m2", parent: "m1", "Because the settled message replaced the live row in the same update."),
         user("m3", parent: "m2", "And the compression summary card: same problem?"),
         reply("m4", parent: "m3", "Yes, and it is worse there. The card is taller than the row it replaces.")]
    }
}

/// What a view wrote through `\.clipboard`.
final class RecordingClipboard: Clipboard, @unchecked Sendable {
    private let held = Locked<[String]>([])
    var written: [String] { held.value }
    func write(_ text: String) { held.value.append(text) }
    func read() -> String? { held.value.last }
}

/// What a view asked `\.openURL` to open. Nothing is opened.
@MainActor
final class RecordingOpener {
    private(set) var opened: [URL] = []
    var action: OpenURLAction {
        OpenURLAction { [weak self] url in
            self?.opened.append(url)
            return .handled
        }
    }
}

extension Bench {
    /// The first element whose name contains `text` and that offers a
    /// custom action called `action`: a row, by something it says.
    func row(containing text: String, offering action: String) -> NSObject? {
        elements().last { MacE2E.name($0).contains(text) && actions($0).contains { $0.name == action } }
    }

    /// Runs a row's context-menu item through the accessibility action
    /// that mirrors it. No menu opens.
    @discardableResult
    func choose(_ action: String, onRowContaining text: String, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        let end = Date().addingTimeInterval(4)
        while row(containing: text, offering: action) == nil && Date() < end { await pump(0.1) }
        guard let row = row(containing: text, offering: action) else {
            let offered = elements().filter { MacE2E.name($0).contains(text) }.map { actions($0).map(\.name) }
            Issue.record("No “\(action)” on a row containing “\(text)”. Offered: \(offered). On screen: \(labels())", sourceLocation: sourceLocation)
            return false
        }
        return await runAction(action, on: row, sourceLocation: sourceLocation)
    }

    /// The names of the custom actions offered by the row containing `text`.
    func actionNames(onRowContaining text: String) -> [String] {
        elements().filter { MacE2E.name($0).contains(text) }.map { actions($0).map(\.name) }.max { $0.count < $1.count } ?? []
    }
}
