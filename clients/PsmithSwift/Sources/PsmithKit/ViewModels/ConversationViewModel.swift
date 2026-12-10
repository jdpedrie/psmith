import Foundation
import os.log

/// Breadcrumbs for the on-device/cloud title decision — the skip
/// paths are silent by design and were once undiagnosable.
private let titleLog = Logger(subsystem: "dev.jdpedrie.psmith", category: "Titles")
import Observation
#if canImport(UniformTypeIdentifiers)
import UniformTypeIdentifiers
#endif

/// Per-conversation orchestration: messages, send + stream, compaction,
/// context switching, message edits, model selection.
/// Reusable across macOS / iOS.
@Observable
@MainActor
public final class ConversationViewModel {
    /// Latest snapshot of the conversation row. Refreshed by `load()`
    /// so fields the server can mutate post-open (title, settings,
    /// streamingComponents resolved from the pipeline) reflect current
    /// state without forcing the user to close + reopen the chat.
    /// Read-only externally — mutate via `load()` (or the targeted
    /// setters that already update specific fields).
    public private(set) var conversation: PsmithConversation
    private let client: PsmithClient
    /// App-lifetime owner of active stream subscriptions. Passed in so
    /// the view model can register newly-started runs + observe state
    /// without owning the subscriber task itself.
    private let hub: StreamHub
    /// Optional app-wide outbound queue. When provided, sends that
    /// can't reach the server route through it instead of failing.
    /// Kept optional so test harnesses + alt callers stay simple.
    private let outboundQueue: OutboundQueue?
    /// Read-only handle to the connectivity monitor. Used to decide
    /// at send time whether to try the RPC or skip straight to
    /// queueing. Optional for the same test-harness reason.
    private let connectivity: ConnectivityMonitor?
    private let onTerminal: @MainActor () async -> Void
    /// Fires after a successful assistant turn lands in `messages`. The
    /// app uses it to drive side effects that depend on completed turns
    /// (Mac notification when window isn't focused, future iOS push
    /// registration etc). Skipped on errored / cancelled runs — those
    /// already surface inline as failed-message rows. Optional so test
    /// fixtures can omit it.
    public typealias AssistantTurnCompleteHandler = @MainActor (
        _ conversationID: String,
        _ conversationTitle: String?,
        _ assistantMessageID: String,
        _ preview: String
    ) -> Void
    private let onAssistantTurnComplete: AssistantTurnCompleteHandler?
    /// Optional client-side title generator. When the conversation's profile
    /// resolves to `title_provider_kind == "apple_foundation"`, the server
    /// skips its cloud title call and this generator runs locally instead.
    /// Nil on platforms that don't ship a local implementation — the kind
    /// sentinel is then a no-op and titles stay blank until the user renames.
    private let localTitler: LocalTitler?

    /// Tracks whether `maybeGenerateLocalTitle` has fired for this
    /// conversation in the current view-model lifetime. Each
    /// ConversationViewModel is recreated when the user navigates away and
    /// back (see ConversationView's `task(id: conversation.id)`), so this
    /// resets cleanly on context-change. Idempotent across in-flight calls
    /// — we only fire once per open.
    private var localTitleAttempted = false

    /// Snapshot of the profile cache (keyed by id) used by
    /// `maybeGenerateLocalTitle` to walk the parent chain. Populated by
    /// ConversationView after the conversation loads; refreshed when the
    /// user navigates back to a conversation.
    public var localTitleProfilesByID: [String: PsmithProfile] = [:]

    // Load state
    public var activeContext: PsmithContext?
    public var messages: [PsmithMessage] = []
    /// Panel-bearing plugins active on this conversation. Populated by
    /// `loadPanels`; empty until then and after a failure, since a panel menu
    /// is an affordance rather than something the composer depends on.
    public internal(set) var availablePanels: [PsmithPluginType] = []

    public var loadError: String?
    public var loading = false

    // Send state
    /// The composer's text. The screens write it to `DraftStore` as it
    /// changes; the view model only restores it, so a test that sets a
    /// draft on a fixture id doesn't leave it for the next one.
    public var draft: String = ""
    public var sending = false

    /// Pending image attachments — already uploaded to the server,
    /// not yet bound to a message. Cleared on successful send (the
    /// ids ride on the SendMessage RPC and turn into
    /// message_attachments rows server-side) and on conversation
    /// switch / unmount. View layer shows these as a chip strip
    /// above the composer with an inline thumbnail per chip.
    public var pendingAttachments: [PendingAttachment] = []
    /// True while a picker has handed us bytes and we're running
    /// the preprocessing + UploadFile RPC. The composer can render
    /// a spinner / disable Send while this is non-empty.
    public var attachmentUploadCount: Int = 0

    /// Optimistic user message text shown before the RPC returns.
    public var pendingUserText: String?

    // MARK: - Harness constraints
    //
    // A conversation that a stateful harness has answered in is committed to
    // that provider: the harness owns the transcript, so there is nothing to
    // hand a different backend. Three things follow, and they are computed
    // here rather than in each client so Mac, iOS and web cannot drift on
    // what the rules are.
    //
    // The server enforces every one of these regardless. These properties
    // exist to stop the user hitting an error they had no way to predict, not
    // to be the enforcement.

    /// The conversation's commitment, or nil if it has none.
    ///
    /// Also nil before the first successful `load()`, because only the detail
    /// read carries it. Everything below treats nil as unconstrained, which is
    /// the right way round: the server still refuses, so the cost of guessing
    /// wrong is one clear error instead of a control that lies.
    public var harness: PsmithHarnessBinding? { conversation.harness }

    /// False when this conversation's provider cannot receive attachments.
    public var canAttachFiles: Bool {
        guard let harness else { return true }
        return harness.acceptsAttachments
    }

    /// False once the conversation is bound. The provider is fixed for good.
    public var canChangeProvider: Bool { harness == nil }

    /// True when the system prompt was pinned at session start and editing the
    /// profile will not reach this conversation.
    public var systemPromptIsFrozen: Bool { harness?.systemPromptFrozen ?? false }

    /// The models a bound conversation may still pick between: same provider,
    /// different model. Unbound conversations get the full list.
    ///
    /// Model changes within one provider are allowed on purpose. The handle
    /// encodes the model, so the next turn opens against the new one, and both
    /// harnesses accept that.
    public var selectableModels: [PsmithUserModel] {
        guard let harness else { return availableModels }
        return availableModels.filter { $0.providerID == harness.providerID }
    }

    /// One line to render beside whatever is disabled. Nil when nothing is.
    public var harnessNotice: String? { harness?.explanation }

    /// Shown when someone attaches anyway, by paste or drag.
    var attachmentRefusalMessage: String {
        guard let harness else { return "This conversation cannot take attachments." }
        return "\(harness.providerLabel) cannot receive attachments. Send the text on its own, or paste the relevant part into the message."
    }

    // MARK: - Streaming state (read-through to `StreamHub`)
    //
    // The active stream's accumulated text / thinking / tool calls /
    // sequence cursor live on `AppModel.streamHub` so they survive the
    // view-model being torn down (user leaves the chat, comes back).
    // These computed properties forward reads — SwiftUI's `@Observable`
    // tracks the nested access into `hub.streams[conversation.id]`, so
    // chunk-driven updates propagate to the View tree automatically.
    // What isn't chunk-driven (`isStreaming`, `isCompacting`,
    // `streamRunID`) reads `hub.statuses`, which a text chunk leaves
    // alone: every transcript row reads those.

    public var streamingText: String {
        hub.streams[conversation.id]?.streamingText ?? ""
    }
    public var streamRunID: String? {
        hub.statuses[conversation.id]?.runID
    }
    public var streamingThinking: String {
        hub.streams[conversation.id]?.streamingThinking ?? ""
    }
    public var streamingThinkingStartedAt: Date? {
        hub.streams[conversation.id]?.streamingThinkingStartedAt
    }
    public var streamingThinkingFinishedAt: Date? {
        hub.streams[conversation.id]?.streamingThinkingFinishedAt
    }

    /// Open/closed state for the live streaming row's thinking disclosure.
    /// Owned by the view-model (rather than @State inside the disclosure)
    /// so a click during the live stream can carry forward to the
    /// materialised MessageRow at terminal time without the disclosure
    /// snapping shut on the StreamingRow → MessageRow view-tree swap.
    public var streamingThinkingExpanded: Bool = false

    /// The live reply's thinking, folded away by the user while the model
    /// is still thinking. Clients that show thinking as it arrives read
    /// this; it lasts for the one reply.
    public var liveThinkingFolded: Bool = false

    /// Open/closed state for thinking disclosures on historical messages,
    /// keyed by message id. A `Set` of "currently expanded ids" is the
    /// minimal shape — absence == collapsed (the common case). Persisted
    /// across `load()` calls so reloading the conversation doesn't snap
    /// every disclosure shut.
    public var expandedThinkingMessageIDs: Set<String> = []

    /// Tool calls captured on the active stream, ordered by start time.
    /// Mirrored from `hub.streams[conversation.id]?.streamingToolCalls`.
    public var streamingToolCalls: [LiveToolCall] {
        hub.streams[conversation.id]?.streamingToolCalls ?? []
    }

    /// Open/closed state for tool-call disclosures on historical messages,
    /// keyed by `"\(messageID):\(toolCallIndex)"` to disambiguate when a
    /// single message carries multiple calls and Gemini's synthetic
    /// per-round id resets cause id collisions.
    public var expandedToolCallKeys: Set<String> = []

    /// Open/closed state for tool-call disclosures on the LIVE stream
    /// (StreamingRow), keyed by the call's id. Distinct from
    /// `expandedToolCallKeys` because live calls don't have a parent
    /// message id yet; the stream owns the id directly until terminal.
    /// Carries over across re-renders so a mid-stream expansion stays
    /// open as new chunks arrive. Views construct a Binding<Bool> off
    /// this set inline at the call site (this VM stays SwiftUI-free so
    /// it can compile on platforms without UIKit/AppKit).
    public var expandedLiveToolCallIDs: Set<String> = []

    /// Per-message expansion state for system + context message bubbles.
    /// Default behaviour for those roles is collapsed (the bubble shows
    /// just a header strip with the role + first line of the content);
    /// set membership flips it open. Distinct from
    /// `expandedThinkingMessageIDs` so a user expanding the system
    /// message doesn't also affect any thinking disclosure on the same
    /// message — the two states are independent.
    public var expandedHeaderMessageIDs: Set<String> = []

    // Compact state — `isCompacting` is computed from the hub so an
    // active compression stream survives the view-model's lifecycle.
    public var isCompacting: Bool {
        hub.statuses[conversation.id]?.purpose == .compression
    }
    public var compactError: String?
    /// When true, the conversation pane swaps the message scroll for a
    /// full Compact page (per the "no popups" rule). The page lets the
    /// user edit the compression prompt and pick a model per-invocation
    /// before kicking off compaction. Replaces the old confirmation dialog.
    public var showingCompactView: Bool = false
    /// Editable per-call compression prompt. Pre-populated from the
    /// resolved profile's `compressionGuide` when the Compact page opens
    /// (via `prepareCompactView`). Edits don't persist to the profile.
    public var compactPromptDraft: String = ""
    /// Per-call compression provider/model selection. Pre-populated from
    /// the resolved profile when the Compact page opens; user can pick
    /// any other enabled (provider, model) pair. Forwarded as overrides
    /// on the Compact RPC.
    public var compactProviderID: String?
    public var compactModelID: String?
    /// Tracks `prepareCompactView` lifecycle so the page can render a
    /// loading indicator while the resolved profile is being fetched.
    public var preparingCompactView = false

    // Edit state
    public var editingMessage: PsmithMessage?

    /// Message whose body is in text-selection mode (Mac): the row
    /// swaps its markdown for a native text view so any range selects
    /// and ⌘C copies it. Hoisted here rather than kept as row state so
    /// it survives the transcript's lazy row recycling and so one row
    /// is in the mode at a time; rows clear it when an edit starts.
    public var selectingTextMessageID: String?

    /// Message whose long-press action menu is showing (iOS). Hoisted
    /// here like `editingMessage` so the row that triggers it and the
    /// overlay that renders it don't need a binding path through the
    /// transcript stack. The overlay is custom (not `.contextMenu`):
    /// the system menu's lift portal re-hosts the row outside the
    /// inverted transcript's flip and renders it upside down for the
    /// duration of the lift. Pure presentation signal; not persisted.
    public var actionMenuMessage: PsmithMessage?

    // Context switcher
    public var contexts: [PsmithContext] = []
    /// When true, the conversation pane swaps the message scroll for a
    /// full context-list view (per the "no popups" rule). Toggled from the
    /// title menu's "View contexts…" entry.
    public var showingContextList: Bool = false
    /// Set by `promoteCompaction` after a successful promote-and-
    /// activate. The view layer reads this to mint a toast ("Switched
    /// to new context after compression") and clears it back to nil
    /// after the toast renders. Pure presentation signal; not
    /// persisted.
    public var lastPromotedContextID: String?

    // Settings page
    /// When true, the conversation pane swaps the message scroll for the
    /// in-conversation Settings page (Compact / Contexts / Settings share
    /// the same page-replaces-pane pattern).
    public var showingSettingsView: Bool = false
    /// Editable conversation-level CallSettings draft. Mutations here are
    /// pushed to the server via `saveCallSettings()` on dismiss.
    public var conversationCallSettingsDraft: PsmithCallSettings = PsmithCallSettings()
    /// Snapshot of the resolved-from-below CallSettings (model + profile)
    /// used by the form's "Inherit (X)" mute previews. Loaded by
    /// `prepareSettingsView()`.
    public var resolvedCallSettings: PsmithCallSettings?
    /// Tracks the resolved profile so the form can pick the correct driver
    /// extension block (anthropic / openai / google) based on the
    /// effective default model. Loaded by `prepareSettingsView()`.
    public var settingsResolvedProfile: PsmithProfile?
    public var preparingSettingsView = false
    /// Set when `prepareSettingsView` couldn't read the live row. The
    /// draft is then stale (or empty) rather than the conversation's
    /// settings, and saving it on the way out would overwrite them.
    private var settingsPrepareFailed = false
    /// `conversationPluginOverrides` reflects the server. Until it does,
    /// an empty list means "unknown", and SetConversationPlugins is an
    /// atomic replace: a write built from it would delete every override
    /// the conversation really has.
    public private(set) var pluginOverridesLoaded = false
    /// Why the settings screen couldn't load or save. Separate from
    /// `loadError`, which renders on the transcript, not on settings.
    public var settingsError: String?

    /// Merged pipeline (profile chain + conversation overrides, with
    /// `disabled` subtracts already applied). What's actually running for
    /// this conversation right now. Refreshed by `prepareSettingsView()`
    /// and after any plugin override mutation.
    public var resolvedPluginPipeline: [PsmithResolvedPipelineEntry] = []
    /// Literal conversation-level plugin overrides (NOT the merged view).
    /// Each entry either replaces an inherited same-name plugin's config
    /// or, when `disabled == true`, subtracts the inherited plugin from
    /// this conversation's resolved pipeline.
    public var conversationPluginOverrides: [PsmithConversationPlugin] = []
    /// Registered plugin types — used to render display names + look up
    /// config field schemas in the Plugins tab.
    public var registeredPluginTypes: [PsmithPluginType] = []

    // Model switcher
    public var availableModels: [PsmithUserModel] = []
    public var providerLabels: [String: String] = [:]
    /// Provider driver type keyed by provider ID — e.g. "anthropic" /
    /// "openai-compatible" / "google". Populated by `loadAvailableModels`.
    /// Used by views to decide which CallSettings extension block to render
    /// and to compute cache-savings discount factors.
    public var providerTypes: [String: String] = [:]
    /// The preset each openai-compatible provider is drawn as
    /// (`PsmithUserModelProvider.markPresetID`): its own, or the one its
    /// endpoint or catalog id belongs to. Native drivers and custom
    /// endpoints nobody recognises have no entry; the type alone finds a
    /// native driver's logo. Feeds `ProviderLogo.slug(type:presetID:)`.
    public var providerPresetIDs: [String: String] = [:]
    /// Provider-level default CallSettings keyed by provider ID — the
    /// bottom layer of the resolution chain. Populated by
    /// `loadAvailableModels`; used by `prepareSettingsView` so the
    /// settings form's inherit-preview matches what the server will
    /// actually resolve at SendMessage time.
    public var providerDefaultSettings: [String: PsmithCallSettings] = [:]
    public var selectedProviderID: String?
    public var selectedModelID: String?
    /// The selection above came from the profile chain's default, not
    /// from the conversation (its settings or its last assistant turn).
    public private(set) var selectionIsInferredDefault = false
    /// Active profile's resolved required model capabilities. Populated by
    /// `loadAvailableModels` from a fresh GetProfile call. Drives the model
    /// picker's capability filter — models lacking required caps render
    /// disabled with a "needs: …" caption. Nil when the profile has no
    /// requirements (typical for plugin-free profiles).
    public var activeProfileRequiredCapabilities: PsmithModelCapabilities?
    /// Message IDs whose welcome-reveal animation has already played in
    /// this app session. Views consult this to decide between the
    /// progressive `WelcomeReveal` view (first render) and the plain
    /// `MarkdownText` (subsequent renders). Cleared only on app
    /// relaunch so navigating away and back doesn't replay the reveal.
    public var welcomePlayed: Set<String> = []

    // Conversation model picker page (page-replaces-pane pattern,
    // sibling to Compact / Contexts / Settings). When true, the
    // conversation pane swaps the message scroll for a model-picker
    // surface that lists available models grouped by provider with the
    // same metadata strip as the providers Settings page.
    public var showingModelPicker: Bool = false

    // Token count (advisory; nil when unavailable)
    public var tokenCount: Int32?
    public var contextWindow: Int32?

    /// Tokens the next request will carry: the server's count when it
    /// has one, else the last reply's prompt plus its own output (the
    /// next prompt contains both).
    public var contextTokens: Int32? {
        if let tokenCount { return tokenCount }
        guard let u = messages.last(where: { $0.role == .assistant && $0.usage != nil })?.usage,
              let input = u.inputTokens else { return nil }
        let cached = u.cacheReadTokens ?? 0
        // Some providers count cached tokens inside input, some apart.
        let prompt = cached > input ? input + cached : input
        return prompt + (u.outputTokens ?? 0)
    }

    public func contextWarning(threshold: Int32) -> ContextWarning? {
        ContextWarning.evaluate(tokens: contextTokens, threshold: threshold, window: contextWindow)
    }

    /// The context meter's reading against the user's warning level
    /// (`PsmithUserPreferences.contextWarningTokens`; 0 means none set).
    public func contextMeter(warningLevel: Int32) -> ContextMeter {
        ContextMeter.evaluate(tokens: contextTokens, warningLevel: warningLevel)
    }

    // MARK: Cost forecast

    /// The server's prediction for the next message's input cost, for
    /// the selected model. Nil while a reply is streaming (the figure
    /// describes a history that is about to change), before the first
    /// fetch, and when the server has nothing to price.
    public var costForecast: CostForecast? {
        isStreaming || sending ? nil : fetchedCostForecast
    }

    /// What the composer shows at `date`, or nil for nothing.
    public func costWarning(at date: Date = Date()) -> CostWarning? {
        costForecast?.warning(at: date)
    }

    /// When `costWarning(at:)` next changes its answer without any new
    /// fetch: the moment the provider cache is predicted to expire.
    /// Nil when it will not. Views schedule one re-render for it.
    public func costWarningNextChange(after date: Date = Date()) -> Date? {
        costForecast?.nextChange(after: date)
    }

    private var fetchedCostForecast: CostForecast?
    private var costForecastGeneration = 0

    /// Refetches the forecast for the selected model. Runs on load,
    /// after every terminal, on a model switch, and after edits and
    /// deletes. A failure keeps nothing: a stale figure is worse than
    /// no figure, and the next refresh retries.
    public func refreshCostForecast() async {
        guard !isDraft else {
            fetchedCostForecast = nil
            return
        }
        costForecastGeneration += 1
        let generation = costForecastGeneration
        let result = try? await client.conversations.costForecast(
            conversationID: conversation.id,
            providerID: selectedProviderID,
            modelID: selectedModelID
        )
        // A model switch mid-flight starts a newer fetch; only the
        // newest answer describes the current selection.
        guard generation == costForecastGeneration else { return }
        fetchedCostForecast = result ?? nil
    }

    // MARK: Computed

    /// Total spend across every context in this conversation, summed from
    /// the per-context aggregate the server stamps on `PsmithContext.cumulativeCostUsd`.
    /// Surfaces in the title bar so the user sees lifetime conversation cost
    /// regardless of which context is active.
    public var conversationCost: Double {
        contexts.map(\.cumulativeCostUsd).reduce(0, +)
    }

    /// Stable per-context ordinal — oldest = 1, newest = N — derived from
    /// creation order. Used as the fallback "Context N" label when a context
    /// has no title, so the contexts page, navigation subtitle, and parent
    /// references all agree on the same number.
    public func contextNumber(for id: String) -> Int? {
        let asc = contexts.sorted { $0.createdAt < $1.createdAt }
        guard let idx = asc.firstIndex(where: { $0.id == id }) else { return nil }
        return idx + 1
    }

    public var costToDate: Double {
        messages.compactMap(\.totalCostUsd).reduce(0, +)
    }

    public var hasPendingCompression: Bool {
        pendingCompressionSummary != nil
    }

    /// The clean (non-errored) compression summary awaiting the user's
    /// promote-or-delete decision, if any. Errored compression_summary
    /// messages are first-class history entries, NOT pending work — the
    /// user retries by deleting the failed summary or kicking off a
    /// fresh compaction. Only clean summaries gate the conversation;
    /// the clients swap the composer for the review bar while this is
    /// non-nil (the server rejects sends and compacts in that state
    /// anyway — this is the UI reflecting the contract, not enforcing
    /// it). A summary that already started a context (one whose parent is
    /// this context) is history, not pending: switching back to the old
    /// context shows its transcript and takes sends.
    public var pendingCompressionSummary: PsmithMessage? {
        if let active = activeContext?.id, contexts.contains(where: { $0.parentContextID == active }) {
            return nil
        }
        return messages.last(where: { $0.role == .compressionSummary && $0.errorText == nil })
    }

    public var isStreaming: Bool {
        hub.statuses[conversation.id]?.purpose == .assistantResponse
    }

    /// Provider + model from the most recent assistant message — used for
    /// CountContextTokens. Nil when no assistant message exists yet.
    private var tokenCountTarget: (providerID: String, modelID: String)? {
        for msg in messages.reversed() where msg.role == .assistant {
            if let p = msg.providerID, let m = msg.modelID {
                return (p, m)
            }
        }
        return nil
    }

    public init(
        conversation: PsmithConversation,
        client: PsmithClient,
        hub: StreamHub,
        outboundQueue: OutboundQueue? = nil,
        connectivity: ConnectivityMonitor? = nil,
        onTerminal: @MainActor @escaping () async -> Void,
        onAssistantTurnComplete: AssistantTurnCompleteHandler? = nil,
        localTitler: LocalTitler? = nil
    ) {
        self.conversation = conversation
        self.client = client
        self.hub = hub
        self.outboundQueue = outboundQueue
        self.connectivity = connectivity
        self.onTerminal = onTerminal
        self.onAssistantTurnComplete = onAssistantTurnComplete
        self.localTitler = localTitler
        // Restore any unsent composer text from a previous visit.
        // Init-time so the field is populated before the first
        // render frame — no flicker between empty and restored.
        if let saved = DraftStore.load(conversationID: conversation.id) {
            self.draft = saved
        }
        if !conversation.id.isEmpty {
            attachToHub()
        }
    }

    private func attachToHub() {
        // Register this view as the terminal listener for our
        // conversation. Replaces any earlier registration (e.g. if the
        // user thrashes between the same conversation rapidly). Hub
        // already-active streams remain subscribing; on terminal the
        // hub fires this callback.
        hub.attach(conversationID: conversation.id) { [weak self] run in
            await self?.handleStreamTerminal(run)
        }
        // Server-push change observer: a ConversationChanged account
        // event for THIS conversation (mutated from another client, or
        // an echo of our own mutation) runs the cheap staleness check.
        hub.attachChangeObserver(conversationID: conversation.id) { [weak self] in
            await self?.refreshIfStale()
        }
    }

    // MARK: Draft (a new conversation not yet on the server)

    /// A view model for a conversation that doesn't exist yet. The
    /// screen behaves like a conversation (composer, model picker,
    /// attachments) over a preview of the chosen profile's seed rows;
    /// the first `send()` creates the conversation on the server and
    /// the same view model carries on as that conversation. Nothing is
    /// written until then, so backing out of a new chat leaves no empty
    /// conversation behind.
    public static func draft(
        client: PsmithClient,
        hub: StreamHub,
        outboundQueue: OutboundQueue? = nil,
        connectivity: ConnectivityMonitor? = nil,
        onTerminal: @MainActor @escaping () async -> Void,
        onAssistantTurnComplete: AssistantTurnCompleteHandler? = nil,
        localTitler: LocalTitler? = nil
    ) -> ConversationViewModel {
        ConversationViewModel(
            conversation: draftPlaceholder(profileID: ""),
            client: client,
            hub: hub,
            outboundQueue: outboundQueue,
            connectivity: connectivity,
            onTerminal: onTerminal,
            onAssistantTurnComplete: onAssistantTurnComplete,
            localTitler: localTitler
        )
    }

    private static func draftPlaceholder(profileID: String) -> PsmithConversation {
        PsmithConversation(
            id: "",
            profileID: profileID,
            title: nil,
            activeContextID: "",
            ownerUserID: "",
            createdAt: Date(),
            updatedAt: Date()
        )
    }

    /// True until the first send creates the conversation.
    public var isDraft: Bool { conversation.id.isEmpty }

    /// The profile a draft will be created with; nil until one is
    /// chosen (no default profile set), which blocks sending.
    public private(set) var draftProfile: PsmithProfile?

    /// The create RPC of a first send is in flight.
    public private(set) var creatingConversation = false

    /// Fired once, when the first send has created the conversation, so
    /// the host can list it before its first reply arrives.
    public var onConversationCreated: (@MainActor (PsmithConversation) -> Void)?

    /// Picks the profile a draft will start from and previews what
    /// creating it will seed: the system message, the default user
    /// message (as a context row) and the welcome, as the server snapshots them from the
    /// resolved chain. The model chip moves to the profile's default;
    /// an earlier pick is dropped with the rest of the old profile.
    public func chooseDraftProfile(_ profile: PsmithProfile) async {
        guard isDraft else { return }
        draftProfile = profile
        conversation = Self.draftPlaceholder(profileID: profile.id)
        messages = []
        selectedProviderID = nil
        selectedModelID = nil
        selectionIsInferredDefault = false
        loadError = nil
        let resolved = try? await client.profiles.get(id: profile.id, resolve: true).1
        // A quicker second tap has already replaced this profile.
        guard draftProfile?.id == profile.id else { return }
        if let resolved {
            messages = Self.seedPreview(for: resolved)
        }
        await loadAvailableModels()
    }

    /// Placeholder rows matching what CreateConversation will insert.
    /// Their ids are local; `load()` swaps in the real rows after
    /// create.
    static func seedPreview(for profile: PsmithProfile) -> [PsmithMessage] {
        var rows: [PsmithMessage] = []
        func add(_ role: PsmithMessageRole, _ text: String?, welcome: Bool = false) {
            guard let text, !text.isEmpty else { return }
            rows.append(PsmithMessage(
                id: "draft-seed-\(rows.count)",
                contextID: "",
                parentID: rows.last?.id,
                role: role,
                content: text,
                createdAt: Date(),
                isWelcome: welcome
            ))
        }
        add(.system, profile.systemMessage)
        // The server seeds the profile's default user message as a
        // context row, not a user turn.
        add(.context, profile.defaultUserMessage)
        add(.assistant, profile.welcomeMessage, welcome: true)
        return rows
    }

    /// The first send's create step. On failure the draft stays a draft
    /// with the error showing and nothing else changed, so the user can
    /// simply send again.
    private func createFromDraft() async -> Bool {
        guard let profile = draftProfile else { return false }
        // Without a model the send after the create fails, and the
        // conversation would exist with nothing in it.
        guard selectedModelID != nil else {
            loadError = "Pick a model to start this conversation."
            return false
        }
        creatingConversation = true
        defer { creatingConversation = false }
        // Only an explicit pick is written; an inferred default stays
        // unpinned and follows the profile, same as a conversation
        // created any other way.
        var settings: PsmithConversationSettings?
        if !selectionIsInferredDefault,
           let p = selectedProviderID, let m = selectedModelID {
            settings = PsmithConversationSettings(defaultProviderID: p, defaultModelID: m)
        }
        let created: PsmithConversation
        do {
            created = try await client.conversations.create(
                profileID: profile.id,
                title: nil,
                settings: settings
            )
        } catch {
            loadError = PsmithError.display(error)
            return false
        }
        // The welcome already played in the preview; the real row has a
        // new id and mustn't play it again.
        let previewedWelcome = messages.contains { $0.isWelcome }
        conversation = created
        attachToHub()
        onConversationCreated?(created)
        await load()
        if previewedWelcome {
            for m in messages where m.isWelcome { welcomePlayed.insert(m.id) }
        }
        return true
    }

    // MARK: Load

    /// True once the network `load()` has completed at least once.
    /// While false, the transcript may be showing cache-hydrated
    /// content (see `hydrateFromCache`).
    public private(set) var hasLoadedFromServer = false

    /// Push the current in-memory transcript into the offline cache.
    /// Called after every in-place `messages` mutation so the next
    /// entry's hydrateFromCache serves THIS state, not the last full
    /// load's (stale-hydrate was user-visible: re-entry showed an old
    /// transcript until the network load caught up).
    private func persistTranscriptToCache() async {
        guard let ctx = activeContext else { return }
        await client.conversations.cacheTranscript(contextID: ctx.id, messages: messages)
    }

    /// Instant entry hydration: populate the transcript from the
    /// offline cache synchronously-ish (one SwiftData read, no
    /// network) so re-entering a conversation renders immediately;
    /// the network load that follows replaces everything. Skips when
    /// messages are already present (re-entry within a live VM) and
    /// bails if the network beat it — the server result always wins.
    public func hydrateFromCache() async {
        guard messages.isEmpty, !hasLoadedFromServer else { return }
        guard let (conv, ctx) = await client.conversations.cachedGet(id: conversation.id),
              let cached = await client.conversations.cachedMessages(contextID: ctx.id)
        else { return }
        guard !hasLoadedFromServer else { return }
        conversation = conv
        activeContext = ctx
        messages = cached
    }

    /// Bumped by every load() and by every local edit to `messages` that
    /// a load already in flight could undo. A load applies its result
    /// only if no newer load or edit came after it started; otherwise
    /// it read the server before that edit and would put the old rows
    /// back (a summary deleted right after a compression, reappearing).
    private var loadGeneration = 0
    private var loadsInFlight = 0
    /// Test seam: runs between a load's fetch and its apply.
    var loadFetchedHook: (() async -> Void)?

    public func load() async {
        // A draft has no row to load; its preview comes from
        // chooseDraftProfile.
        guard !isDraft else { return }
        loadGeneration += 1
        let generation = loadGeneration
        loadsInFlight += 1
        loading = true
        TranscriptTrace.note(conversation.id, "load start \(TranscriptTrace.rows(messages)) streaming=\(isStreaming) sending=\(sending)")
        defer {
            loadsInFlight -= 1
            loading = loadsInFlight > 0
            hasLoadedFromServer = true
        }
        do {
            let (conv, ctx) = try await client.conversations.get(id: conversation.id)
            let fetched = try await client.conversations.listMessages(contextID: ctx.id)
            if let loadFetchedHook { await loadFetchedHook() }
            guard generation == loadGeneration else {
                TranscriptTrace.note(conversation.id, "load superseded, dropping \(TranscriptTrace.rows(fetched))")
                return
            }
            // Refresh the cached conversation snapshot so server-set
            // fields (title overwrites, settings updates, the
            // streamingComponents the pipeline resolves to right now)
            // propagate into the view without a re-open.
            self.conversation = conv
            self.activeContext = ctx
            self.messages = fetched
            TranscriptTrace.note(conversation.id, "load done \(TranscriptTrace.rows(messages)) serverLeaf=\(ctx.currentLeafMessageID?.suffix(8) ?? "nil")")
            self.loadError = nil
            // Selection priority:
            //   1. conversations.settings.{default_provider_id, default_model_id}
            //      — explicit per-conversation choice persisted to the
            //      server. Stays put across deletes / reloads / branch
            //      switches (the previous behaviour of "default to last
            //      used assistant" silently shifted the selection when
            //      messages were deleted, which the user found annoying).
            //   2. last assistant message in the loaded chain — fallback
            //      for conversations that haven't had an explicit choice
            //      written yet (legacy rows or fresh conversations with
            //      no settings blob).
            //   3. leave the existing selection alone — caller may have
            //      seeded from elsewhere.
            if let s = conv.settings,
               let p = s.defaultProviderID, !p.isEmpty,
               let m = s.defaultModelID, !m.isEmpty {
                selectedProviderID = p
                selectedModelID    = m
                selectionIsInferredDefault = false
            } else if let target = tokenCountTarget {
                selectedProviderID = target.providerID
                selectedModelID    = target.modelID
                selectionIsInferredDefault = false
            }
            // Advisory refreshes (status-strip token count + cost,
            // branch-switcher tree). Concurrent: none depends on
            // another, all are display sugar behind the
            // already-rendered chain. Contexts ride along so the
            // cost chip's per-context aggregate (which spans EVERY
            // branch, not just the visible chain) stays fresh after
            // each terminal.
            async let tokens: Void = refreshTokenCount()
            async let tree: Void = loadTree()
            async let ctxs: Void = loadContexts()
            async let cost: Void = refreshCostForecast()
            _ = await (tokens, tree, ctxs, cost)
        } catch {
            TranscriptTrace.note(conversation.id, "load failed: \(error)")
            self.loadError = PsmithError.display(error)
        }
    }

    /// Cheap server-driven staleness check, run on ConversationChanged
    /// account events and on app foreground/window focus. One
    /// GetConversation round-trip decides whether anything message-
    /// affecting moved; the full chain re-fetch only happens when it
    /// did. This is also the echo suppressor: events fire for this
    /// client's own mutations, and after the local update the check
    /// sees nothing stale and stops at one small RPC.
    ///
    /// Staleness signals, all cheap fields on the conversation/context
    /// rows: the active context changed (compaction promote,
    /// activation), the context's leaf moved off our last message
    /// (sends, terminals, branch switches elsewhere), or the
    /// conversation's coarse mutation stamp moved (edits and deletes
    /// bump it server-side precisely because they move neither).
    public func refreshIfStale() async {
        // A live local stream owns its own update path (in-place
        // terminal append); reloading under it would fight the
        // transcript at its most delicate moment.
        guard !isDraft, !isStreaming, !sending, !loading else { return }
        do {
            let (conv, ctx) = try await client.conversations.get(id: conversation.id)
            let contextChanged = ctx.id != activeContext?.id
            let leafMoved = ctx.currentLeafMessageID != nil
                && ctx.currentLeafMessageID != messages.last?.id
            let stampMoved = conv.updatedAt != conversation.updatedAt
            conversation = conv
            // A load that failed (opened while the server was down)
            // left the transcript on cached rows and an error banner up;
            // an unchanged server row doesn't make those current.
            TranscriptTrace.note(conversation.id, "stale check: context=\(contextChanged) leaf=\(leafMoved) stamp=\(stampMoved) serverLeaf=\(ctx.currentLeafMessageID?.suffix(8) ?? "nil") \(TranscriptTrace.rows(messages))")
            if contextChanged || leafMoved || stampMoved || loadError != nil {
                // load() re-fetches the chain and runs the advisory
                // refreshes (token count, tree, contexts) itself.
                await load()
            } else {
                activeContext = ctx
            }
        } catch {
            // Transient — the next event or focus trigger retries.
        }
    }

    /// Updates the per-conversation provider+model selection and persists
    /// to the server in one shot. Called from the composer's model picker
    /// when the user picks a different model. Optimistically updates
    /// local state, then writes; on failure surfaces via `loadError` and
    /// rolls back to whatever the server returns. Idempotent — picking
    /// the same model is a no-op write.
    public func selectModel(providerID: String, modelID: String) async {
        // Picking the model the chip already shows is still a choice
        // when the chip was only showing the profile default: it pins
        // the conversation to that model.
        guard selectionIsInferredDefault
              || providerID != selectedProviderID
              || modelID != selectedModelID else { return }
        selectionIsInferredDefault = false
        // No row to write yet; createFromDraft carries the pick.
        if isDraft {
            selectedProviderID = providerID
            selectedModelID = modelID
            return
        }
        selectedProviderID = providerID
        selectedModelID = modelID
        // Build the full settings blob (UpdateConversation replaces, doesn't
        // merge). Start from the existing snapshot so we don't accidentally
        // wipe call_settings / include_thinking on a model swap.
        do {
            // Fresh read-modify-write — UpdateConversation replaces the
            // whole settings blob, and the in-memory snapshot races the
            // settings page's save (the view model is recreated when
            // navigating back, and its load() can read the row BEFORE
            // that save commits). Building from the live row means a
            // model pick can never wipe freshly-saved call settings.
            let (live, _) = try await client.conversations.get(id: conversation.id)
            var s = live.settings ?? PsmithConversationSettings()
            s.defaultProviderID = providerID
            s.defaultModelID    = modelID
            let updated = try await client.conversations.updateSettings(
                id: conversation.id,
                settings: s
            )
            // Adopt the server's view so a later saveCallSettings
            // doesn't rebuild from a snapshot that predates this pick.
            conversation = updated
        } catch {
            // Don't roll back the in-memory selection — the user picked it
            // and should be able to continue using it for this turn even
            // if persistence fails. Surface the error so they know.
            loadError = PsmithError.display(error)
        }
        // The forecast is per model: a switch is a cache bust and a
        // different rate card. Fetched for the in-memory selection, so
        // it is right even when persisting the pick failed.
        await refreshCostForecast()
    }

    /// The conversation names its own model rather than following its
    /// profile's. A draft pins one once the user picks.
    public var pinsModel: Bool {
        if isDraft { return selectedModelID != nil && !selectionIsInferredDefault }
        return !(conversation.settings?.defaultModelID ?? "").isEmpty
    }

    /// Drops the conversation's own model so it follows its profile's
    /// default again, including later changes to that default. The chip
    /// shows the profile's model as soon as it's known.
    public func useProfileModel() async {
        guard canChangeProvider else { return }
        if !isDraft {
            do {
                let (live, _) = try await client.conversations.get(id: conversation.id)
                var s = live.settings ?? PsmithConversationSettings()
                s.defaultProviderID = nil
                s.defaultModelID = nil
                conversation = try await client.conversations.updateSettings(id: live.id, settings: s)
            } catch {
                loadError = PsmithError.display(error)
                return
            }
        }
        selectedProviderID = nil
        selectedModelID = nil
        selectionIsInferredDefault = false
        await loadAvailableModels()
        await refreshCostForecast()
    }

    // MARK: Local (on-device) title generation

    /// Decides whether this open should run the local title generator and,
    /// if so, fires it. Conditions (all must hold):
    ///   - a `LocalTitler` was injected (platform supports on-device gen)
    ///   - the local model is `isAvailable` right now
    ///   - this view-model hasn't already attempted titling this open
    ///   - the conversation currently has no title (server might also be
    ///     racing; idempotency through the existing UpdateConversation RPC
    ///     keeps both paths safe)
    ///   - the profile's resolved `title_provider_kind ==
    ///     "apple_foundation"`
    ///   - at least two real (user/assistant) messages exist — enough
    ///     signal to title meaningfully
    /// On success, persists via `updateTitle` and refreshes the sidebar so
    /// the title shows up live without a re-mount.
    public func maybeGenerateLocalTitle(profilesByID: [String: PsmithProfile]) async {
        // Cache the latest profile snapshot so terminal-stream-driven
        // re-attempts can resolve without the view passing the map again.
        if !profilesByID.isEmpty {
            localTitleProfilesByID = profilesByID
        }
        guard !localTitleAttempted else { return }
        // Read the live conversation title — if another path already set one
        // (manual rename, server, parallel client) skip silently.
        if !(conversation.title ?? "").isEmpty { return }
        let resolveMap = profilesByID.isEmpty ? localTitleProfilesByID : profilesByID
        if resolveMap.isEmpty {
            // Profile cache empty (list not loaded yet) — the kind can't
            // resolve, so this open silently does nothing. Logged because
            // that silence once cost a debugging round.
            titleLog.notice("local title: profile cache empty; skipping resolve for conversation \(self.conversation.id, privacy: .public)")
            return
        }
        // Determine the resolved profile kind. The cheap path: walk the
        // local profile cache up the parent chain (mirrors server-side
        // `Resolve` first-non-null logic).
        guard resolvedTitleProviderKind(profilesByID: resolveMap) == PsmithTitleProviderKind.appleFoundation else { return }
        let realMessages = messages.filter { $0.role == .user || $0.role == .assistant }
        guard realMessages.count >= 2 else { return }

        localTitleAttempted = true

        // The profile delegates titling to the client. When the
        // on-device model can't run here (no FoundationModels, Apple
        // Intelligence off, old OS), fall back to the server's cloud
        // title path instead of leaving the derived fallback forever —
        // the kind sentinel used to be all-or-nothing.
        guard let titler = localTitler, titler.isAvailable else {
            titleLog.notice("local title: on-device model unavailable; falling back to server cloud titling")
            do {
                _ = try await client.conversations.generateTitle(id: conversation.id)
                await onTerminal()
            } catch {
                titleLog.warning("local title: cloud fallback failed: \(String(describing: error), privacy: .public)")
            }
            return
        }

        let transcript = renderLocalTitleTranscript(realMessages)
        guard !transcript.isEmpty else { return }
        let guide = resolvedTitleGuide(profilesByID: resolveMap)

        do {
            let title = try await titler.generateTitle(transcript: transcript, guide: guide)
            let trimmed = title.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty else { return }
            _ = try await client.conversations.updateTitle(id: conversation.id, title: trimmed)
            // Bubble the new title into the sidebar without a re-mount.
            await onTerminal()
        } catch {
            // On-device generation failed — same cloud fallback as the
            // unavailable case, so a flaky local model doesn't strand
            // the conversation untitled.
            titleLog.warning("local title: on-device generation failed (\(String(describing: error), privacy: .public)); trying cloud fallback")
            if let title = try? await client.conversations.generateTitle(id: conversation.id), !title.isEmpty {
                await onTerminal()
            }
        }
    }

    /// First-non-null walk of `title_provider_kind` up the parent chain.
    /// Mirrors server-side `profiles.Resolve`. Cycle-safe (8 hops).
    /// Package-internal so unit tests can exercise the resolver without
    /// constructing a full ConversationViewModel against a live network.
    func resolvedTitleProviderKind(profilesByID: [String: PsmithProfile]) -> String? {
        guard var current = profilesByID[conversation.profileID] else { return nil }
        if let kind = current.titleProviderKind, !kind.isEmpty { return kind }
        var seen: Set<String> = [current.id]
        var depth = 0
        while let pid = current.parentProfileID, !seen.contains(pid), depth < 8 {
            seen.insert(pid)
            depth += 1
            guard let parent = profilesByID[pid] else { return nil }
            if let kind = parent.titleProviderKind, !kind.isEmpty { return kind }
            current = parent
        }
        return nil
    }

    /// First-non-null walk of `title_guide` up the parent chain.
    private func resolvedTitleGuide(profilesByID: [String: PsmithProfile]) -> String? {
        guard var current = profilesByID[conversation.profileID] else { return nil }
        if let g = current.titleGuide, !g.isEmpty { return g }
        var seen: Set<String> = [current.id]
        var depth = 0
        while let pid = current.parentProfileID, !seen.contains(pid), depth < 8 {
            seen.insert(pid)
            depth += 1
            guard let parent = profilesByID[pid] else { return nil }
            if let g = parent.titleGuide, !g.isEmpty { return g }
            current = parent
        }
        return nil
    }

    private func renderLocalTitleTranscript(_ msgs: [PsmithMessage]) -> String {
        // Match the server's tiny-transcript shape (user → assistant) so the
        // local model gets prompted with a familiar pattern.
        var lines: [String] = []
        for m in msgs.prefix(4) {  // first two turns is plenty of signal
            let label = m.role == .user ? "[user]" : "[assistant]"
            let text = (m.displayContent ?? m.content).trimmingCharacters(in: .whitespacesAndNewlines)
            if text.isEmpty { continue }
            lines.append("\(label): \(text)")
        }
        return lines.joined(separator: "\n\n")
    }

    public func loadAvailableModels() async {
        do {
            let providers = try await client.modelProviders.list()
            providerLabels = Dictionary(uniqueKeysWithValues: providers.map { ($0.id, $0.label) })
            providerTypes  = Dictionary(uniqueKeysWithValues: providers.map { ($0.id, $0.type) })
            providerPresetIDs = Dictionary(uniqueKeysWithValues:
                providers.compactMap { p in p.markPresetID.map { (p.id, $0) } }
            )
            providerDefaultSettings = Dictionary(uniqueKeysWithValues:
                providers.compactMap { p in p.defaultSettings.map { (p.id, $0) } }
            )
            async let modelsTask: [PsmithUserModel] = withThrowingTaskGroup(of: [PsmithUserModel].self) { group in
                for p in providers {
                    group.addTask { try await self.client.modelProviders.listModels(providerID: p.id) }
                }
                var all: [PsmithUserModel] = []
                for try await models in group { all.append(contentsOf: models) }
                return all.sorted { $0.displayName < $1.displayName }
            }
            // Fire the profile fetch in parallel — its sole job here is to
            // surface required_model_capabilities so the picker can filter.
            // Failure is non-fatal: filter stays inactive and every model
            // remains selectable.
            async let profileTask: (PsmithProfile, PsmithProfile?)? = {
                do {
                    return try await client.profiles.get(id: conversation.profileID, resolve: true)
                } catch {
                    return nil
                }
            }()

            availableModels = try await modelsTask
            let profiles = await profileTask
            activeProfileRequiredCapabilities = profiles?.0.requiredModelCapabilities
            // A conversation with no explicit choice and no assistant
            // turn yet sends with the profile chain's default model, so
            // that's what the chip shows. Display only: nothing is
            // written, so a later change to the profile default still
            // applies to this conversation.
            if selectedModelID == nil,
               let defaults = profiles?.1?.defaultSettings,
               let p = defaults.defaultProviderID, !p.isEmpty,
               let m = defaults.defaultModelID, !m.isEmpty {
                selectedProviderID = p
                selectedModelID = m
                selectionIsInferredDefault = true
            }
        } catch {
            // Non-fatal; model picker stays hidden if unavailable
        }
    }

    // MARK: Token count

    public func refreshTokenCount() async {
        guard let ctx = activeContext, let target = tokenCountTarget else { return }
        // The count is fully determined by (context, chain tip, model):
        // the server rebuilds the wire prefix from the chain and ships
        // it to the provider's count endpoint — linear in history size,
        // and on every load() that meant re-uploading the entire
        // conversation just to refresh an unchanged number. The tip
        // only moves on send/terminal/branch-switch, so cache on it.
        let leaf = messages.last?.id ?? ""
        let key = TokenCountCache.Key(
            contextID: ctx.id, leafID: leaf,
            providerID: target.providerID, modelID: target.modelID
        )
        if let cached = TokenCountCache.shared.lookup(key) {
            self.tokenCount = cached.tokenCount
            self.contextWindow = cached.contextWindow
            return
        }
        do {
            let result = try await client.conversations.countContextTokens(
                contextID: ctx.id,
                providerID: target.providerID,
                modelID: target.modelID
            )
            self.tokenCount = result.tokenCount
            self.contextWindow = result.contextWindow
            TokenCountCache.shared.store(key, tokenCount: result.tokenCount, contextWindow: result.contextWindow)
        } catch {
            // Token count is advisory; don't surface errors
        }
    }

    // MARK: Send

    public func send() async {
        let originalDraft = draft
        let text = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        // Allow attachment-only sends: empty text + ≥1 pending attachment
        // is a valid "look at this" turn (user might point at an image
        // and follow up in a subsequent message).
        guard !sending, !isStreaming, !isCompacting, !hasPendingCompression else { return }
        guard !text.isEmpty || !pendingAttachments.isEmpty else { return }
        // Before anything is cleared: a failed create leaves the typed
        // text and chips exactly where they were.
        if isDraft {
            guard !creatingConversation, await createFromDraft() else { return }
        }
        let attachmentIDs = pendingAttachments.map(\.fileID)
        draft = ""
        // Whatever the user had saved as a draft is now in flight —
        // clear so a successful send doesn't leave a stale draft
        // ready to greet them on next open.
        DraftStore.clear(conversationID: conversation.id)
        sending = true
        // Snapshot the pending attachments so we can restore them on
        // failure; clear the live list immediately so the chips
        // disappear as part of the optimistic state.
        let attachmentSnapshot = pendingAttachments
        pendingAttachments = []
        defer { sending = false }

        // Gather the cheap, no-permission facts (locale, timezone,
        // platform) so server-side fact-aware plugins like
        // basic_grounding can render them in the outgoing user
        // message. Plugins that don't request a fact ignore it,
        // so over-supplying is safe.
        let deviceFacts = DeviceFactsProvider().gather()

        // Offline shortcut: skip the RPC entirely, enqueue the
        // request, return clean. ConnectivityMonitor will drain
        // when the server is back. The composer reads
        // `queuedEntries` to render the queued bubble in the
        // meantime — no separate optimistic state path needed.
        if let outboundQueue, connectivity?.state == .offline {
            TranscriptTrace.note(conversation.id, "send queued: offline \(TranscriptTrace.rows(messages))")
            outboundQueue.enqueue(.init(
                conversationID: conversation.id,
                content: text,
                providerID: selectedProviderID,
                modelID: selectedModelID,
                parentMessageID: nil,
                attachmentFileIDs: attachmentIDs,
                deviceFacts: deviceFacts
            ))
            return
        }

        // Show message optimistically before the RPC round-trip completes.
        pendingUserText = text
        TranscriptTrace.note(conversation.id, "send start: pending set \(TranscriptTrace.rows(messages))")

        do {
            let (userMsg, run) = try await client.conversations.sendMessage(
                conversationID: conversation.id,
                content: text,
                providerID: selectedProviderID,
                modelID: selectedModelID,
                attachmentFileIDs: attachmentIDs,
                deviceFacts: deviceFacts
            )
            pendingUserText = nil
            loadGeneration += 1
            messages.append(userMsg)
            TranscriptTrace.note(conversation.id, "send ok: appended user \(userMsg.id.suffix(8)) run \(run.id.suffix(8)) \(TranscriptTrace.rows(messages))")
            await persistTranscriptToCache()
            // Hand the run to the hub — it owns the subscriber task
            // and accumulates streaming state. Terminal arrives via
            // the callback registered in init(), regardless of
            // whether this view model is still mounted at the time.
            hub.register(
                runID: run.id,
                conversationID: conversation.id,
                contextID: run.contextID,
                purpose: .assistantResponse
            )
        } catch {
            // Pre-stream RPC failure. Two paths:
            //
            //   1. Network-class error AND we have a queue → enqueue
            //      so the user's intent isn't lost on a blip. The
            //      ConnectivityMonitor's next probe (which is now
            //      backoff-fast because the queue is non-empty) will
            //      drain it as soon as the server is back. No error
            //      surfaced — the queued bubble shows the message
            //      is on its way.
            //
            //   2. Anything else (server returned 4xx, validation
            //      error, permission denied) → restore the typed
            //      text + chips and surface the error. The user
            //      needs to fix something before another send will
            //      succeed.
            pendingUserText = nil
            TranscriptTrace.note(conversation.id, "send failed: \(isLikelyTransientNetworkError(error) ? "network, queued" : "rejected") \(error)")
            if let outboundQueue, isLikelyTransientNetworkError(error) {
                outboundQueue.enqueue(.init(
                    conversationID: conversation.id,
                    content: text,
                    providerID: selectedProviderID,
                    modelID: selectedModelID,
                    parentMessageID: nil,
                    attachmentFileIDs: attachmentIDs,
                    deviceFacts: deviceFacts
                ))
            } else {
                if draft.isEmpty { draft = originalDraft }
                pendingAttachments = attachmentSnapshot
                DraftStore.save(conversationID: conversation.id, text: draft)
                await load()
                loadError = PsmithError.display(error)
            }
        }
    }

    /// Heuristic for "this looked like a network blip, not a
    /// real server-side rejection". Used to decide whether to
    /// route a failed send into the offline queue or surface the
    /// error to the user. Connect-go's URLError maps cover the
    /// usual suspects (no internet, lost connection, timeout);
    /// we also treat anything that arrived via the `unavailable`
    /// or `cancelled` Connect codes as transient.
    private func isLikelyTransientNetworkError(_ error: Error) -> Bool {
        if let urlErr = error as? URLError {
            switch urlErr.code {
            case .notConnectedToInternet,
                 .networkConnectionLost,
                 .timedOut,
                 .cannotConnectToHost,
                 .cannotFindHost,
                 .dnsLookupFailed,
                 .resourceUnavailable:
                return true
            default:
                return false
            }
        }
        // Best-effort string sniff for PsmithError-wrapped Connect
        // errors. We don't import Connect here for the type
        // check — the error description carries enough signal.
        let desc = String(describing: error).lowercased()
        return desc.contains("unavailable")
            || desc.contains("connection")
            || desc.contains("timed out")
            || desc.contains("offline")
    }

    /// Queued sends for this conversation, in queue order. Used by
    /// the composer / message scroll to render queued bubbles
    /// alongside settled history.
    public var queuedEntries: [OutboundQueueEntry] {
        outboundQueue?.entries(forConversation: conversation.id) ?? []
    }

    /// Upload `data` as an image attachment and add the resulting
    /// file to `pendingAttachments`. Runs preprocessing
    /// (HEIC→JPEG / downsize / strip EXIF) before computing the
    /// SHA-256 + uploading. Idempotent on identical content for
    /// the same user — the server's UNIQUE (user_id, sha256)
    /// dedup means re-attaching the same image is essentially
    /// free.
    public func attachImage(data: Data, originalFilename: String?) async {
        // Refused here rather than at send time so we don't spend an upload on
        // bytes the server will reject. The composer already hides the
        // control; this catches the paste and drag paths that bypass it.
        guard canAttachFiles else {
            loadError = attachmentRefusalMessage
            return
        }
        attachmentUploadCount += 1
        defer { attachmentUploadCount -= 1 }
        do {
            let processed = try ImagePreprocess.process(data)
            let file = try await client.files.upload(
                data: processed.data,
                mimeType: processed.mimeType,
                originalFilename: originalFilename
            )
            // Avoid duplicates within the SAME pending set —
            // the server dedups across uploads but the user
            // picking the same file twice produces the same
            // file_id, and rendering two identical chips is
            // confusing.
            if !pendingAttachments.contains(where: { $0.fileID == file.id }) {
                pendingAttachments.append(PendingAttachment(
                    fileID: file.id,
                    mimeType: file.mimeType,
                    originalFilename: file.originalFilename,
                    previewData: processed.data,
                    width: processed.width,
                    height: processed.height
                ))
            }
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    /// Upload an arbitrary file (PDF / audio / video) from a
    /// file-importer URL and add it to `pendingAttachments`. Unlike
    /// `attachImage`, no preprocessing pipeline — the bytes go up
    /// verbatim. URL must be security-scoped (the iOS file importer
    /// returns scoped URLs); caller doesn't have to worry about
    /// `startAccessingSecurityScopedResource` because this method
    /// handles it.
    public func attachFile(from url: URL) async {
        // Refused here rather than at send time so we don't spend an upload on
        // bytes the server will reject. The composer already hides the
        // control; this catches the paste and drag paths that bypass it.
        guard canAttachFiles else {
            loadError = attachmentRefusalMessage
            return
        }
        attachmentUploadCount += 1
        defer { attachmentUploadCount -= 1 }
        let scoped = url.startAccessingSecurityScopedResource()
        defer {
            if scoped { url.stopAccessingSecurityScopedResource() }
        }
        do {
            let data = try Data(contentsOf: url)
            let mime = mimeType(forFileURL: url)
            let filename = url.lastPathComponent
            let file = try await client.files.upload(
                data: data,
                mimeType: mime,
                originalFilename: filename
            )
            if !pendingAttachments.contains(where: { $0.fileID == file.id }) {
                pendingAttachments.append(PendingAttachment(
                    fileID: file.id,
                    mimeType: file.mimeType,
                    originalFilename: file.originalFilename,
                    // Non-image kinds have no thumbnail bytes — keep
                    // empty so the chip strip's `mimeType.hasPrefix
                    // ("image/")` branch falls through to the icon
                    // renderer.
                    previewData: Data(),
                    width: 0,
                    height: 0
                ))
            }
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    /// Best-effort mime type from a file URL — uses
    /// UniformTypeIdentifiers preferredMIMEType when available; falls
    /// back to a small extension lookup table for the kinds the
    /// composer offers (PDF / audio / video) so we don't ship
    /// `application/octet-stream` to a driver that needs a real type.
    private func mimeType(forFileURL url: URL) -> String {
        #if canImport(UniformTypeIdentifiers)
        if let type = UTType(filenameExtension: url.pathExtension),
           let mime = type.preferredMIMEType {
            return mime
        }
        #endif
        switch url.pathExtension.lowercased() {
        case "pdf": return "application/pdf"
        case "mp3": return "audio/mpeg"
        case "wav": return "audio/wav"
        case "m4a": return "audio/mp4"
        case "aac": return "audio/aac"
        case "ogg": return "audio/ogg"
        case "flac": return "audio/flac"
        case "mp4": return "video/mp4"
        case "mov": return "video/quicktime"
        case "m4v": return "video/x-m4v"
        case "webm": return "video/webm"
        default: return "application/octet-stream"
        }
    }

    /// Remove a pending attachment by id. Called from the chip
    /// strip's per-chip remove button. The server-side `files` row
    /// stays put — orphaned files get GC'd by the (deferred)
    /// retention sweep.
    public func removePendingAttachment(fileID: String) {
        pendingAttachments.removeAll { $0.fileID == fileID }
    }

    public func cancelStream() {
        Task { await hub.cancel(conversationID: conversation.id) }
    }

    // MARK: - ScenePhase suspend / resume (iOS)
    //
    // No-ops now — `StreamHub` owns the subscriber Task and keeps it
    // running across view-model dismissal. iOS's app-level suspend
    // (~30s grace, then process freeze) is handled inside the
    // subscriber's transparent-retry loop (see StreamSubscriber): on
    // foreground the underlying URLSession reconnects from the last
    // seen sequence. Kept as kept-open-stubs so existing scenePhase
    // wiring in `ConversationView` still compiles; if you want to
    // forcibly drop the active subscription on backgrounding (battery
    // savings), call `hub.cancel(conversationID:)` instead.
    public func suspendActiveStream() {}
    public func resumeStreamIfPaused() {}

    // MARK: Compact

    /// Pre-populates `compactPromptDraft` / `compactProviderID` /
    /// `compactModelID` from the resolved profile so the Compact page opens
    /// with the user's "default" compression settings already filled in.
    /// Resolves through the profile inheritance chain by asking the server
    /// for the resolved view (`GetProfileRequest.resolve = true`). On
    /// failure the page just opens with empty fields — non-fatal.
    public func prepareCompactView() async {
        preparingCompactView = true
        defer { preparingCompactView = false }
        // The form is on screen while the profile loads. Whatever the user
        // changes in that time is theirs and the profile's values yield.
        let guideAtStart = compactPromptDraft
        let providerAtStart = compactProviderID
        let modelAtStart = compactModelID
        do {
            let (_, resolved) = try await client.profiles.get(id: conversation.profileID, resolve: true)
            guard let resolved else { return }
            if compactPromptDraft == guideAtStart {
                compactPromptDraft = resolved.compressionGuide ?? ""
            }
            guard compactProviderID == providerAtStart, compactModelID == modelAtStart else { return }
            if let p = resolved.compressionProviderID, !p.isEmpty,
               let m = resolved.compressionModelID, !m.isEmpty {
                compactProviderID = p
                compactModelID = m
            } else {
                // No compression model on the profile chain: summarise
                // with the model the conversation is using, rather than
                // opening with nothing picked and Compact disabled.
                compactProviderID = selectedProviderID
                compactModelID = selectedModelID
            }
        } catch {
            // Non-fatal — the user just sees blanks and picks values
            // themselves. They get a clearer error from the Compact RPC if
            // things still aren't right when they hit submit.
        }
    }

    // MARK: Settings page

    /// Loads the data the in-conversation Settings page needs:
    ///   - the conversation-level CallSettings draft (seeded from the
    ///     conversation's existing `settings.callSettings`, if any).
    ///   - the resolved-from-below CallSettings snapshot used by the form's
    ///     "Inherit (X)" mute previews. Computed by merging the profile's
    ///     resolved CallSettings with the active model's defaults; the
    ///     server will additionally consult provider defaults at SendMessage
    ///     time, which we don't surface in the preview.
    ///   - the resolved profile, used by the form to pick the correct
    ///     driver-specific extension block.
    public func prepareSettingsView() async {
        preparingSettingsView = true
        settingsPrepareFailed = false
        settingsError = nil
        defer { preparingSettingsView = false }

        // Always re-fetch the live conversation so we pick up settings
        // that another path may have written — and ADOPT it as the
        // current snapshot. saveCallSettings / selectModel build their
        // full settings blob from `conversation.settings` (the server
        // replaces, not merges), so a stale snapshot here meant one
        // write path silently wiped the other's fields (pick a model →
        // edit call settings → the model pick reverted server-side).
        let liveConvo: PsmithConversation
        do {
            (liveConvo, _) = try await client.conversations.get(id: conversation.id)
        } catch {
            settingsError = PsmithError.display(error)
            settingsPrepareFailed = true
            return
        }
        conversation = liveConvo
        conversationCallSettingsDraft = liveConvo.settings?.callSettings ?? PsmithCallSettings()

        // The preview + extras-tab preselect need the model/provider
        // catalog; on a fast path into Settings it may not be loaded
        // yet (ConversationView fires loadAvailableModels in parallel
        // with the first load).
        if availableModels.isEmpty {
            await loadAvailableModels()
        }

        // Resolve the inherit-preview the same way the server resolves
        // at SendMessage time: profile (parent-chain resolved) over
        // model defaults over provider defaults. Any layer that's
        // missing contributes nothing.
        var resolved: PsmithCallSettings = PsmithCallSettings()
        if let (_, resolvedProfile) = try? await client.profiles.get(id: liveConvo.profileID, resolve: true),
           let resolvedProfile {
            settingsResolvedProfile = resolvedProfile
            if let cs = resolvedProfile.defaultSettings?.callSettings {
                resolved = cs
            }
        }
        if let pid = liveConvo.settings?.defaultProviderID ?? settingsResolvedProfile?.defaultSettings?.defaultProviderID,
           let mid = liveConvo.settings?.defaultModelID    ?? settingsResolvedProfile?.defaultSettings?.defaultModelID {
            if let model = availableModels.first(where: { $0.providerID == pid && $0.modelID == mid }),
               let modelDefaults = model.defaultSettings {
                resolved = mergeCallSettings(higher: resolved, lower: modelDefaults)
            }
            if let providerDefaults = providerDefaultSettings[pid] {
                resolved = mergeCallSettings(higher: resolved, lower: providerDefaults)
            }
        }
        resolvedCallSettings = resolved

        // Pull the merged pipeline + literal overrides + registered types
        // in parallel — the Plugins tab needs all three to render rows
        // with proper labels and inherited-vs-overridden state.
        async let pipeline   = (try? await client.conversations.resolvePipeline(conversationID: liveConvo.id)) ?? []
        async let overrides  = try? await client.conversations.getPlugins(conversationID: liveConvo.id)
        async let pluginCat  = (try? await client.profiles.listPluginTypes()) ?? []
        resolvedPluginPipeline      = await pipeline
        if let loaded = await overrides {
            conversationPluginOverrides = loaded
            pluginOverridesLoaded = true
        } else {
            pluginOverridesLoaded = false
        }
        registeredPluginTypes       = await pluginCat
    }

    // MARK: - Conversation plugin overrides

    /// Toggle the disabled state of an inherited plugin at conversation
    /// scope. If the plugin currently runs only because it's inherited
    /// from the profile chain, this writes a `disabled: true` override
    /// to subtract it. If the plugin is already subtracted by a
    /// conversation override, this removes the override (re-enabling it).
    public func toggleConversationDisableInherited(pluginName: String) async {
        var next = conversationPluginOverrides
        if let i = next.firstIndex(where: { $0.pluginName == pluginName && $0.disabled }) {
            // Already subtracted — drop the override row to re-enable.
            next.remove(at: i)
        } else if let i = next.firstIndex(where: { $0.pluginName == pluginName && !$0.disabled }) {
            // Conv override exists and is enabled — swap it for a disable row.
            next[i] = PsmithConversationPlugin(pluginName: pluginName, ordinal: next[i].ordinal, config: Data(), disabled: true)
        } else {
            // No row yet — append a subtract row. Ordinal placeholder is
            // ignored by the server: disabled rows don't sort into the
            // pipeline, they just remove the inherited one.
            next.append(PsmithConversationPlugin(pluginName: pluginName, ordinal: Int32(next.count), config: Data(), disabled: true))
        }
        await pushPluginOverrides(next)
    }

    /// Remove a non-disabled conversation-level override for one plugin,
    /// reverting that plugin's config to whatever the profile chain
    /// supplies (or removing it entirely if it was conv-only).
    public func removeConversationOverride(pluginName: String) async {
        let next = conversationPluginOverrides.filter { $0.pluginName != pluginName }
        await pushPluginOverrides(next)
    }

    /// Upsert a (non-disabled) conversation-level override carrying
    /// `config` bytes for one plugin. If an override already exists for
    /// the name, its config is replaced and `disabled` cleared; otherwise
    /// a fresh row is appended. Used by the plugin-edit / add-new flows
    /// in the Conversation Settings → Plugins tab.
    public func upsertConversationPluginOverride(pluginName: String, config: Data) async {
        var next = conversationPluginOverrides
        if let i = next.firstIndex(where: { $0.pluginName == pluginName }) {
            let prev = next[i]
            next[i] = PsmithConversationPlugin(
                pluginName: pluginName,
                ordinal: prev.ordinal,
                config: config,
                disabled: false
            )
        } else {
            next.append(PsmithConversationPlugin(
                pluginName: pluginName,
                ordinal: Int32(next.count),
                config: config,
                disabled: false
            ))
        }
        await pushPluginOverrides(next)
    }

    /// Clear every conversation-level plugin override. Conversation
    /// falls back to the profile-chain pipeline.
    public func clearAllConversationOverrides() async {
        await pushPluginOverrides([])
    }

    private func pushPluginOverrides(_ overrides: [PsmithConversationPlugin]) async {
        guard pluginOverridesLoaded else {
            settingsError = "This conversation's plugin overrides didn't load, so changing them could delete the ones it has. Reopen settings to try again."
            return
        }
        do {
            _ = try await client.conversations.setPlugins(conversationID: conversation.id, plugins: overrides)
            conversationPluginOverrides = overrides
            // Refresh the merged view so the UI reflects the new state.
            // On failure keep the previous pipeline: an empty one reads
            // as "no plugins are active".
            if let pipeline = try? await client.conversations.resolvePipeline(conversationID: conversation.id) {
                resolvedPluginPipeline = pipeline
            }
        } catch {
            // The settings screen is where these run; `loadError`
            // renders on the transcript behind it.
            settingsError = PsmithError.display(error)
        }
    }

    /// Persists the current `conversationCallSettingsDraft` back to the
    /// server. Preserves any non-call-settings fields on the conversation's
    /// existing settings (default provider/model, include-thinking flag).
    /// Called on dismiss of the in-conversation Settings page.
    public func saveCallSettings() async {
        // Mid-prepare the draft hasn't been seeded from the live row yet;
        // saving it would write a stale or empty draft over the real one.
        guard !settingsPrepareFailed, !preparingSettingsView else { return }
        do {
            // UpdateConversation REPLACES the settings blob, so build
            // from a fresh read of the live row, not the in-memory
            // snapshot — concurrent writers (the model picker, another
            // device, a parallel load()) make any snapshot stale, and
            // a stale base silently wipes the other writer's fields.
            let (live, _) = try await client.conversations.get(id: conversation.id)
            var settings = live.settings ?? PsmithConversationSettings()
            settings.callSettings = conversationCallSettingsDraft.isEmpty ? nil : conversationCallSettingsDraft
            // Leaving the screen untouched writes nothing. A no-op write
            // still bumps the row's updated_at, and the open
            // conversation's staleness check then reloads its whole
            // transcript.
            if settings.callSettings == live.settings?.callSettings {
                conversation = live
                return
            }
            let updated = try await client.conversations.updateSettings(
                id: conversation.id,
                settings: settings
            )
            // Adopt the server's view so later writes start from what
            // was actually persisted.
            conversation = updated
            // Cache settings (on, off, lifetime) feed the forecast.
            await refreshCostForecast()
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    /// Sparse merge for the inherit-preview — see `CallSettingsMerge`.
    private func mergeCallSettings(higher: PsmithCallSettings, lower: PsmithCallSettings) -> PsmithCallSettings {
        CallSettingsMerge.merge(higher: higher, lower: lower)
    }

    /// Trigger compaction, optionally with per-call overrides for prompt
    /// and (provider, model). The Compact page passes its current draft
    /// values; the toolbar's old "compact directly" path can call with
    /// no arguments to use the profile's resolved settings.
    /// The Compress card can start: it has instructions and a model.
    /// The server refuses a compression without either, so the card's
    /// start button and its start action both wait on this.
    public var compactFormReady: Bool {
        let guide = compactPromptDraft.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !guide.isEmpty,
              let p = compactProviderID, !p.isEmpty,
              let m = compactModelID, !m.isEmpty else { return false }
        return !isCompacting
    }

    public func compact(
        guide: String? = nil,
        providerID: String? = nil,
        modelID: String? = nil
    ) async {
        guard !isCompacting, !sending, !isStreaming else { return }
        compactError = nil
        do {
            let run = try await client.conversations.compact(
                conversationID: conversation.id,
                guide: guide,
                providerID: providerID,
                modelID: modelID
            )
            // Hub takes ownership; isCompacting flips true via the
            // computed property (hub.streams[conv.id]?.purpose == .compression).
            hub.register(
                runID: run.id,
                conversationID: conversation.id,
                contextID: run.contextID,
                purpose: .compression
            )
        } catch {
            // Pre-stream RPC failure — no run was created so there's no
            // errored summary to render. Surface the error inline on the
            // Compact page so the user can adjust the prompt or model
            // picker and try again. isCompacting is hub-derived now —
            // since `hub.register` was never called on this path, it's
            // already false.
            compactError = PsmithError.display(error)
            showingCompactView = true
        }
    }

    /// Promotes a compression summary into its own context, refreshes
    /// the contexts list, and **activates the new context** so the
    /// user lands inside the freshly-promoted prefix without an
    /// extra navigation step. Sets `lastPromotedContextID` so the
    /// caller (iOS conversation view) can surface a toast on the next
    /// render — the binding is consumed and cleared by the toast view
    /// modifier.
    public func promoteCompaction(messageID: String) async {
        do {
            let newCtx = try await client.conversations.promoteCompactionToNewContext(messageID: messageID)
            tokenCount = nil
            contextWindow = nil
            await loadContexts()
            await activateContext(newCtx.id)
            await onTerminal()
            lastPromotedContextID = newCtx.id
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    // MARK: Context switching

    public func loadContexts() async {
        do {
            contexts = try await client.conversations.listContexts(conversationID: conversation.id)
        } catch {
            // Non-fatal; context switcher stays empty
        }
    }

    public func activateContext(_ contextID: String) async {
        do {
            let ctx = try await client.conversations.activateContext(contextID: contextID)
            activeContext = ctx
            tokenCount = nil
            contextWindow = nil
            await load()
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    /// Permanently deletes a context and all of its messages. The server
    /// refuses the active context; the UI should only offer this on
    /// non-active rows (and confirm — there is no undo). On success the
    /// contexts list is refreshed so the row disappears in place.
    public func deleteContext(_ contextID: String) async {
        do {
            try await client.conversations.deleteContext(id: contextID)
            TokenCountCache.shared.invalidate(contextID: contextID)
            await loadContexts()
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    /// Manually create a new active context in this conversation, bypassing
    /// the compress-then-promote flow. The new context becomes active and
    /// the conversation is reloaded so the seeded user message (if any) is
    /// visible in the chain.
    public func createContextManual(
        initialUserMessage: String,
        mode: PsmithCompressionMode
    ) async {
        do {
            let result = try await client.conversations.createContextManual(
                conversationID: conversation.id,
                initialUserMessage: initialUserMessage,
                mode: mode
            )
            tokenCount = nil
            contextWindow = nil
            await loadContexts()
            await activateContext(result.context.id)
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    // MARK: Message mutations

    public func editMessage(id: String, content: String, role: PsmithMessageRole? = nil) async {
        if let ctx = activeContext {
            TokenCountCache.shared.invalidate(contextID: ctx.id)
        }
        do {
            let updated = try await client.conversations.editMessage(id: id, content: content, role: role)
            if let idx = messages.firstIndex(where: { $0.id == id }) {
                loadGeneration += 1
                messages[idx] = updated
            }
            await persistTranscriptToCache()
            await refreshCostForecast()
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    /// Reload-as-fork. Two semantics depending on what was clicked:
    ///
    ///  - User turn: re-send a copy of the user content at its parent —
    ///    creates a sibling user message + a fresh assistant under it.
    ///    The fork lives at the user level; both branches carry their
    ///    own user content (which may be identical).
    ///  - Assistant turn: regenerate. Walk up to the parent user, then
    ///    start a new assistant stream under that SAME user. The fork
    ///    lives at the assistant level (one user → many assistants), no
    ///    duplicate user row. Server-side this is `SendMessage` with
    ///    `regenerate=true`.
    ///
    /// Never edits the existing row in either path. Matches the spec's
    /// "every Reload creates a fork, don't edit existing messages."
    public func reloadFromMessage(id: String) async {
        guard !sending, !isStreaming else { return }
        guard let target = messages.first(where: { $0.id == id }) else { return }
        switch target.role {
        case .user:
            await resendBeside(target, content: target.content)
        case .assistant:
            guard let pid = target.parentID,
                  let parent = messages.first(where: { $0.id == pid }),
                  parent.role == .user else { return }
            await regenerateAssistant(parentMessageID: parent.id)
        default:
            return
        }
    }

    /// Composer-side reload. Re-streams off the most recent user turn
    /// using regenerate semantics — produces a sibling assistant under
    /// the existing user message rather than duplicating the user. Only
    /// meaningful when the trailing turn is a user message awaiting an
    /// assistant; the UI gates on this.
    public func reloadLastUser() async {
        guard let last = messages.last(where: { $0.role == .user }) else { return }
        await regenerateAssistant(parentMessageID: last.id)
    }

    /// Regenerate-mode SendMessage. Streams a new assistant parented to
    /// `parentMessageID`. Two valid shapes (server-validated):
    ///
    /// - parent.role == .user: sibling assistant under the same user.
    ///   Powers Reload on assistant rows.
    /// - parent.role == .assistant: chained assistant — produces two
    ///   assistants in a row (parent stays put, new one continues from
    ///   it). Powers Save and Resend on edited assistant rows.
    ///
    /// Mirrors `sendForking`'s setup/teardown machinery so chunk
    /// routing, terminal hand-off, and error resilience are identical.
    public func regenerateAssistant(parentMessageID: String) async {
        guard !sending, !isStreaming, !isCompacting, !hasPendingCompression else { return }
        sending = true
        defer { sending = false }

        do {
            let (_, run) = try await client.conversations.regenerateAssistant(
                conversationID: conversation.id,
                parentMessageID: parentMessageID,
                providerID: selectedProviderID,
                modelID: selectedModelID
            )
            await load()
            hub.register(
                runID: run.id,
                conversationID: conversation.id,
                contextID: run.contextID,
                purpose: .assistantResponse
            )
        } catch {
            await load()
            loadError = PsmithError.display(error)
        }
    }

    /// Ask the next speaker to weigh in, extending the current turn.
    ///
    /// Deliberately not a loop. The turn ends after every speaker, so the
    /// composer stays live and there is nothing to interrupt: continuing is a
    /// thing the user asks for, not something that runs at them.
    ///
    /// No provider/model is sent. Who speaks next is the server's decision,
    /// and passing the composer's current selection would override the panel
    /// with whatever model happens to be picked in the chip.
    public func continueDiscussion() async {
        guard !sending, !isStreaming, !isCompacting, !hasPendingCompression else { return }
        guard let leaf = messages.last, leaf.role == .assistant else { return }
        sending = true
        defer { sending = false }

        do {
            let (_, run) = try await client.conversations.continueDiscussion(
                conversationID: conversation.id,
                leafMessageID: leaf.id
            )
            await load()
            hub.register(
                runID: run.id,
                conversationID: conversation.id,
                contextID: run.contextID,
                purpose: .assistantResponse
            )
        } catch {
            // Losing a race means someone else already continued it, so the
            // reload is the fix rather than the error being worth showing.
            await load()
            loadError = PsmithError.display(error)
        }
    }

    /// True when the transcript's last message came from a named speaker, so
    /// the panel has somewhere to go next.
    public var canContinueDiscussion: Bool {
        guard !isDraft, !sending, !isStreaming, !isCompacting, !hasPendingCompression else { return false }
        guard let last = messages.last else { return false }
        return last.role == .assistant && last.persona != nil
    }

    /// Send-with-explicit-parent. Powers send() (parent = current leaf,
    /// implicit) and reloadFromMessage (parent = explicit, forking).
    /// Keeps the streaming/teardown machinery in one place — both call
    /// sites benefit from the same chunk routing, terminal hand-off, and
    /// error resilience. Empty content short-circuits silently.
    /// Save and Resend on a user message: the new text goes in beside it,
    /// as a sibling under the same parent. A context's first message has no
    /// parent, and a nil parent alone means "continue from the leaf", so
    /// that case asks the server for a new root.
    public func resendBeside(_ message: PsmithMessage, content: String) async {
        await sendForking(content: content, parentMessageID: message.parentID,
                          forkAtRoot: message.parentID == nil)
    }

    public func sendForking(content: String, parentMessageID: String?, forkAtRoot: Bool = false) async {
        let text = content.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty, !sending, !isStreaming, !isCompacting, !hasPendingCompression else { return }
        sending = true
        pendingUserText = text
        defer { sending = false }

        let deviceFacts = DeviceFactsProvider().gather()

        do {
            let (userMsg, run) = try await client.conversations.sendMessage(
                conversationID: conversation.id,
                content: text,
                parentMessageID: parentMessageID,
                providerID: selectedProviderID,
                modelID: selectedModelID,
                deviceFacts: deviceFacts,
                forkAtRoot: forkAtRoot
            )
            pendingUserText = nil
            // Reload so the new sibling appears alongside the old branch
            // — appending alone would mis-order the tree view.
            await load()
            // Make sure the just-inserted user message is visible in the
            // local list even if `load()` somehow misses it (ordering
            // race).
            if !messages.contains(where: { $0.id == userMsg.id }) {
                loadGeneration += 1
                messages.append(userMsg)
                await persistTranscriptToCache()
            }
            hub.register(
                runID: run.id,
                conversationID: conversation.id,
                contextID: run.contextID,
                purpose: .assistantResponse
            )
        } catch {
            pendingUserText = nil
            await load()
            loadError = PsmithError.display(error)
        }
    }

    public func deleteMessage(id: String, cascade: Bool = false) async {
        if let ctx = activeContext {
            TokenCountCache.shared.invalidate(contextID: ctx.id)
        }
        do {
            try await client.conversations.deleteMessage(id: id, cascade: cascade)
            if cascade {
                // Cascade removes a subtree the client can't compute
                // locally (descendant ids live server-side) — the full
                // reload is the only correct source.
                await load()
                return
            }
            // Stitch delete: the visible chain is the old chain minus
            // exactly this row (children reparent server-side). Remove
            // it in place instead of re-fetching and REPLACING the
            // whole messages array — the wholesale replacement forced
            // a full ForEach re-diff plus a LazyVStack re-estimate of
            // every row, and on heavy conversations that estimate flap
            // is what armed the scroll machinery's clamp storm (the
            // "deleting a compression message locks the app" report).
            loadGeneration += 1
            messages.removeAll { $0.id == id }
            await persistTranscriptToCache()
            // Advisory refreshes, same set load() runs: token count +
            // cost aggregates + branch tree all shifted with the row.
            async let tokens: Void = refreshTokenCount()
            async let tree: Void = loadTree()
            async let ctxs: Void = loadContexts()
            async let cost: Void = refreshCostForecast()
            _ = await (tokens, tree, ctxs, cost)
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    // MARK: - Stream terminal handling
    //
    // `StreamHub` owns chunk routing and accumulation now (see
    // StreamHub.applyChunk). When the hub sees a terminal event for
    // this conversation it invokes the closure registered in init() —
    // which lands in `handleStreamTerminal` below.

    /// Fired by `StreamHub` when the conversation's active run reaches
    /// terminal. Hub-owned streaming state is already cleared by the
    /// time this runs, so `streamingText` etc. read empty and the
    /// streaming bubble disappears. We reload the chain so the
    /// materialised assistant turn appears, run app-level hooks, and
    /// hand off the live disclosure's expanded flag to the new row.
    ///
    /// Order matters: the expanded-state hand-off must happen BEFORE
    /// `load()`. The terminal event carries `resultMessageID`, which
    /// is the id of the just-materialised assistant turn (the same id
    /// `load()` will pull in). If we deferred the hand-off until after
    /// `load()`, SwiftUI would re-render the new MessageRow with the
    /// disclosure collapsed (the id isn't in `expandedThinkingMessageIDs`
    /// yet), then a second pass would expand it once the hand-off
    /// landed — the visible "thinking collapses then expands" hiccup
    /// at terminal. Pre-inserting means the MessageRow's first render
    /// already sees the expanded state.
    @MainActor
    private func handleStreamTerminal(_ run: PsmithStreamRun) async {
        let purpose = run.purpose
        TranscriptTrace.note(conversation.id, "terminal: run \(run.id.suffix(8)) purpose=\(purpose) result=\(run.resultMessageID?.suffix(8) ?? "nil") \(TranscriptTrace.rows(messages))")
        if streamingThinkingExpanded, let resultID = run.resultMessageID, !resultID.isEmpty {
            expandedThinkingMessageIDs.insert(resultID)
        }
        streamingThinkingExpanded = false
        liveThinkingFolded = false
        // The pre-send forecast describes a history that no longer
        // exists. Drop it now, and any fetch still in flight, so the
        // composer shows nothing until the post-reply fetch lands.
        costForecastGeneration += 1
        fetchedCostForecast = nil

        // ---- Atomic streamed-to-settled swap ----
        //
        // The user-visible goal at terminal is: the StreamingRow vanishes
        // in the same render frame the new settled MessageRow appears —
        // the mutation and hub.clear must land between the same two
        // awaits so SwiftUI batches them into one render.
        //
        // Fast path (virtually every send): fetch JUST the materialized
        // turn and append it in place. The old flow fetched the ENTIRE
        // chain here and then load() fetched it AGAIN — two full-history
        // transfers per turn (~3MB each on heavy conversations) and two
        // wholesale array replacements at exactly the moment the
        // transcript is most sensitive (replacement re-diffs the ForEach
        // and re-estimates every row). The append is only trusted when
        // the new turn is the direct child of the current tail — plain
        // continuation; forks, regenerates, compression, and anything
        // surprising fall back to the full reload.
        var swappedInPlace = false
        if purpose == .assistantResponse,
           let resultID = run.resultMessageID, !resultID.isEmpty,
           let settled = try? await client.conversations.getMessage(id: resultID),
           let parentID = settled.parentID,
           messages.last?.id == parentID,
           !messages.contains(where: { $0.id == settled.id }) {
            loadGeneration += 1
            messages.append(settled)
            TranscriptTrace.note(conversation.id, "terminal: appended reply in place \(TranscriptTrace.rows(messages))")
            await persistTranscriptToCache()
            hub.clear(conversationID: conversation.id)
            swappedInPlace = true
        }

        if swappedInPlace {
            if let ctx = activeContext {
                TokenCountCache.shared.invalidate(contextID: ctx.id)
            }
            // Conversation snapshot (title overwrites, settings the
            // pipeline resolved) + the same advisory refreshes load()
            // runs — everything EXCEPT the redundant chain re-fetch.
            if let (conv, ctx) = try? await client.conversations.get(id: conversation.id) {
                self.conversation = conv
                self.activeContext = ctx
            }
            async let tokens: Void = refreshTokenCount()
            async let tree: Void = loadTree()
            async let ctxs: Void = loadContexts()
            async let cost: Void = refreshCostForecast()
            _ = await (tokens, tree, ctxs, cost)
        } else {
            // Slow path: assign the chain and clear the hub between the
            // same two awaits (same one-frame swap contract), then full
            // load() for the bookkeeping.
            TranscriptTrace.note(conversation.id, "terminal: reload path (in-place append didn't apply) context=\(activeContext?.id.suffix(8) ?? "nil")")
            if let ctx = activeContext,
               let chain = try? await client.conversations.listMessages(contextID: ctx.id) {
                self.messages = chain
                TranscriptTrace.note(conversation.id, "terminal: reloaded chain \(TranscriptTrace.rows(chain))")
            } else {
                TranscriptTrace.note(conversation.id, "terminal: chain reload skipped or failed; transcript unchanged")
            }
            hub.clear(conversationID: conversation.id)
            await load()
        }
        await onTerminal()
        if purpose == .assistantResponse {
            fireAssistantTurnComplete()
            maybeAutoSpeak(run)
            await maybeGenerateLocalTitle(profilesByID: localTitleProfilesByID)
        }
    }

    /// Read the just-materialized assistant turn aloud when the
    /// device-local auto-speak preference is on. Clean completions
    /// only — an errored or cancelled turn's partial text isn't
    /// worth narrating. The player is injected by the view layer
    /// (it lives app-wide on AppModel); nil means the platform
    /// hasn't wired speech and this is a no-op.
    public var speechPlayer: SpeechPlayer?

    private func maybeAutoSpeak(_ run: PsmithStreamRun) {
        guard let player = speechPlayer,
              SpeechPreferences.autoSpeakEnabled,
              run.status == .completed,
              let resultID = run.resultMessageID, !resultID.isEmpty,
              let msg = messages.first(where: { $0.id == resultID }),
              msg.errorText == nil
        else { return }
        let body = msg.displayContent ?? msg.content
        guard !body.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        player.play(messageID: resultID, content: body)
    }

    /// Assistant turns answered by a different model than the assistant
    /// turn before them. The transcript names the model only on these:
    /// otherwise every reply repeats what the model chip already says.
    /// The first answering model isn't a change (the chip shows it).
    public var modelChangeMessageIDs: Set<String> {
        var out: Set<String> = []
        var last: (provider: String?, model: String)?
        for m in messages where m.role == .assistant {
            guard let mid = m.modelID, !mid.isEmpty else { continue }
            if let last, last.model != mid || last.provider != m.providerID {
                out.insert(m.id)
            }
            last = (m.providerID, mid)
        }
        return out
    }

    /// The first reply that reported usage. Its prompt can't have been
    /// cached by an earlier turn, so a cache miss there is expected,
    /// not a signal.
    public var firstMeteredReplyID: String? {
        messages.first { $0.role == .assistant && $0.usage != nil }?.id
    }

    /// Returns the most recently-created assistant message in the loaded
    /// list. Returns nil when the message list hasn't loaded yet or
    /// there are no assistant turns (a freshly-failed first send).
    public var latestAssistantMessageID: String? {
        messages.last(where: { $0.role == .assistant })?.id
    }

    /// Calls onAssistantTurnComplete with a short content preview when
    /// the most recent assistant message is non-empty. No-op when no
    /// assistant message landed (early-error runs) or no handler is
    /// wired. Preview is the first ~140 chars of plain content with
    /// markdown left intact (the notification UI can flatten further
    /// if needed).
    private func fireAssistantTurnComplete() {
        guard let handler = onAssistantTurnComplete,
              let id = latestAssistantMessageID,
              let msg = messages.last(where: { $0.id == id })
        else { return }
        let body = msg.displayContent ?? msg.content
        let preview: String
        if body.count > 140 {
            preview = body.prefix(140).trimmingCharacters(in: .whitespacesAndNewlines) + "…"
        } else {
            preview = body
        }
        handler(conversation.id, conversation.title, id, preview)
    }

    // MARK: - Branch / fork navigation

    /// Full tree of messages in the active context — every branch, not
    /// just the current chain. Used by the branch switcher to discover
    /// sibling IDs and walk down to the deepest leaf when the user picks
    /// a different fork. Empty until `loadTree()` runs (called from
    /// `load()` after the linear chain is populated).
    ///
    /// Mutations rebuild the derived caches (`childrenByParentCache`,
    /// `branchInfoCache`, `descendantCountCache`) once per change so
    /// per-row lookups in `MessageRow` are O(1) instead of O(N) walks.
    /// In long contexts the previous "compute on every access" pattern
    /// was the dominant per-frame cost — N rows × N tree messages.
    public var treeMessages: [PsmithMessage] = [] {
        didSet { rebuildTreeCaches() }
    }

    /// Children indexed by parent id (or `""` for root-level rows whose
    /// parent is nil). Values sorted by id — UUIDv7s sort by creation,
    /// so sibling order matches fork-spawn order. Refreshed by
    /// `rebuildTreeCaches()` on treeMessages mutation.
    private var childrenByParentCache: [String: [PsmithMessage]] = [:]

    /// Per-message branch-switcher info. nil when the message has no
    /// siblings — the common case, and the marker the UI uses to elide
    /// the pill entirely.
    private var branchInfoCache: [String: (siblingIDs: [String], index: Int)] = [:]

    /// Per-message descendant counts, computed bottom-up via memoised
    /// DFS in O(N) total. Drives the cascade-delete affordance ("Delete
    /// all replies… (N)") and `hasDescendants` gating.
    private var descendantCountCache: [String: Int] = [:]

    private func rebuildTreeCaches() {
        var children: [String: [PsmithMessage]] = [:]
        for m in treeMessages {
            let key = m.parentID ?? ""
            children[key, default: []].append(m)
        }
        for k in children.keys {
            children[k]?.sort { $0.id < $1.id }
        }
        self.childrenByParentCache = children

        var branchInfo: [String: (siblingIDs: [String], index: Int)] = [:]
        for m in treeMessages {
            let key = m.parentID ?? ""
            let siblings = children[key] ?? []
            guard siblings.count > 1 else { continue }
            guard let idx = siblings.firstIndex(where: { $0.id == m.id }) else { continue }
            branchInfo[m.id] = (siblings.map(\.id), idx)
        }
        self.branchInfoCache = branchInfo

        var counts: [String: Int] = [:]
        func dfs(_ id: String) -> Int {
            if let c = counts[id] { return c }
            var c = 0
            for child in children[id] ?? [] {
                c += 1 + dfs(child.id)
            }
            counts[id] = c
            return c
        }
        for m in treeMessages { _ = dfs(m.id) }
        self.descendantCountCache = counts
    }

    /// Sibling info for a given message — its position among messages
    /// sharing the same parent. Returns nil when the message has no
    /// siblings (the common case) so the UI can elide the switcher
    /// entirely. `index` is 0-based. O(1) — backed by `branchInfoCache`.
    public func branchInfo(for messageID: String) -> (siblingIDs: [String], index: Int)? {
        branchInfoCache[messageID]
    }

    /// O(1) "does this message have any direct or indirect children?"
    /// query. Used by the context menu to decide whether to surface the
    /// cascade-delete affordance.
    public func hasDescendants(_ messageID: String) -> Bool {
        (descendantCountCache[messageID] ?? 0) > 0
    }

    /// O(1) count of descendants for the cascade-delete confirmation
    /// alert. Returns 0 for unknown ids.
    public func descendantCount(of messageID: String) -> Int {
        descendantCountCache[messageID] ?? 0
    }

    /// Switches the active branch by repositioning the per-context leaf
    /// cursor to the deepest descendant of `siblingID`. Reloads the
    /// linear chain afterwards so the UI shows the new branch.
    /// Best-effort: errors land in `loadError`.
    public func switchToBranch(siblingID: String) async {
        guard let activeContext else { return }
        let leafID = deepestDescendantID(of: siblingID) ?? siblingID
        do {
            try await client.conversations.setCurrentLeaf(contextID: activeContext.id, messageID: leafID)
            await load()
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    /// Walks `treeMessages` from `messageID` down through its single
    /// child each time until a leaf (no children) or a fork (>1 child)
    /// is reached. The first hit is returned. For the branch-switch
    /// case this is "the natural place to land when picking this
    /// branch" — most chat UIs feel right when "go to branch" lands at
    /// the latest activity rather than the parent itself.
    private func deepestDescendantID(of messageID: String) -> String? {
        var cur = messageID
        let map = childrenByParentCache
        while true {
            let kids = map[cur] ?? []
            switch kids.count {
            case 0: return cur
            case 1: cur = kids[0].id
            default:
                // Pick the most recently-created child at every fork —
                // matches the spec's "default: deepest descendant of the
                // alternate child's subtree" guidance.
                cur = kids.last!.id
            }
        }
    }

    /// Fetches the full message tree for the active context. Called
    /// after `load()` so the branch switcher knows who is sibling to
    /// whom. Failures land in `loadError` but don't block the linear
    /// chain — the switcher just hides itself when `treeMessages` is
    /// empty.
    public func loadTree() async {
        guard let activeContext else { return }
        do {
            self.treeMessages = try await client.conversations.listMessages(
                contextID: activeContext.id,
                fullTree: true,
                structureOnly: true
            )
        } catch {
            // The branch switcher is the only consumer of `treeMessages` —
            // missing it just means the chevrons don't appear. Surfacing
            // the failure as `loadError` would shadow the cached chain
            // we just rendered (e.g. while psmithd is unreachable). Drop
            // the error silently and leave the tree empty.
            self.treeMessages = []
        }
    }
}

// MARK: - Plugin panels

extension ConversationViewModel {
    /// Plugins active on this conversation that contribute a composer panel.
    ///
    /// The client never learns what any of them are: it filters descriptors on
    /// having a panel, shows the titles it is given, and renders whatever
    /// fragments come back. A new plugin with a panel appears here with no
    /// change to this file.
    public var panelPlugins: [PsmithPluginType] { availablePanels }

    // Storage lives on the class; see the class declaration.

    /// Load the panel-bearing plugins for this conversation.
    ///
    /// Fetches the plugin catalog itself rather than reading
    /// `ProfilesViewModel.pluginTypes`. That list is populated only by the two
    /// settings screens that call `loadPluginTypes()`, so a user who goes
    /// straight from launch into a chat — the normal path — would find it
    /// empty and see no panels at all.
    /// Re-runs everything conversation entry loads, for when the
    /// server comes back. Entered offline, the transcript and
    /// conversation row came from cache, but the model list, contexts
    /// and panel menu have no cache and stayed empty (no model picker
    /// entries, a bare paperclip for the plus menu) until re-entry.
    public func reloadAfterReconnect() async {
        if isDraft {
            // Nothing on the server yet; only the picker's catalog.
            await loadAvailableModels()
            return
        }
        await load()
        async let contexts: Void = loadContexts()
        async let models: Void = loadAvailableModels()
        async let panels: Void = loadPanels()
        _ = await (contexts, models, panels)
    }

    /// Sends a `plugin:` action from a reply's fragment to the plugin that
    /// drew it, then reloads the transcript, which is where its effect shows.
    public func invokeFragmentAction(plugin: String, action: String, params: [String: String]) async throws {
        _ = try await client.conversations.invokePluginAction(
            conversationID: conversation.id, pluginName: plugin, action: action, params: params)
        await load()
    }

    public func loadPanels() async {
        // Panels act on a conversation; a draft has none to act on.
        guard !isDraft, let catalog = try? await client.profiles.listPluginTypes() else {
            // A panel menu is an affordance, not load-bearing: failing to
            // resolve it costs the entry, not the composer.
            availablePanels = []
            return
        }
        let withPanels = catalog.filter { $0.panel != nil }
        guard !withPanels.isEmpty else {
            availablePanels = []
            return
        }

        // Conversation-level rows are OVERRIDES, not the merged pipeline —
        // empty means "inherit the profile chain". Only narrow to them when
        // some exist; otherwise every panel-bearing plugin is a candidate.
        if let overrides = try? await client.conversations.getPlugins(conversationID: conversation.id),
           !overrides.isEmpty {
            let active = Set(overrides.filter { !$0.disabled }.map(\.pluginName))
            availablePanels = withPanels.filter { active.contains($0.name) }
            return
        }
        availablePanels = withPanels
    }
}
