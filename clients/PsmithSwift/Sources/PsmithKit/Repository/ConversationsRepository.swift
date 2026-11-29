import Foundation
import OSLog
import Connect

private let treeLog = Logger(subsystem: "dev.jdpedrie.psmith", category: "MessageTree")

public final class ConversationsRepository: Sendable {
    private let client: Psmith_V1_ConversationsServiceClientInterface
    private let cache: PsmithCache?

    public init(
        client: Psmith_V1_ConversationsServiceClientInterface,
        cache: PsmithCache? = nil
    ) {
        self.client = client
        self.cache = cache
    }

    public func list(
        pageSize: Int32 = 100,
        pageToken: String? = nil,
        order: PsmithConversationOrder? = nil,
        titleQuery: String? = nil,
        profileID: String? = nil,
        archived: Bool = false
    ) async throws -> (items: [PsmithConversation], nextPageToken: String?) {
        var req = Psmith_V1_ListConversationsRequest()
        req.pageSize = pageSize
        if let pageToken { req.pageToken = pageToken }
        if let order { req.order = order.proto }
        if let titleQuery, !titleQuery.isEmpty { req.titleQuery = titleQuery }
        if let profileID { req.profileID = profileID }
        req.archived = archived

        // Bounded by a short timeout: on a dead server the default
        // URLSession wait is ~60s, which pins the launch spinner.
        // The cache fallback below absorbs the failure (timeout
        // included) so the user lands on cached data instead.
        let frozenReq = req
        let resp = try? await withRPCTimeout(seconds: 6) { [client] in
            await client.listConversations(request: frozenReq, headers: [:])
        }
        if let msg = resp?.message {
            let items = msg.conversations.map(PsmithConversation.init(from:))
            // Cache only the unfiltered first page — that's what
            // ChatsRoot loads on launch, and it's the version that
            // actually matters offline. Filtered/paged calls are
            // cosmetic features that can be skipped offline.
            if pageToken == nil && titleQuery == nil && profileID == nil,
               let cache {
                try? await cache.set(items, kind: CacheKind.conversationsList, id: "all", capBytes: CachePreferences.capBytes)
            }
            return (items, msg.nextPageToken.isEmpty ? nil : msg.nextPageToken)
        }
        // Server failed (or timed out). If this is the unfiltered
        // first-page call, try the cache before re-throwing so the
        // user lands on a populated list rather than an error screen.
        if pageToken == nil && titleQuery == nil && profileID == nil,
           let cache,
           let cached: [PsmithConversation] = await cache.get([PsmithConversation].self, kind: CacheKind.conversationsList, id: "all") {
            return (cached, nil)
        }
        throw resp?.error.map(PsmithError.from) ?? .missingPayload("list conversations")
    }

    // MARK: - Cached reads (instant hydration)
    //
    // The cache-first entry path: view models render these instantly
    // and then revalidate against the network. Distinct from the
    // in-band fallbacks below, which only fire when the network call
    // FAILS — hydration must not wait the round-trip out.

    /// Cached unfiltered first page of the conversations list, if any.
    public func cachedList() async -> [PsmithConversation]? {
        guard let cache else { return nil }
        return await cache.get([PsmithConversation].self, kind: CacheKind.conversationsList, id: "all")
    }

    /// Cached conversation row + active context, if both are present.
    public func cachedGet(id: String) async -> (PsmithConversation, PsmithContext)? {
        guard let cache,
              let conv: PsmithConversation = await cache.get(PsmithConversation.self, kind: "conversation", id: id),
              let ctx: PsmithContext = await cache.get(PsmithContext.self, kind: "activeContext", id: id)
        else { return nil }
        return (conv, ctx)
    }

    /// Cached linear message chain for a context, if any.
    public func cachedMessages(contextID: String) async -> [PsmithMessage]? {
        guard let cache else { return nil }
        return await cache.get([PsmithMessage].self, kind: CacheKind.messagesByContext, id: contextID)
    }

    /// Write-through for the in-memory transcript. The view model calls
    /// this after every mutation that changes `messages` WITHOUT a full
    /// network fetch (send append, terminal settle, edit, delete) — the
    /// fetch paths cache their own responses, but these in-place
    /// mutations used to leave the cache at the last load(), so
    /// re-entering a conversation hydrated an OLD transcript and the
    /// fresh turn only popped in when the network load landed
    /// (user-reported).
    public func cacheTranscript(contextID: String, messages: [PsmithMessage]) async {
        guard let cache else { return }
        try? await cache.set(messages, kind: CacheKind.messagesByContext, id: contextID, capBytes: CachePreferences.capBytes)
    }

    public func get(id: String) async throws -> (PsmithConversation, PsmithContext) {
        var req = Psmith_V1_GetConversationRequest()
        req.id = id
        let resp = await client.getConversation(request: req, headers: [:])
        if let msg = resp.message {
            let conv = PsmithConversation(from: msg.conversation)
            let ctx = PsmithContext(from: msg.activeContext)
            if let cache {
                // Two entries so the conversation row and the active
                // context can age independently — opening a different
                // context shouldn't keep a stale conversation row warm
                // and vice versa.
                try? await cache.set(conv, kind: "conversation", id: id, capBytes: CachePreferences.capBytes)
                try? await cache.set(ctx, kind: "activeContext", id: id, capBytes: CachePreferences.capBytes)
            }
            return (conv, ctx)
        }
        // The cache stands in for a server we can't reach, not for one
        // that answered: a conversation deleted (here or on another
        // device) must read as gone, not as its last cached snapshot.
        if let err = resp.error, err.code == .notFound || err.code == .permissionDenied {
            await forgetCached(id: id)
            throw PsmithError.from(err)
        }
        if let cache,
           let conv: PsmithConversation = await cache.get(PsmithConversation.self, kind: "conversation", id: id),
           let ctx: PsmithContext = await cache.get(PsmithContext.self, kind: "activeContext", id: id) {
            return (conv, ctx)
        }
        throw resp.error.map(PsmithError.from) ?? .missingPayload("get conversation")
    }

    public func create(
        profileID: String,
        title: String? = nil,
        settings: PsmithConversationSettings? = nil
    ) async throws -> PsmithConversation {
        var req = Psmith_V1_CreateConversationRequest()
        req.profileID = profileID
        if let title { req.title = title }
        if let settings { req.settings = settings.proto }
        let resp = await client.createConversation(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("create conversation") }
        return PsmithConversation(from: msg.conversation)
    }

    /// Archives a conversation: hidden from the default list and
    /// read-only server-side until unarchived.
    public func archive(id: String) async throws {
        var req = Psmith_V1_ArchiveConversationRequest()
        req.id = id
        let resp = await client.archiveConversation(request: req, headers: [:])
        if let err = resp.error { throw PsmithError.from(err) }
    }

    /// Pins the conversation above the paged list. Refused on archived
    /// conversations.
    public func pin(id: String) async throws {
        var req = Psmith_V1_PinConversationRequest()
        req.id = id
        let resp = await client.pinConversation(request: req, headers: [:])
        if let err = resp.error { throw PsmithError.from(err) }
    }

    public func unpin(id: String) async throws {
        var req = Psmith_V1_UnpinConversationRequest()
        req.id = id
        let resp = await client.unpinConversation(request: req, headers: [:])
        if let err = resp.error { throw PsmithError.from(err) }
    }

    public func unarchive(id: String) async throws {
        var req = Psmith_V1_UnarchiveConversationRequest()
        req.id = id
        let resp = await client.unarchiveConversation(request: req, headers: [:])
        if let err = resp.error { throw PsmithError.from(err) }
    }

    public func delete(id: String) async throws {
        var req = Psmith_V1_DeleteConversationRequest()
        req.id = id
        let resp = await client.deleteConversation(request: req, headers: [:])
        if resp.message == nil, let err = resp.error { throw PsmithError.from(err) }
        await forgetCached(id: id)
    }

    private func forgetCached(id: String) async {
        guard let cache else { return }
        await cache.remove(kind: "conversation", id: id)
        await cache.remove(kind: "activeContext", id: id)
    }

    /// Updates the conversation's title. Pass `nil` to leave it unchanged;
    /// pass an empty string to clear it back to NULL. Used by the Mac
    /// client's on-device titler to push a locally-generated title back to
    /// the server (the same call any other UI uses for manual rename).
    @discardableResult
    public func updateTitle(id: String, title: String) async throws -> PsmithConversation {
        var req = Psmith_V1_UpdateConversationRequest()
        req.id = id
        req.title = title
        let resp = await client.updateConversation(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("update conversation") }
        return PsmithConversation(from: msg.conversation)
    }

    /// Ask the server to run its cloud title path now. The client-side
    /// generator's fallback: profiles whose title_provider_kind is
    /// apple_foundation own titling client-side, but a device without
    /// the on-device model calls this instead of leaving the derived
    /// fallback in place. Returns the persisted title.
    public func generateTitle(id: String) async throws -> String {
        var req = Psmith_V1_GenerateConversationTitleRequest()
        req.id = id
        let resp = await client.generateConversationTitle(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("generate title") }
        return msg.title
    }

    /// Updates the conversation's per-conversation settings — bound to
    /// `conversations.settings` JSONB. Pass `nil` for `title` to leave it
    /// unchanged. The server replaces (not merges) the settings blob, so
    /// callers should pass the *full* desired settings shape (typically
    /// loaded via `get`, mutated, then sent back).
    @discardableResult
    public func updateSettings(
        id: String,
        title: String? = nil,
        settings: PsmithConversationSettings
    ) async throws -> PsmithConversation {
        var req = Psmith_V1_UpdateConversationRequest()
        req.id = id
        if let title { req.title = title }
        req.settings = settings.proto
        let resp = await client.updateConversation(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("update conversation") }
        return PsmithConversation(from: msg.conversation)
    }

    public func sendMessage(
        conversationID: String,
        content: String,
        parentMessageID: String? = nil,
        providerID: String? = nil,
        modelID: String? = nil,
        attachmentFileIDs: [String] = [],
        deviceFacts: [PsmithDeviceFact] = [],
        forkAtRoot: Bool = false
    ) async throws -> (userMessage: PsmithMessage, streamRun: PsmithStreamRun) {
        var req = Psmith_V1_SendMessageRequest()
        req.conversationID = conversationID
        req.content = content
        if let parentMessageID { req.parentMessageID = parentMessageID }
        // A nil parent means "continue from the leaf"; a new root is asked for.
        req.forkAtRoot = forkAtRoot
        if let providerID { req.providerID = providerID }
        if let modelID { req.modelID = modelID }
        if !attachmentFileIDs.isEmpty { req.attachmentFileIds = attachmentFileIDs }
        if !deviceFacts.isEmpty { req.deviceFacts = deviceFacts.map { $0.proto } }
        let resp = await client.sendMessage(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("send message") }
        return (PsmithMessage(from: msg.userMessage), PsmithStreamRun(from: msg.streamRun))
    }

    /// Regenerate-mode SendMessage. Server-side this skips the user-row
    /// insert and starts the assistant stream off `parentMessageID`
    /// directly. Two valid shapes:
    ///
    /// - parent.role == .user: the new assistant becomes a SIBLING of any
    ///   previous assistant under the same user message. Powers the
    ///   "Reload" affordance on assistant rows.
    /// - parent.role == .assistant: the new assistant chains AFTER the
    ///   parent assistant — produces two assistants in a row. Powers
    ///   "Save and Resend" on an edited assistant: the edit stays in
    ///   place and the model continues from there. Not all upstream
    ///   providers support a wire prefix that ends in assistant
    ///   (Anthropic does via prefill, OpenAI Chat may error). The server
    ///   surfaces upstream errors verbatim.
    ///
    /// Other roles are rejected by the server.
    public func regenerateAssistant(
        conversationID: String,
        parentMessageID: String,
        providerID: String? = nil,
        modelID: String? = nil
    ) async throws -> (parentMessage: PsmithMessage, streamRun: PsmithStreamRun) {
        var req = Psmith_V1_SendMessageRequest()
        req.conversationID = conversationID
        req.parentMessageID = parentMessageID
        req.regenerate = true
        if let providerID { req.providerID = providerID }
        if let modelID { req.modelID = modelID }
        let resp = await client.sendMessage(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("regenerate") }
        return (PsmithMessage(from: msg.userMessage), PsmithStreamRun(from: msg.streamRun))
    }

    /// Extends the current turn with another speaker rather than replacing the
    /// answer. Structurally the regenerate path, but a different verb: the
    /// server refuses it when the leaf has already moved, so two clients
    /// tapping continue cannot both add a speaker to one turn.
    public func continueDiscussion(
        conversationID: String,
        leafMessageID: String
    ) async throws -> (parentMessage: PsmithMessage, streamRun: PsmithStreamRun) {
        var req = Psmith_V1_SendMessageRequest()
        req.conversationID = conversationID
        req.parentMessageID = leafMessageID
        req.continueDiscussion = true
        let resp = await client.sendMessage(request: req, headers: [:])
        guard let msg = resp.message else {
            throw resp.error.map(PsmithError.from) ?? .missingPayload("continue")
        }
        return (PsmithMessage(from: msg.userMessage), PsmithStreamRun(from: msg.streamRun))
    }

    public func listMessages(
        contextID: String,
        leafMessageID: String? = nil,
        fullTree: Bool = false,
        structureOnly: Bool = false
    ) async throws -> [PsmithMessage] {
        var req = Psmith_V1_ListMessagesRequest()
        req.contextID = contextID
        if let leafMessageID { req.leafMessageID = leafMessageID }
        // `full_tree=true` swaps the server from the linear-ancestor-chain
        // CTE to a flat ListMessagesByContext dump — used by the branch
        // switcher in the client to discover sibling IDs and walk down to
        // the deepest descendant of a chosen fork. `structure_only`
        // strips the payload to id/parent/role/created_at skeletons —
        // the tree fetch used to re-transfer the entire history's
        // bodies on every load, which dominated open time on large
        // conversations.
        req.fullTree = fullTree
        req.structureOnly = structureOnly
        let resp = await client.listMessages(request: req, headers: [:])
        if let msg = resp.message {
            let items = msg.messages.map(PsmithMessage.init(from:))
            if msg.truncated {
                // The server capped a full-tree read, so this is a tree with
                // the WRONG SHAPE rather than a smaller one: a fork whose
                // sibling fell off the end is indistinguishable from no fork.
                //
                // Logged rather than surfaced in the UI. The repository is
                // Sendable and holds no mutable state, and inventing a
                // "partial tree" mode for a case that needs a pathological
                // context to reach would be more machinery than the situation
                // deserves. If it ever fires in the wild, the log says so and
                // that is the signal to build the UI for it.
                treeLog.warning("full-tree read was truncated by the server; branch shape may be incomplete")
            }
            // Cache the linear-chain shape only (fullTree blobs would
            // double-spend the cap on every conversation with branches).
            // Per-leaf overrides are skipped too — the client only
            // requests them when actively branch-switching.
            if !fullTree && leafMessageID == nil, let cache {
                try? await cache.set(items, kind: CacheKind.messagesByContext, id: contextID, capBytes: CachePreferences.capBytes)
            }
            return items
        }
        if !fullTree && leafMessageID == nil,
           let cache,
           let cached: [PsmithMessage] = await cache.get([PsmithMessage].self, kind: CacheKind.messagesByContext, id: contextID) {
            return cached
        }
        throw resp.error.map(PsmithError.from) ?? .missingPayload("list messages")
    }

    /// Repositions the per-context leaf cursor to the given message — the
    /// branch the user is currently viewing in this context. The next
    /// SendMessage without an explicit parent will fork off this leaf;
    /// `listMessages` with no leafMessageID returns the chain ending at it.
    /// Pass `messageID = nil` to clear the cursor (server falls back to
    /// latest-by-created_at on the next send).
    public func setCurrentLeaf(contextID: String, messageID: String?) async throws {
        var req = Psmith_V1_SetCurrentLeafRequest()
        req.contextID = contextID
        // Empty string is the "clear" sentinel per the proto comment.
        req.messageID = messageID ?? ""
        let resp = await client.setCurrentLeaf(request: req, headers: [:])
        if resp.message == nil, let err = resp.error { throw PsmithError.from(err) }
    }

    /// Permanently deletes a context and every message in it. The server
    /// refuses the ACTIVE context (FailedPrecondition) — callers should
    /// gate the affordance on non-active rows and confirm the
    /// destructive action with the user first.
    public func deleteContext(id: String) async throws {
        var req = Psmith_V1_DeleteContextRequest()
        req.contextID = id
        let resp = await client.deleteContext(request: req, headers: [:])
        if resp.message == nil, let err = resp.error { throw PsmithError.from(err) }
    }

    public func countContextTokens(contextID: String, providerID: String, modelID: String) async throws -> (tokenCount: Int32, contextWindow: Int32) {
        var req = Psmith_V1_CountContextTokensRequest()
        req.contextID = contextID
        req.providerID = providerID
        req.modelID = modelID
        let resp = await client.countContextTokens(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("count context tokens") }
        return (msg.tokenCount, msg.contextWindow)
    }

    /// The predicted input cost of the next message, for the model
    /// about to be sent to. Pass both ids or neither; neither asks for
    /// the model a plain send would use. Nil when the server has
    /// nothing to price (no price on the model, an empty context).
    /// Reads stored usage only, so it is cheap to call after every
    /// reply and model switch.
    public func costForecast(conversationID: String, providerID: String? = nil, modelID: String? = nil) async throws -> CostForecast? {
        var req = Psmith_V1_GetCostForecastRequest()
        req.conversationID = conversationID
        if let providerID, let modelID, !providerID.isEmpty, !modelID.isEmpty {
            req.providerID = providerID
            req.modelID = modelID
        }
        let resp = await client.getCostForecast(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("cost forecast") }
        return CostForecast(from: msg.forecast)
    }

    /// Trigger compression on the active context. The `guide` /
    /// `providerID` / `modelID` arguments, when non-nil, override the
    /// profile's resolved compression settings for this single call —
    /// nothing is persisted. Use this from the Compact page to let the
    /// user edit the prompt and pick a different model per-invocation.
    public func compact(
        conversationID: String,
        guide: String? = nil,
        providerID: String? = nil,
        modelID: String? = nil
    ) async throws -> PsmithStreamRun {
        var req = Psmith_V1_CompactRequest()
        req.conversationID = conversationID
        if let guide      { req.compressionGuide      = guide }
        if let providerID { req.compressionProviderID = providerID }
        if let modelID    { req.compressionModelID    = modelID }
        let resp = await client.compact(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("compact") }
        return PsmithStreamRun(from: msg.streamRun)
    }

    public func promoteCompactionToNewContext(messageID: String) async throws -> PsmithContext {
        var req = Psmith_V1_PromoteCompactionToNewContextRequest()
        req.messageID = messageID
        let resp = await client.promoteCompactionToNewContext(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("promote compaction") }
        return PsmithContext(from: msg.context)
    }

    /// Manually creates a fresh active context in an existing conversation
    /// without going through compression. Mode selects whether the new
    /// context inherits the prior context's framing (APPEND) or starts
    /// fresh (REPLACE / unspecified).
    public func createContextManual(
        conversationID: String,
        initialUserMessage: String,
        mode: PsmithCompressionMode
    ) async throws -> (context: PsmithContext, userMessage: PsmithMessage?) {
        var req = Psmith_V1_CreateContextManualRequest()
        req.conversationID = conversationID
        req.initialUserMessage = initialUserMessage
        req.mode = mode.toProto()
        let resp = await client.createContextManual(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("create context manual") }
        let userMsg: PsmithMessage? = msg.hasUserMessage ? PsmithMessage(from: msg.userMessage) : nil
        return (PsmithContext(from: msg.context), userMsg)
    }

    /// Fetch ONE message by id, display-transformed like ListMessages
    /// rows. The stream-terminal swap uses this to append the just-
    /// materialized assistant turn without re-fetching the whole chain.
    public func getMessage(id: String) async throws -> PsmithMessage {
        var req = Psmith_V1_GetMessageRequest()
        req.id = id
        let resp = await client.getMessage(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("get message") }
        return PsmithMessage(from: msg.message)
    }

    public func editMessage(
        id: String,
        content: String,
        role: PsmithMessageRole? = nil
    ) async throws -> PsmithMessage {
        var req = Psmith_V1_EditMessageRequest()
        req.id = id
        req.content = content
        // Optional role override. The server accepts only user/assistant
        // here (system/context/summary stay locked); we let the server
        // enforce that and surface the error if the caller passes an
        // invalid role.
        if let role {
            req.role = role.toProto()
        }
        let resp = await client.editMessage(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("edit message") }
        return PsmithMessage(from: msg.message)
    }

    public func deleteMessage(id: String, cascade: Bool = false) async throws {
        var req = Psmith_V1_DeleteMessageRequest()
        req.id = id
        req.cascade = cascade
        let resp = await client.deleteMessage(request: req, headers: [:])
        if resp.message == nil, let err = resp.error { throw PsmithError.from(err) }
    }

    public func listContexts(conversationID: String) async throws -> [PsmithContext] {
        var req = Psmith_V1_ListContextsRequest()
        req.conversationID = conversationID
        let resp = await client.listContexts(request: req, headers: [:])
        if let msg = resp.message {
            let items = msg.contexts.map(PsmithContext.init(from:))
            if let cache {
                try? await cache.set(items, kind: CacheKind.contextsByConversation, id: conversationID, capBytes: CachePreferences.capBytes)
            }
            return items
        }
        if let cache,
           let cached: [PsmithContext] = await cache.get([PsmithContext].self, kind: CacheKind.contextsByConversation, id: conversationID) {
            return cached
        }
        throw resp.error.map(PsmithError.from) ?? .missingPayload("list contexts")
    }

    public func activateContext(contextID: String) async throws -> PsmithContext {
        var req = Psmith_V1_ActivateContextRequest()
        req.contextID = contextID
        let resp = await client.activateContext(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("activate context") }
        return PsmithContext(from: msg.context)
    }

    // MARK: - Plugin panels

    /// Render one plugin's panel for this conversation.
    ///
    /// The body is fragments, the same structure that arrives on messages, so
    /// the caller draws it with `FragmentView` and never learns what the
    /// plugin is or what its panel means.
    public func pluginPanel(conversationID: String, pluginName: String) async throws -> [PsmithUIFragment] {
        var req = Psmith_V1_GetPluginPanelRequest()
        req.conversationID = conversationID
        req.pluginName = pluginName
        let resp = await client.getPluginPanel(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("plugin panel") }
        return msg.fragments.map(PsmithUIFragment.init(from:))
    }

    /// Send a `plugin:` action from a rendered panel back to its plugin.
    ///
    /// Returns the panel as it stands afterwards. Every action this exists for
    /// changes what the panel should show, so re-rendering server-side avoids
    /// a second round trip during which the UI would display stale state.
    public func invokePluginAction(
        conversationID: String,
        pluginName: String,
        action: String,
        params: [String: String]
    ) async throws -> [PsmithUIFragment] {
        var req = Psmith_V1_InvokePluginActionRequest()
        req.conversationID = conversationID
        req.pluginName = pluginName
        req.action = action
        req.params = params
        let resp = await client.invokePluginAction(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("plugin action") }
        return msg.fragments.map(PsmithUIFragment.init(from:))
    }

    // MARK: - Conversation plugin overrides

    /// Read the conversation's literal plugin overrides (not the merged view).
    /// Empty list means the conversation falls back to the profile-chain pipeline.
    public func getPlugins(conversationID: String) async throws -> [PsmithConversationPlugin] {
        var req = Psmith_V1_GetConversationPluginsRequest()
        req.conversationID = conversationID
        let resp = await client.getConversationPlugins(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("get conversation plugins") }
        return msg.plugins.map(PsmithConversationPlugin.init(from:))
    }

    /// Atomically replace the conversation's plugin overrides. Pass an empty
    /// list to clear all overrides (the conversation falls back to the
    /// profile-chain pipeline). `disabled: true` entries subtract a same-name
    /// inherited plugin from this conversation's resolved pipeline.
    @discardableResult
    public func setPlugins(conversationID: String, plugins: [PsmithConversationPlugin]) async throws -> [PsmithConversationPlugin] {
        var req = Psmith_V1_SetConversationPluginsRequest()
        req.conversationID = conversationID
        req.plugins = plugins.map { $0.proto }
        let resp = await client.setConversationPlugins(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("set conversation plugins") }
        return msg.plugins.map(PsmithConversationPlugin.init(from:))
    }

    /// Returns the merged view of the conversation's pipeline — profile chain
    /// plus conversation overrides, with `disabled` subtracts already applied.
    /// Each entry is tagged with where it came from.
    public func resolvePipeline(conversationID: String) async throws -> [PsmithResolvedPipelineEntry] {
        var req = Psmith_V1_ResolveConversationPipelineRequest()
        req.conversationID = conversationID
        let resp = await client.resolveConversationPipeline(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("resolve conversation pipeline") }
        return msg.entries.map(PsmithResolvedPipelineEntry.init(from:))
    }
}

extension PsmithError {
    public static func from(_ err: ConnectError) -> PsmithError {
        .rpc(code: err.code, message: err.message ?? err.code.name)
    }
}
