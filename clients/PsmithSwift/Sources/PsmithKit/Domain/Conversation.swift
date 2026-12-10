import Foundation

public struct PsmithConversation: Sendable, Hashable, Identifiable, Codable {
    public let id: String
    public let profileID: String
    public let title: String?
    public let activeContextID: String
    public let ownerUserID: String
    public let createdAt: Date
    public let updatedAt: Date
    /// Most recent message timestamp across the conversation's contexts —
    /// falls back to `createdAt` when no messages exist yet. Used by the
    /// sidebar's "Recently Used" sort. May equal `createdAt` for a fresh
    /// conversation; never nil so the sort is total.
    public let lastActivityAt: Date
    /// Per-conversation overrides — top of the call-settings resolution
    /// chain. Nil when the row has no overrides yet (uses profile defaults).
    public let settings: PsmithConversationSettings?
    /// (tag-name, renderer-component) pairs the resolved plugin pipeline
    /// emits as `<tag>body</tag>` blocks. Used by StreamingRow to render
    /// completed blocks as live components mid-stream and hide
    /// in-progress partials. Empty when the pipeline contributes none
    /// (most profiles before component_builder / lettered_choices in
    /// component mode are attached).
    public let streamingComponents: [PsmithStreamingComponentTag]
    /// Present when the pipeline turns on the inline `<expires>` tag.
    /// Nil means the tag is ordinary text in this conversation.
    public let inlineExpiringTag: PsmithInlineExpiringTag?
    /// Set while the conversation is archived: hidden from the default
    /// list and read-only on the server until unarchived.
    public let archivedAt: Date?
    /// Set while pinned: served ahead of the paged list, newest pin
    /// first. Mutually exclusive with archivedAt.
    public let pinnedAt: Date?
    /// Present once a stateful harness has answered here, which commits the
    /// conversation to that provider for good.
    ///
    /// Only the detail reads populate it (`get`, `create`, `update`). A
    /// conversation that came from `list` always reports nil, so treat nil as
    /// "unknown" outside a conversation the user has actually opened.
    public let harness: PsmithHarnessBinding?

    public init(
        id: String,
        profileID: String,
        title: String?,
        activeContextID: String,
        ownerUserID: String,
        createdAt: Date,
        updatedAt: Date,
        lastActivityAt: Date? = nil,
        settings: PsmithConversationSettings? = nil,
        streamingComponents: [PsmithStreamingComponentTag] = [],
        inlineExpiringTag: PsmithInlineExpiringTag? = nil,
        archivedAt: Date? = nil,
        pinnedAt: Date? = nil,
        harness: PsmithHarnessBinding? = nil
    ) {
        self.id = id
        self.profileID = profileID
        self.title = title
        self.activeContextID = activeContextID
        self.ownerUserID = ownerUserID
        self.createdAt = createdAt
        self.updatedAt = updatedAt
        self.lastActivityAt = lastActivityAt ?? createdAt
        self.settings = settings
        self.streamingComponents = streamingComponents
        self.inlineExpiringTag = inlineExpiringTag
        self.archivedAt = archivedAt
        self.pinnedAt = pinnedAt
        self.harness = harness
    }
}

/// One (tag-name, renderer-component) pair surfaced by the resolved
/// plugin pipeline. Tag wire format is fixed `<{tag}>body</{tag}>`.
public struct PsmithStreamingComponentTag: Sendable, Hashable, Codable {
    public let tag: String
    public let component: String

    public init(tag: String, component: String) {
        self.tag = tag
        self.component = component
    }

    init(from p: Psmith_V1_StreamingComponentTag) {
        self.tag = p.tag
        self.component = p.component
    }
}

/// What the inline `<expires after="N" [hidden]>` tag falls back to when
/// a block leaves an attribute out.
public struct PsmithInlineExpiringTag: Sendable, Hashable, Codable {
    /// The lifetime of a tag with no `after`. Nil means there is none,
    /// and such a tag is plain text.
    public let defaultAfter: Int?
    /// Whether a tag with no `hidden` attribute is hidden.
    public let hiddenByDefault: Bool

    public init(defaultAfter: Int? = nil, hiddenByDefault: Bool = false) {
        self.defaultAfter = defaultAfter
        self.hiddenByDefault = hiddenByDefault
    }

    init(from p: Psmith_V1_InlineExpiringTag) {
        self.defaultAfter = p.hasDefaultAfter ? Int(p.defaultAfter) : nil
        self.hiddenByDefault = p.hiddenByDefault
    }
}

extension PsmithConversation {
    init(from p: Psmith_V1_Conversation) {
        self.init(
            id: p.id,
            profileID: p.profileID,
            title: p.hasTitle ? p.title : nil,
            activeContextID: p.activeContextID,
            ownerUserID: p.ownerUserID,
            createdAt: p.hasCreatedAt ? p.createdAt.date : Date(timeIntervalSince1970: 0),
            updatedAt: p.hasUpdatedAt ? p.updatedAt.date : Date(timeIntervalSince1970: 0),
            lastActivityAt: p.hasLastActivityAt ? p.lastActivityAt.date : nil,
            settings: p.hasSettings ? PsmithConversationSettings(from: p.settings) : nil,
            streamingComponents: p.streamingComponents.map(PsmithStreamingComponentTag.init(from:)),
            inlineExpiringTag: p.hasInlineExpiringTag ? PsmithInlineExpiringTag(from: p.inlineExpiringTag) : nil,
            archivedAt: p.hasArchivedAt ? p.archivedAt.date : nil,
            pinnedAt: p.hasPinnedAt ? p.pinnedAt.date : nil,
            harness: p.hasHarness ? PsmithHarnessBinding(from: p.harness) : nil
        )
    }
}

/// What a conversation is committed to when a stateful harness answered in it.
///
/// A harness (Claude Code, Codex) owns the transcript, so there is nothing to
/// hand a different backend: the server never built a prefix. That single fact
/// produces every constraint here, and the server enforces all of them whether
/// or not a client bothers to check.
public struct PsmithHarnessBinding: Sendable, Hashable, Codable {
    /// The only provider this conversation may send to.
    public let providerID: String
    /// The instance's label, for naming it in an explanation.
    public let providerLabel: String
    /// Driver type, e.g. `codex-app-server`.
    public let driverType: String
    /// The system prompt was pinned when the session opened. Editing the
    /// profile does nothing to this conversation.
    public let systemPromptFrozen: Bool
    /// False for every harness shipped today. A field rather than a constant
    /// so a driver that grows file support needs no client release.
    public let acceptsAttachments: Bool

    public init(
        providerID: String,
        providerLabel: String,
        driverType: String,
        systemPromptFrozen: Bool = true,
        acceptsAttachments: Bool = false
    ) {
        self.providerID = providerID
        self.providerLabel = providerLabel
        self.driverType = driverType
        self.systemPromptFrozen = systemPromptFrozen
        self.acceptsAttachments = acceptsAttachments
    }

    init(from p: Psmith_V1_HarnessBinding) {
        self.init(
            providerID: p.providerID,
            providerLabel: p.providerLabel,
            driverType: p.driverType,
            systemPromptFrozen: p.systemPromptFrozen,
            acceptsAttachments: p.acceptsAttachments
        )
    }

    /// One line explaining why a control is unavailable. Written to be shown
    /// verbatim next to whatever it disabled.
    public var explanation: String {
        "\(providerLabel) holds this conversation's transcript, so it stays on this provider and its system prompt is fixed."
    }
}

/// Mirror of `Psmith_V1_ConversationOrder` for the `ConversationsRepository.list`
/// surface — keeps the proto enum out of UI/view-model code.
public enum PsmithConversationOrder: Sendable, Hashable {
    case recentlyUsed
    case recentlyCreated

    var proto: Psmith_V1_ConversationOrder {
        switch self {
        case .recentlyUsed:    return .recentlyUsed
        case .recentlyCreated: return .recentlyCreated
        }
    }
}

/// Per-conversation overrides that shadow the profile's defaults.
/// Mirrors `Psmith_V1_ConversationSettings` but exposes a Swift-friendly
/// shape (no proto-generated has-getters / value defaults).
public struct PsmithConversationSettings: Sendable, Hashable, Codable {
    public var defaultProviderID: String?
    public var defaultModelID: String?
    public var includeThinkingInHistory: Bool?
    /// Per-conversation CallSettings overrides — top of the resolution chain
    /// (conversation → profile → model → provider). Sparse: any unset field
    /// inherits from the resolved profile layer below.
    public var callSettings: PsmithCallSettings?

    public init(
        defaultProviderID: String? = nil,
        defaultModelID: String? = nil,
        includeThinkingInHistory: Bool? = nil,
        callSettings: PsmithCallSettings? = nil
    ) {
        self.defaultProviderID = defaultProviderID
        self.defaultModelID = defaultModelID
        self.includeThinkingInHistory = includeThinkingInHistory
        self.callSettings = callSettings
    }

    /// True if no overrides are set — caller should pass `nil` to the
    /// repository in that case rather than an empty proto.
    public var isEmpty: Bool {
        defaultProviderID == nil
            && defaultModelID == nil
            && includeThinkingInHistory == nil
            && (callSettings?.isEmpty ?? true)
    }

    public init(from p: Psmith_V1_ConversationSettings) {
        self.init(
            defaultProviderID:        p.hasDefaultProviderID        ? p.defaultProviderID        : nil,
            defaultModelID:           p.hasDefaultModelID           ? p.defaultModelID           : nil,
            includeThinkingInHistory: p.hasIncludeThinkingInHistory ? p.includeThinkingInHistory : nil,
            callSettings:             p.hasCallSettings             ? PsmithCallSettings(from: p.callSettings) : nil
        )
    }

    var proto: Psmith_V1_ConversationSettings {
        var s = Psmith_V1_ConversationSettings()
        if let v = defaultProviderID        { s.defaultProviderID = v }
        if let v = defaultModelID           { s.defaultModelID = v }
        if let v = includeThinkingInHistory { s.includeThinkingInHistory = v }
        if let cs = callSettings, !cs.isEmpty { s.callSettings = cs.proto }
        return s
    }
}

public struct PsmithContext: Sendable, Hashable, Identifiable, Codable {
    public let id: String
    public let conversationID: String
    public let parentContextID: String?
    public let activationTime: Date?
    public let createdAt: Date
    public let currentLeafMessageID: String?
    public let title: String?
    /// Total messages in this context (every role). Populated by ListContexts;
    /// zero on responses from single-context RPCs that don't aggregate.
    public let messageCount: Int
    /// Total tokens (input + output) of the most recent assistant message in
    /// this context. Populated by ListContexts; zero when retrieved via
    /// single-context RPCs or when no assistant message with usage exists yet.
    public let lastMessageTotalTokens: Int64
    /// Cumulative cost in USD across every message in this context. Populated
    /// by ListContexts; zero on single-context RPCs that don't aggregate.
    public let cumulativeCostUsd: Double
    /// What prompt caching saved vs full-price input across the context
    /// (server aggregate, priced from current user_models rows; 90%
    /// discount on Anthropic, 50% elsewhere). Zero outside ListContexts.
    public let cacheSavingsUsd: Double

    // MARK: - Test support
    /// Public memberwise init so snapshot/unit tests can build deterministic
    /// fixtures without going through the proto round-trip. Production code
    /// constructs via `init(from p: Psmith_V1_Context)`.
    public init(
        id: String,
        conversationID: String,
        parentContextID: String? = nil,
        activationTime: Date? = nil,
        createdAt: Date,
        currentLeafMessageID: String? = nil,
        title: String? = nil,
        messageCount: Int = 0,
        lastMessageTotalTokens: Int64 = 0,
        cumulativeCostUsd: Double = 0,
        cacheSavingsUsd: Double = 0
    ) {
        self.id = id
        self.conversationID = conversationID
        self.parentContextID = parentContextID
        self.activationTime = activationTime
        self.createdAt = createdAt
        self.currentLeafMessageID = currentLeafMessageID
        self.title = title
        self.messageCount = messageCount
        self.lastMessageTotalTokens = lastMessageTotalTokens
        self.cumulativeCostUsd = cumulativeCostUsd
        self.cacheSavingsUsd = cacheSavingsUsd
    }
}

extension PsmithContext {
    init(from p: Psmith_V1_Context) {
        self.init(
            id: p.id,
            conversationID: p.conversationID,
            parentContextID: p.hasParentContextID ? p.parentContextID : nil,
            activationTime: p.hasActivationTime ? p.activationTime.date : nil,
            createdAt: p.hasCreatedAt ? p.createdAt.date : Date(timeIntervalSince1970: 0),
            currentLeafMessageID: p.hasCurrentLeafMessageID ? p.currentLeafMessageID : nil,
            title: p.hasTitle ? p.title : nil,
            messageCount: Int(p.messageCount),
            lastMessageTotalTokens: p.lastMessageTotalTokens,
            cumulativeCostUsd: p.cumulativeCostUsd,
            cacheSavingsUsd: p.cacheSavingsUsd
        )
    }
}

public enum PsmithMessageRole: String, Sendable, Hashable, Codable {
    case system, context, user, assistant, compressionSummary, unknown

    init(from p: Psmith_V1_MessageRole) {
        switch p {
        case .system: self = .system
        case .context: self = .context
        case .user: self = .user
        case .assistant: self = .assistant
        case .compressionSummary: self = .compressionSummary
        default: self = .unknown
        }
    }

    /// Bridge back to the proto enum. Used when the client needs to send
    /// a role override on EditMessage. `unknown` maps to the proto's
    /// `MESSAGE_ROLE_UNSPECIFIED` so the server can reject rather than
    /// silently overwriting.
    func toProto() -> Psmith_V1_MessageRole {
        switch self {
        case .system: return .system
        case .context: return .context
        case .user: return .user
        case .assistant: return .assistant
        case .compressionSummary: return .compressionSummary
        case .unknown: return .unspecified
        }
    }
}

/// Full token and cost breakdown for a single assistant message.
public struct PsmithMessageUsage: Sendable, Hashable, Codable {
    public let inputTokens: Int32?
    public let outputTokens: Int32?
    public let cacheReadTokens: Int32?
    public let cacheWriteTokens: Int32?
    public let reasoningTokens: Int32?
    public let inputCostUsd: Double?
    public let outputCostUsd: Double?
    public let cacheReadCostUsd: Double?
    public let cacheWriteCostUsd: Double?
    /// Sum of every tool call this turn dispatched that returned a
    /// `cost_usd` (today: imagegen — OpenAI's images endpoint or
    /// Gemini's image-output models). Independent of token costs but
    /// already folded into `totalCostUsd`. nil when no tool reported
    /// a cost on this turn.
    public let toolCostUsd: Double?
    public let totalCostUsd: Double?
    /// True/false/nil per the proto field of the same name. nil = not
    /// applicable (toggle off, non-google, or pre-feature message);
    /// true = explicit cache was attached to this turn's request;
    /// false = toggle was on but no cache attached (most often: prefix
    /// below the per-model minimum). Combined with cacheReadTokens,
    /// distinguishes explicit hits from implicit ones.
    public let explicitCacheAttached: Bool?

    // MARK: - Test support
    /// Public memberwise init for fixture construction in snapshot/unit tests.
    /// Production code uses `init(from p: Psmith_V1_MessageUsage)`.
    public init(
        inputTokens: Int32? = nil,
        outputTokens: Int32? = nil,
        cacheReadTokens: Int32? = nil,
        cacheWriteTokens: Int32? = nil,
        reasoningTokens: Int32? = nil,
        inputCostUsd: Double? = nil,
        outputCostUsd: Double? = nil,
        cacheReadCostUsd: Double? = nil,
        cacheWriteCostUsd: Double? = nil,
        toolCostUsd: Double? = nil,
        totalCostUsd: Double? = nil,
        explicitCacheAttached: Bool? = nil
    ) {
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.cacheReadTokens = cacheReadTokens
        self.cacheWriteTokens = cacheWriteTokens
        self.reasoningTokens = reasoningTokens
        self.inputCostUsd = inputCostUsd
        self.outputCostUsd = outputCostUsd
        self.cacheReadCostUsd = cacheReadCostUsd
        self.cacheWriteCostUsd = cacheWriteCostUsd
        self.toolCostUsd = toolCostUsd
        self.totalCostUsd = totalCostUsd
        self.explicitCacheAttached = explicitCacheAttached
    }
}

extension PsmithMessageUsage {
    init(from p: Psmith_V1_MessageUsage) {
        inputTokens       = p.hasInputTokens       ? p.inputTokens       : nil
        outputTokens      = p.hasOutputTokens      ? p.outputTokens      : nil
        cacheReadTokens   = p.hasCacheReadTokens   ? p.cacheReadTokens   : nil
        cacheWriteTokens  = p.hasCacheWriteTokens  ? p.cacheWriteTokens  : nil
        reasoningTokens   = p.hasReasoningTokens   ? p.reasoningTokens   : nil
        inputCostUsd      = p.hasInputCostUsd      ? p.inputCostUsd      : nil
        outputCostUsd     = p.hasOutputCostUsd     ? p.outputCostUsd     : nil
        cacheReadCostUsd  = p.hasCacheReadCostUsd  ? p.cacheReadCostUsd  : nil
        cacheWriteCostUsd = p.hasCacheWriteCostUsd ? p.cacheWriteCostUsd : nil
        toolCostUsd       = p.hasToolCostUsd       ? p.toolCostUsd       : nil
        totalCostUsd      = p.hasTotalCostUsd      ? p.totalCostUsd      : nil
        explicitCacheAttached = p.hasExplicitCacheAttached ? p.explicitCacheAttached : nil
    }
}

/// Historical record of one tool invocation captured on an assistant message.
/// Decoded from `messages.tool_calls` JSONB via the proto. Renders as a
/// pill-with-disclosure in the UI; expanded body shows pretty-printed input
/// and output (or the error string).
public struct PsmithToolCall: Sendable, Hashable, Identifiable, Codable {
    public let id: String
    public let name: String
    /// Raw JSON bytes of the model-emitted input. Pretty-printed at render time.
    public let input: Data
    /// Raw JSON bytes of the plugin's return value. Empty when `error` is set.
    public let output: Data
    /// Human-readable failure when the dispatch failed; nil on success.
    public let error: String?
    /// Server-measured plugin dispatch duration. Powers the "Used X · 0.4s" badge.
    public let elapsedMs: Int64
    /// Provider-specific opaque (Gemini's thoughtSignature). Not displayed —
    /// kept for completeness so test fixtures can round-trip.
    public let providerOpaque: String?

    // MARK: - Test support
    public init(
        id: String,
        name: String,
        input: Data = Data(),
        output: Data = Data(),
        error: String? = nil,
        elapsedMs: Int64 = 0,
        providerOpaque: String? = nil
    ) {
        self.id = id
        self.name = name
        self.input = input
        self.output = output
        self.error = error
        self.elapsedMs = elapsedMs
        self.providerOpaque = providerOpaque
    }
}

extension PsmithToolCall {
    init(from p: Psmith_V1_ToolCall) {
        self.init(
            id: p.id,
            name: p.name,
            input: p.input,
            output: p.output,
            error: p.hasError && !p.error.isEmpty ? p.error : nil,
            elapsedMs: p.elapsedMs,
            providerOpaque: p.hasProviderOpaque && !p.providerOpaque.isEmpty ? p.providerOpaque : nil
        )
    }
}

/// One tool call accumulating during a live stream. Built up from
/// `tool_use_start` / `tool_use_delta` / `tool_use_end` / `tool_result`
/// chunks; the computed `phase` drives the live pill's label.
///
/// Phase boundaries:
///   - generating  → executing  on tool_use_end (`argsCompletedAt` set)
///   - executing   → done       on tool_result  (`resultArrivedAt` set)
public struct LiveToolCall: Sendable, Hashable, Identifiable {
    public let id: String
    public let name: String
    public let startedAt: Date
    public var argsCompletedAt: Date?
    public var resultArrivedAt: Date?
    public var input: String
    public var output: Data?
    public var error: String?
    public var elapsedMs: Int64?

    public init(id: String, name: String, startedAt: Date) {
        self.id = id
        self.name = name
        self.startedAt = startedAt
        self.input = ""
    }

    public enum Phase: Sendable, Hashable {
        case generating(since: Date)
        case executing(since: Date)
        case done(durationSec: Double, hasError: Bool)
    }

    public var phase: Phase {
        if let result = resultArrivedAt {
            // Prefer the server-measured elapsed_ms — it captures the plugin
            // dispatch time precisely. Fall back to wall-clock between
            // tool_use_end and tool_result when the server didn't report it.
            let dur: Double
            if let ms = elapsedMs, ms > 0 {
                dur = Double(ms) / 1000.0
            } else if let argsDone = argsCompletedAt {
                dur = result.timeIntervalSince(argsDone)
            } else {
                dur = result.timeIntervalSince(startedAt)
            }
            return .done(durationSec: dur, hasError: error != nil)
        }
        if let argsDone = argsCompletedAt {
            return .executing(since: argsDone)
        }
        return .generating(since: startedAt)
    }
}

public struct PsmithMessage: Sendable, Hashable, Identifiable, Codable {
    public let id: String
    public let contextID: String
    public let parentID: String?
    public let role: PsmithMessageRole
    public let content: String
    /// Plugin display_content when a DisplayTransformer ran; else nil.
    public let displayContent: String?
    /// Number of sibling messages sharing this message's parent (0 = no fork).
    public let siblingCount: Int32
    /// Non-nil on assistant messages that were produced by a model.
    public let providerID: String?
    public let modelID: String?
    /// Full token/cost breakdown; nil when the server sent no usage data.
    public let usage: PsmithMessageUsage?
    /// Non-nil when this message has been edited via EditMessage.
    public let editedAt: Date?
    /// Non-nil when the stream that produced this message terminated in an
    /// errored/cancelled state. The UI renders messages with `errorText`
    /// using a warning accent + the error text + (if any) the partial content
    /// captured before the failure. Provider/model identification is still
    /// populated so a future retry has all the data it needs.
    public let errorText: String?
    /// Plain-text rendering of this assistant turn's reasoning, set by the
    /// supervisor at materialisation (`Provider.RenderThinkingToText` of the
    /// raw provider-shape blob). The UI uses it directly — historical
    /// messages don't need to re-parse driver-specific JSONB. Empty / nil for
    /// non-reasoning turns and for providers that only emit reasoning tokens
    /// without exposing thinking_delta chunks.
    public let thinkingRenderedText: String?
    /// Wall-clock time (ms) elapsed between the first and last
    /// thinking_delta chunk seen on the stream that produced this message.
    /// Drives the "Thought for X.Ys" badge on historical turns. Nil when the
    /// turn didn't surface visible reasoning at all.
    public let thinkingDurationMs: Int32?
    /// Tool calls executed by the conversations-side tool loop while
    /// producing this message, in invocation order. Empty when the model
    /// didn't request any tools.
    public let toolCalls: [PsmithToolCall]
    /// Verbatim per-provider termination reason from the final upstream
    /// chunk. Anthropic: stop_reason, OpenAI: finish_reason, Google:
    /// finishReason. The UI surfaces it only when unexpected — i.e.
    /// anything other than `stop` / `end_turn` / `STOP` / nil.
    public let finishReason: String?

    /// True when the provider cut this message at its output-token
    /// limit (Anthropic `max_tokens`, OpenAI `length`, Google
    /// `MAX_TOKENS`). For compression summaries this means the text is
    /// incomplete even after the server's continuation legs — the
    /// review UIs badge it and steer toward re-running.
    public var isTruncatedOutput: Bool {
        switch finishReason?.lowercased() {
        case "max_tokens", "length": return true
        default: return false
        }
    }
    /// True when the user stopped this message before it finished. For a
    /// compression summary the review says "Summary stopped": the text is
    /// partial, not a summary the model finished.
    public var wasStoppedByUser: Bool { finishReason == "user_cancelled" }
    /// Wall-clock the server materialised this row. Used by clients
    /// for the in-bubble timestamp line; required for ordering only at
    /// the server (clients trust list order). May be `Date(0)` for
    /// rows from before the column existed.
    public let createdAt: Date
    /// Files attached to this message in storage order. Bytes aren't
    /// inline — clients render via FilesRepository.signedURL.
    public let attachments: [PsmithMessageAttachment]
    /// Structured UI fragments produced by the active profile's
    /// ContentRenderer plugin chain. When non-empty, the client should
    /// render these (via the per-component PluginRenderers/ views)
    /// instead of `displayContent`'s plain markdown. Empty when no
    /// renderer fired — fall back to `displayContent`.
    ///
    /// DERIVED on every fetch; not persisted server-side. See
    /// plugins/CONTENT_RENDERERS.md for the component catalog.
    public let uiFragments: [PsmithUIFragment]
    /// True when this row is the profile's snapshot welcome message —
    /// inserted at conversation create time. The conversation view
    /// uses this to gate a fake-stream reveal animation the first time
    /// the message renders in an app session.
    public let isWelcome: Bool

    /// Who said this, when the conversation has more than one voice in it.
    /// nil is the ordinary case and renders as "Assistant".
    public let persona: String?

    /// Palette slot for `persona`, resolved against the active theme. The
    /// server never sends a color: themes own their palettes, so a
    /// conversation authored under one renders correctly under another.
    public let personaIndex: Int?

    /// Convenience forwarder used by costToDate roll-ups.
    public var totalCostUsd: Double? { usage?.totalCostUsd }

    /// Whether this message shows speaker attribution, and under which palette
    /// slot. nil for the ordinary single-assistant case.
    ///
    /// Index defaults to 0 rather than nil-ing out the whole thing, so a
    /// persona that arrives without a slot still renders with a color instead
    /// of silently losing its label.
    public var personaSlot: Int? {
        guard let persona, !persona.isEmpty else { return nil }
        return personaIndex ?? 0
    }

    /// Whether this message should print its speaker's name, given whoever
    /// spoke immediately before it.
    ///
    /// Repeats collapse, the way every chat client collapses a repeated
    /// sender. Printing "Skeptic" three times in a row is noise that works
    /// against the grouping the label exists to create: the eye reads a
    /// repeated name as three separate turns rather than one continued
    /// thought. The rail still runs down all three, so the attribution is
    /// never actually lost.
    public func showsPersonaLabel(after previous: PsmithMessage?) -> Bool {
        guard persona != nil else { return false }
        guard let previous, previous.role == role else { return true }
        return previous.persona != persona
    }

    /// True when the model reasoned during this turn. Combines the captured
    /// rendered text (visible reasoning) and `usage.reasoningTokens > 0`
    /// (reasoning happened but the provider only reported tokens — e.g.
    /// OpenAI Responses with summary disabled).
    public var hasThinking: Bool {
        if let t = thinkingRenderedText, !t.isEmpty { return true }
        if let r = usage?.reasoningTokens, r > 0 { return true }
        return false
    }

    // MARK: - Test support
    /// Public memberwise init so snapshot/unit tests can construct messages
    /// directly. Production code uses `init(from p: Psmith_V1_Message)`.
    public init(
        id: String,
        contextID: String,
        parentID: String? = nil,
        role: PsmithMessageRole,
        content: String,
        displayContent: String? = nil,
        siblingCount: Int32 = 0,
        providerID: String? = nil,
        modelID: String? = nil,
        usage: PsmithMessageUsage? = nil,
        editedAt: Date? = nil,
        errorText: String? = nil,
        thinkingRenderedText: String? = nil,
        thinkingDurationMs: Int32? = nil,
        toolCalls: [PsmithToolCall] = [],
        finishReason: String? = nil,
        createdAt: Date = Date(timeIntervalSince1970: 0),
        attachments: [PsmithMessageAttachment] = [],
        uiFragments: [PsmithUIFragment] = [],
        isWelcome: Bool = false,
        persona: String? = nil,
        personaIndex: Int? = nil
    ) {
        self.id = id
        self.contextID = contextID
        self.parentID = parentID
        self.role = role
        self.content = content
        self.displayContent = displayContent
        self.siblingCount = siblingCount
        self.providerID = providerID
        self.modelID = modelID
        self.usage = usage
        self.editedAt = editedAt
        self.errorText = errorText
        self.thinkingRenderedText = thinkingRenderedText
        self.thinkingDurationMs = thinkingDurationMs
        self.toolCalls = toolCalls
        self.finishReason = finishReason
        self.createdAt = createdAt
        self.attachments = attachments
        self.uiFragments = uiFragments
        self.isWelcome = isWelcome
        self.persona = persona
        self.personaIndex = personaIndex
    }
}

/// One structured UI fragment from the server's ContentRenderer
/// pipeline. Mirrors `Psmith_V1_UIFragment`. The `component` keys
/// into the client's per-component renderer registry; `props` is
/// the component-specific JSON payload (validated by the
/// renderer); `key` is an optional stable identifier for view
/// state.
///
/// `component == "text"` is the special case for literal text
/// segments — the renderer reads the string out of `props.text`
/// and renders as markdown. All other components render via a
/// dedicated SwiftUI view in PluginRenderers/.
public struct PsmithUIFragment: Sendable, Hashable, Codable {
    public let component: String
    public let props: Data
    public let key: String
    /// The plugin that drew the fragment, where a `plugin:` action in it
    /// goes. Nil for host-split text and fragments from older servers.
    public let plugin: String?

    public init(component: String, props: Data, key: String = "", plugin: String? = nil) {
        self.component = component
        self.props = props
        self.key = key
        self.plugin = plugin
    }

    init(from p: Psmith_V1_UIFragment) {
        component = p.component
        props = p.props
        key = p.key
        plugin = p.plugin.isEmpty ? nil : p.plugin
    }
}

/// Client-side projection of one `message_attachments` row. The bytes
/// themselves aren't carried — clients fetch via
/// `FilesRepository.signedURL(fileID:)` and feed the resulting URL
/// to an image loader.
public struct PsmithMessageAttachment: Sendable, Hashable, Codable, Identifiable {
    public let fileID: String
    /// "image" | "audio" | "document" | "video".
    public let kind: String
    public let mimeType: String
    public let sha256: String
    public let originalFilename: String?
    /// "user_supplied" | "tool_result" | "model_generated" |
    /// "compressed_reference".
    public let roleHint: String
    public let sizeBytes: Int64

    public var id: String { fileID }

    public init(
        fileID: String,
        kind: String,
        mimeType: String,
        sha256: String,
        originalFilename: String?,
        roleHint: String,
        sizeBytes: Int64
    ) {
        self.fileID = fileID
        self.kind = kind
        self.mimeType = mimeType
        self.sha256 = sha256
        self.originalFilename = originalFilename
        self.roleHint = roleHint
        self.sizeBytes = sizeBytes
    }
}

extension PsmithMessageAttachment {
    init(from p: Psmith_V1_MessageAttachment) {
        self.init(
            fileID: p.fileID,
            kind: p.kind,
            mimeType: p.mimeType,
            sha256: p.sha256,
            originalFilename: p.hasOriginalFilename ? p.originalFilename : nil,
            roleHint: p.roleHint,
            sizeBytes: p.sizeBytes
        )
    }
}

extension PsmithMessage {
    init(from p: Psmith_V1_Message) {
        self.init(
            id: p.id,
            contextID: p.contextID,
            parentID: p.hasParentID ? p.parentID : nil,
            role: PsmithMessageRole(from: p.role),
            content: p.content,
            // The server always populates display_content via
            // `applyDisplay` — equal to content when no
            // DisplayTransformer ran, or the transformed result
            // otherwise. An empty string here means "transform
            // ran and stripped everything" (e.g. basic_grounding
            // on an image-only user message), NOT "no transform"
            // — collapsing empty → nil here would make the row
            // fall back to raw `content`, exposing the
            // <grounding>…</grounding> wrapper in the bubble.
            displayContent: p.displayContent,
            siblingCount: p.siblingCount,
            providerID: p.hasProviderID ? p.providerID : nil,
            modelID: p.hasModelID ? p.modelID : nil,
            usage: p.hasUsage ? PsmithMessageUsage(from: p.usage) : nil,
            editedAt: p.hasEditedAt ? p.editedAt.date : nil,
            errorText: p.hasErrorText ? p.errorText : nil,
            thinkingRenderedText: p.hasThinkingRenderedText && !p.thinkingRenderedText.isEmpty
                ? p.thinkingRenderedText
                : nil,
            thinkingDurationMs: p.hasThinkingDurationMs ? p.thinkingDurationMs : nil,
            toolCalls: p.toolCalls.map(PsmithToolCall.init(from:)),
            finishReason: p.hasFinishReason && !p.finishReason.isEmpty ? p.finishReason : nil,
            createdAt: p.hasCreatedAt ? p.createdAt.date : Date(timeIntervalSince1970: 0),
            attachments: p.attachments.map(PsmithMessageAttachment.init(from:)),
            uiFragments: p.uiFragments.map(PsmithUIFragment.init(from:)),
            isWelcome: p.isWelcome,
            persona: p.hasPersona && !p.persona.isEmpty ? p.persona : nil,
            personaIndex: p.hasPersonaIndex ? Int(p.personaIndex) : nil
        )
    }
}

public enum PsmithCompressionMode: Sendable, Hashable, Codable {
    case unspecified
    case replace
    case append

    func toProto() -> Psmith_V1_CompressionMode {
        switch self {
        case .unspecified: return .unspecified
        case .replace:     return .replace
        case .append:      return .append
        }
    }
}

public struct PsmithProfileDefaults: Sendable, Hashable, Codable {
    public var defaultProviderID: String?
    public var defaultModelID: String?
    public var includeThinkingInHistory: Bool?
    /// Per-profile default CallSettings. Sparse — any unset field falls
    /// through to the model / provider layers below in the resolution
    /// chain. Profile-level settings can also be inherited from a parent
    /// profile via the existing `parent_profile_id` chain.
    public var callSettings: PsmithCallSettings?

    public init(
        defaultProviderID: String? = nil,
        defaultModelID: String? = nil,
        includeThinkingInHistory: Bool? = nil,
        callSettings: PsmithCallSettings? = nil
    ) {
        self.defaultProviderID = defaultProviderID
        self.defaultModelID = defaultModelID
        self.includeThinkingInHistory = includeThinkingInHistory
        self.callSettings = callSettings
    }

    public var isEmpty: Bool {
        defaultProviderID == nil
            && defaultModelID == nil
            && includeThinkingInHistory == nil
            && (callSettings?.isEmpty ?? true)
    }
}

/// Sentinel naming a non-server title generator. v1 case is on-device
/// generation via Apple's FoundationModels framework on macOS 26+.
public enum PsmithTitleProviderKind {
    /// Wire string for `title_provider_kind = "apple_foundation"`. Surfacing
    /// this as a constant rather than a raw string avoids typos at every
    /// call site that switches on it.
    public static let appleFoundation = "apple_foundation"
}

public struct PsmithProfile: Sendable, Hashable, Identifiable, Codable {
    public let id: String
    public let name: String
    public let description: String
    public let parentOnly: Bool
    public var favorite: Bool
    /// At most one profile per user. New conversations start with it
    /// directly, skipping the profile chooser.
    public let isDefault: Bool
    public let parentProfileID: String?
    public let systemMessage: String?
    public let defaultUserMessage: String?
    public let compressionGuide: String?
    public let compressionMode: PsmithCompressionMode?
    public let compressionProviderID: String?
    public let compressionModelID: String?
    public let defaultSettings: PsmithProfileDefaults?
    public let titleProviderID: String?
    public let titleModelID: String?
    public let titleGuide: String?
    /// Sentinel for non-server title generation (e.g.
    /// `PsmithTitleProviderKind.appleFoundation`). When set, the server
    /// skips its cloud title call and the client owns title generation.
    public let titleProviderKind: String?
    public let createdAt: Date?
    public let updatedAt: Date?
    /// Union of model capability requirements declared by every plugin in this
    /// profile's effective pipeline (with parent-chain inheritance applied).
    /// DERIVED — recomputed server-side on every read; clients filter the
    /// model picker by this. Nil when the profile has no plugins or none of
    /// them require anything.
    public let requiredModelCapabilities: PsmithModelCapabilities?
    /// Optional opening assistant message. Snapshot-inserted as a real
    /// `messages` row at conversation-create time (role=assistant,
    /// is_welcome=true); included in wire history sent to the LLM so the
    /// model knows what greeting it opened with. Nil = no welcome.
    public let welcomeMessage: String?

    public init(
        id: String,
        name: String,
        description: String = "",
        parentOnly: Bool = false,
        favorite: Bool = false,
        isDefault: Bool = false,
        parentProfileID: String? = nil,
        systemMessage: String? = nil,
        defaultUserMessage: String? = nil,
        compressionGuide: String? = nil,
        compressionMode: PsmithCompressionMode? = nil,
        compressionProviderID: String? = nil,
        compressionModelID: String? = nil,
        defaultSettings: PsmithProfileDefaults? = nil,
        titleProviderID: String? = nil,
        titleModelID: String? = nil,
        titleGuide: String? = nil,
        titleProviderKind: String? = nil,
        createdAt: Date? = nil,
        updatedAt: Date? = nil,
        requiredModelCapabilities: PsmithModelCapabilities? = nil,
        welcomeMessage: String? = nil
    ) {
        self.id = id
        self.name = name
        self.description = description
        self.parentOnly = parentOnly
        self.favorite = favorite
        self.isDefault = isDefault
        self.parentProfileID = parentProfileID
        self.systemMessage = systemMessage
        self.defaultUserMessage = defaultUserMessage
        self.compressionGuide = compressionGuide
        self.compressionMode = compressionMode
        self.compressionProviderID = compressionProviderID
        self.compressionModelID = compressionModelID
        self.defaultSettings = defaultSettings
        self.titleProviderID = titleProviderID
        self.titleModelID = titleModelID
        self.titleGuide = titleGuide
        self.titleProviderKind = titleProviderKind
        self.createdAt = createdAt
        self.updatedAt = updatedAt
        self.requiredModelCapabilities = requiredModelCapabilities
        self.welcomeMessage = welcomeMessage
    }
}

extension PsmithProfile {
    init(from p: Psmith_V1_Profile) {
        let mode: PsmithCompressionMode? = p.hasCompressionMode
            ? {
                switch p.compressionMode {
                case .replace: return .replace
                case .append:  return .append
                default:       return .unspecified
                }
            }()
            : nil
        let defaults: PsmithProfileDefaults? = p.hasDefaultSettings
            ? PsmithProfileDefaults(
                defaultProviderID:        p.defaultSettings.hasDefaultProviderID ? p.defaultSettings.defaultProviderID : nil,
                defaultModelID:           p.defaultSettings.hasDefaultModelID    ? p.defaultSettings.defaultModelID    : nil,
                includeThinkingInHistory: p.defaultSettings.hasIncludeThinkingInHistory ? p.defaultSettings.includeThinkingInHistory : nil,
                callSettings:             p.defaultSettings.hasCallSettings ? PsmithCallSettings(from: p.defaultSettings.callSettings) : nil
            )
            : nil
        self.init(
            id: p.id,
            name: p.name,
            description: p.description_p,
            parentOnly: p.parentOnly,
            favorite: p.favorite,
            isDefault: p.isDefault,
            parentProfileID:       p.hasParentProfileID       ? p.parentProfileID       : nil,
            systemMessage:         p.hasSystemMessage         ? p.systemMessage         : nil,
            defaultUserMessage:    p.hasDefaultUserMessage    ? p.defaultUserMessage    : nil,
            compressionGuide:      p.hasCompressionGuide      ? p.compressionGuide      : nil,
            compressionMode:       mode,
            compressionProviderID: p.hasCompressionProviderID ? p.compressionProviderID : nil,
            compressionModelID:    p.hasCompressionModelID    ? p.compressionModelID    : nil,
            defaultSettings:       defaults,
            titleProviderID:       p.hasTitleProviderID       ? p.titleProviderID       : nil,
            titleModelID:          p.hasTitleModelID          ? p.titleModelID          : nil,
            titleGuide:            p.hasTitleGuide            ? p.titleGuide            : nil,
            titleProviderKind:     p.hasTitleProviderKind     ? p.titleProviderKind     : nil,
            createdAt:             p.hasCreatedAt ? p.createdAt.date : nil,
            updatedAt:             p.hasUpdatedAt ? p.updatedAt.date : nil,
            requiredModelCapabilities: p.hasRequiredModelCapabilities
                ? PsmithModelCapabilities(from: p.requiredModelCapabilities)
                : nil,
            welcomeMessage:        p.hasWelcomeMessage ? p.welcomeMessage : nil
        )
    }
}

import SwiftProtobuf

extension Google_Protobuf_Timestamp {
    var date: Date {
        Date(timeIntervalSince1970: TimeInterval(seconds) + TimeInterval(nanos) / 1_000_000_000)
    }
}
