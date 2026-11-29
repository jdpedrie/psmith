import Foundation
import Observation

/// Mode for the providers detail column. Controls whether we're showing the
/// selected provider, an Add form (creating a new one), an Edit form, a
/// model-discovery list, or the provider-level default-settings tab.
public enum ProvidersDetailMode: Hashable, Sendable {
    case viewing
    case adding
    case editing
    case discovering
    /// Provider-level default CallSettings tab. Read-only in v1 — the
    /// `UserModelProvider` proto / Update RPC don't yet carry the
    /// `default_settings` field, so the form renders disabled with a hint
    /// flagging it as coming-soon.
    case settings
    /// Editing a per-model row — wraps the per-model default settings form
    /// in a full pane (replaces the gear-icon popover). The associated
    /// value is the model id within the currently-selected provider.
    case editingModel(String)
    /// Adding a manually-described model on the currently-selected provider.
    /// Replaces the "+ Add custom model" popover with a full pane that
    /// shares its form definition with `editingModel`.
    case addingManualModel
}

/// Live state of a "Test provider" action. Stored per-provider in
/// `ProvidersViewModel.providerTestStatus`; UI reads it to render the inline
/// Test affordance (button → spinner → result chip).
public enum ProviderTestStatus: Sendable, Equatable {
    case idle
    case testing
    case success(PsmithProviderTestResult)
    case failure(String)
}

/// Composite key for per-model test state — a single provider can have many
/// enabled models, and a model id alone isn't unique across providers.
public struct ModelTestKey: Sendable, Hashable {
    public let providerID: String
    public let modelID: String
    public init(providerID: String, modelID: String) {
        self.providerID = providerID
        self.modelID = modelID
    }
}

/// Live state of a "Test model" action. Same shape as ProviderTestStatus —
/// the rendering logic in the view layer treats them analogously.
public enum ModelTestStatus: Sendable, Equatable {
    case idle
    case testing
    case success(PsmithModelTestResult)
    case failure(String)
}

/// Live state of a capability probe. Mirrors ModelTestStatus so the view layer
/// treats the two analogously.
public enum CapabilityProbeStatus: Sendable, Equatable {
    case idle
    case probing
    case done(PsmithCapabilityProbe)
    case failure(String)
}

/// Provider list + per-provider model orchestration. Drives the providers
/// settings category. Reusable across macOS / iOS.
@Observable
@MainActor
public final class ProvidersViewModel {
    private let client: PsmithClient

    public var providers: [PsmithUserModelProvider] = []
    public var selectedID: String?
    public var enabledModels: [PsmithUserModel] = []
    /// The selected provider's hand-added models that are turned off.
    /// Turning one off keeps its metadata on the server (no listing could
    /// bring it back), so the settings screens list these with their switch
    /// off. Never offered in pickers.
    public var disabledModels: [PsmithUserModel] = []
    public var isLoadingProviders = false
    public var isLoadingDetail = false
    public var error: String?

    public var detailMode: ProvidersDetailMode = .viewing
    public var showDeleteConfirm = false
    public var isDeleting = false

    /// Templates fetched lazily on first Add. Cached for the life of the model
    /// so re-entering Add doesn't re-fetch.
    ///
    /// Now reused for the sidebar's "available providers" section — every
    /// preset that doesn't yet have a configured user_model_provider gets
    /// a row there. We trigger loadTemplates() on the initial load() so
    /// the sidebar can render immediately without waiting for the Add
    /// flow to fire it.
    public var templates: [PsmithProviderTemplate] = []
    public var templatesLoaded = false

    /// When non-nil, AddProviderForm skips the template picker and opens
    /// pre-filled for this preset. Set by the sidebar when the user
    /// clicks an unconfigured preset row; cleared when the form
    /// dismisses or the user clicks "Change". A nil value means the
    /// user reached the form via the "+ Add Custom" affordance — they
    /// get the bare custom-driver form, no preset selection.
    public var pendingAddPreset: PsmithProviderTemplate?

    /// Transient per-provider test results — keyed by provider ID. Memory-only;
    /// reset across app launches and overwritten on each re-test.
    public var providerTestStatus: [String: ProviderTestStatus] = [:]

    /// Transient per-model test results — keyed by (providerID, modelID).
    /// Same lifecycle as `providerTestStatus`.
    public var modelTestStatus: [ModelTestKey: ModelTestStatus] = [:]

    /// Transient per-model capability probe results, same lifecycle and key as
    /// `modelTestStatus`.
    public var capabilityProbeStatus: [ModelTestKey: CapabilityProbeStatus] = [:]

    /// Connects a provider by signing in (OpenRouter, ChatGPT). Its
    /// `state` drives the sign-in UI; a finished sign-in reloads
    /// `providers` here before `signIn` returns.
    public let providerSignIn: ProviderSignInCoordinator

    public init(client: PsmithClient) {
        self.client = client
        self.providerSignIn = ProviderSignInCoordinator(client: client)
        providerSignIn.onSignedIn = { [weak self] provider in
            await self?.adoptSignedIn(provider)
        }
    }

    /// Takes the server's list after a sign-in. If that read fails the
    /// returned provider is still placed, so the row the user just
    /// connected shows up either way.
    private func adoptSignedIn(_ provider: PsmithUserModelProvider) async {
        if let fresh = try? await client.modelProviders.listFromServer() {
            providers = fresh
        } else if let idx = providers.firstIndex(where: { $0.id == provider.id }) {
            providers[idx] = provider
        } else {
            providers.append(provider)
        }
    }

    /// Flips true at the end of the first `load()` regardless of
    /// success/failure. Shells use this to distinguish "providers
    /// genuinely empty, show onboarding" from "providers haven't been
    /// fetched yet, show splash" — without it the onboarding screen
    /// flashes on every cold start before the list lands.
    public private(set) var hasLoadedOnce: Bool = false

    /// Account-wide "at least one enabled model exists on SOME
    /// provider." This — not `enabledModels` — is what the clients'
    /// onboarding gates read. `enabledModels` is scoped to the
    /// provider selected in the settings pane, so keying onboarding
    /// off it tore the whole app down to the setup wizard whenever
    /// the user clicked a provider row with zero enabled models.
    /// Deliberately sticky within a session: recomputed on load(),
    /// flipped true by enable/add, but never flipped false by
    /// selection changes or disables — kicking a signed-in user
    /// into onboarding mid-session is always worse than letting
    /// them fix an empty model list from settings.
    public private(set) var hasAnyEnabledModel: Bool = false

    /// Set only when the SERVER said the account has no usable
    /// provider. A cached list or a failed probe proves nothing, so
    /// they leave this alone.
    private var serverReportedUnusable = false

    /// The shells' onboarding gate. True only on the server's word:
    /// an unreachable server at launch must land a set-up user on
    /// their cached chats with the offline banner, not in the setup
    /// wizard (which then had nothing to load and spun forever).
    public var needsOnboarding: Bool {
        serverReportedUnusable && !hasAnyEnabledModel
    }

    /// Per-call bound on the onboarding probe's `get`s. The probe runs
    /// before the launch splash lifts, so it can't inherit the 30s
    /// unary transport timeout.
    static let probeTimeout: TimeInterval = 6

    public func load() async {
        isLoadingProviders = true
        defer {
            isLoadingProviders = false
            hasLoadedOnce = true
        }
        do {
            providers = try await client.modelProviders.listFromServer()
            error = nil
            if let unusable = await probeUnusable() {
                serverReportedUnusable = unusable
            }
        } catch {
            if let cached = await client.modelProviders.cachedList() {
                providers = cached
            }
            self.error = PsmithError.display(error)
            // The server just failed to answer; the follow-ups below
            // would each wait out the transport timeout against it (a
            // minute in all for a host that hangs). The reconnect
            // reload runs them once it's back.
            return
        }
        // The gate only needs the verdict above; the provider detail
        // and templates below serve the settings screens, and must not
        // hold the launch splash while they load.
        hasLoadedOnce = true
        if selectedID == nil, let first = providers.first {
            await selectProvider(first.id)
        }
        // Templates power both the Add flow AND the sidebar's
        // "available providers" section. Fetch eagerly on first load
        // so the sidebar isn't waiting on a click. Cached for the
        // lifetime of the view-model.
        if !templatesLoaded {
            await loadTemplates()
        }
    }

    /// Asks the server whether any provider in the freshly listed
    /// `providers` has an enabled model, stopping at the first that
    /// does (real accounts hit the first or second). Returns true when
    /// none does, false when one does, and nil when a probe failed
    /// before an answer was found: a provider we couldn't read may be
    /// the one with models.
    private func probeUnusable() async -> Bool? {
        guard !providers.isEmpty else {
            hasAnyEnabledModel = false
            return true
        }
        if hasAnyEnabledModel { return false }
        var inconclusive = false
        for p in providers {
            do {
                let (_, models) = try await client.modelProviders.get(id: p.id, timeout: Self.probeTimeout)
                if !models.isEmpty {
                    hasAnyEnabledModel = true
                    return false
                }
            } catch {
                inconclusive = true
            }
        }
        return inconclusive ? nil : true
    }

    /// Returns the subset of templates that don't have a configured
    /// provider yet. Comparison is by preset_id (for openai-compatible
    /// presets) or by driver type (for native drivers — anthropic,
    /// google). The sidebar shows these as greyed-out rows the user can
    /// click to start the Add flow with the preset preselected.
    public var unconfiguredTemplates: [PsmithProviderTemplate] {
        let configuredPresetIDs = Set(providers.compactMap { $0.presetID })
        let configuredNativeTypes = Set(providers.filter { $0.presetID == nil }.map { $0.type })
        return templates.filter { t in
            if let pid = t.presetID, !pid.isEmpty {
                return !configuredPresetIDs.contains(pid)
            }
            // Native-driver template (anthropic, google) — match by
            // driver_type. Only consider it unconfigured when no
            // existing provider with that driver type AND no preset_id
            // is on file.
            return !configuredNativeTypes.contains(t.driverType)
        }
    }

    /// Sidebar entry-point for clicking an unconfigured preset row.
    /// Opens AddProviderForm pre-filled with the preset's defaults.
    public func startAddingWithPreset(_ template: PsmithProviderTemplate) {
        pendingAddPreset = template
        detailMode = .adding
    }

    /// Sidebar entry-point for the "+ Add Custom" affordance. Opens
    /// AddProviderForm with no preset preselected — the user picks the
    /// driver type and supplies a base URL manually.
    public func startAddingCustom() {
        pendingAddPreset = nil
        detailMode = .adding
    }

    public func selectProvider(_ id: String) async {
        // Switching providers drops the old list before the fetch: its
        // rows carry the old provider's model ids, and a favorite or
        // disable tapped on one would be sent against `selectedID`, the
        // new provider. Re-selecting the same provider keeps the list
        // up while it refreshes. (The onboarding gate reads
        // `needsOnboarding`, which a transient empty list can't move.)
        if selectedID != id {
            enabledModels = []
            disabledModels = []
        }
        selectedID = id
        detailMode = .viewing
        isLoadingDetail = true
        defer { if selectedID == id { isLoadingDetail = false } }
        do {
            let detail = try await client.modelProviders.getDetail(id: id)
            // A later selection replaced this one while the fetch was in
            // flight: these models belong to a provider no longer shown,
            // and actions on them would be sent against the new one.
            guard selectedID == id else { return }
            enabledModels = detail.enabled.sorted { $0.displayName < $1.displayName }
            disabledModels = detail.disabled.sorted { $0.displayName < $1.displayName }
            error = nil
        } catch {
            guard selectedID == id else { return }
            self.error = PsmithError.display(error)
        }
    }

    public func deleteSelected() async {
        guard let id = selectedID else { return }
        isDeleting = true
        defer { isDeleting = false }
        do {
            try await client.modelProviders.delete(id: id)
            providers.removeAll { $0.id == id }
            if providers.isEmpty {
                serverReportedUnusable = true
                hasAnyEnabledModel = false
            }
            selectedID = nil
            enabledModels = []
            disabledModels = []
            detailMode = .viewing
            if let first = providers.first { await selectProvider(first.id) }
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    public func disableModel(_ modelID: String) async {
        guard let providerID = selectedID else { return }
        do {
            try await client.modelProviders.disableModels(providerID: providerID, modelIDs: [modelID])
            // The server keeps a hand-added row (turned off) and deletes the rest.
            if let gone = enabledModels.first(where: { $0.modelID == modelID }), gone.metadataSource == "manual" {
                disabledModels.removeAll { $0.modelID == modelID }
                disabledModels.append(gone)
                disabledModels.sort { $0.displayName < $1.displayName }
            }
            enabledModels.removeAll { $0.modelID == modelID }
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    /// Deletes a model outright, a hand-added one included: unlike
    /// `disableModel`, nothing is kept to turn back on.
    public func deleteModel(_ modelID: String) async {
        guard let providerID = selectedID else { return }
        do {
            try await client.modelProviders.disableModels(providerID: providerID, modelIDs: [modelID], deleteManual: true)
            enabledModels.removeAll { $0.modelID == modelID }
            disabledModels.removeAll { $0.modelID == modelID }
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    /// Optimistic local toggle of a user model's `favorite` flag — UI updates
    /// instantly, rolls back on error. Mirrors `ProfilesViewModel.toggleFavorite`.
    /// Server is the source of truth.
    public func toggleModelFavorite(modelID: String) async {
        guard let providerID = selectedID else { return }
        guard let idx = enabledModels.firstIndex(where: { $0.modelID == modelID }) else { return }
        let original = enabledModels[idx]
        let newValue = !original.favorite
        enabledModels[idx] = PsmithUserModel(
            providerID: original.providerID,
            modelID: original.modelID,
            displayName: original.displayName,
            contextWindow: original.contextWindow,
            maxOutputTokens: original.maxOutputTokens,
            pricing: original.pricing,
            knowledgeCutoff: original.knowledgeCutoff,
            modalities: original.modalities,
            capabilities: original.capabilities,
            favorite: newValue,
            defaultSettings: original.defaultSettings,
            constraints: original.constraints,
            metadataSource: original.metadataSource,
            costWarningUSD: original.costWarningUSD
        )
        do {
            _ = try await client.modelProviders.toggleModelFavorite(providerID: providerID, modelID: modelID, favorite: newValue)
        } catch {
            enabledModels[idx] = original
            self.error = PsmithError.display(error)
        }
    }

    public func loadTemplates() async {
        guard !templatesLoaded else { return }
        do {
            templates = try await client.modelProviders.listTemplates()
            templatesLoaded = true
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    public func createProvider(type: String, label: String, config: Data) async throws -> PsmithUserModelProvider {
        let provider = try await client.modelProviders.create(type: type, label: label, config: config)
        providers.append(provider)
        return provider
    }

    public func updateProvider(id: String, label: String, config: Data) async throws {
        let updated = try await client.modelProviders.update(id: id, label: label, config: config)
        if let idx = providers.firstIndex(where: { $0.id == id }) {
            providers[idx] = updated
        }
    }

    /// Partial-update variant: pass `nil` for `config` to leave the
    /// stored credentials blob alone (used by the iOS edit form
    /// which pre-fills `base_url` but doesn't expose the existing
    /// `api_key`; the user explicitly opts in to replacing the key).
    public func updateProviderPartial(id: String, label: String?, config: Data?) async throws {
        let updated = try await client.modelProviders.update(id: id, label: label, config: config)
        if let idx = providers.firstIndex(where: { $0.id == id }) {
            providers[idx] = updated
        }
    }

    /// Replaces the provider-level default CallSettings via UpdateUserModelProvider
    /// (only the `default_settings` field is sent — label/config left alone).
    /// Updates the in-memory provider list on success so subsequent reads reflect
    /// the new value without a round-trip to GET.
    public func updateProviderDefaultSettings(providerID: String, settings: PsmithCallSettings) async throws {
        let updated = try await client.modelProviders.updateProviderDefaultSettings(providerID: providerID, settings: settings)
        if let idx = providers.firstIndex(where: { $0.id == providerID }) {
            providers[idx] = updated
        }
    }

    /// Replaces a single user model's default CallSettings via UpdateUserModel.
    /// Updates the in-memory enabledModels list on success.
    public func updateModelDefaultSettings(providerID: String, modelID: String, settings: PsmithCallSettings) async throws {
        let updated = try await client.modelProviders.updateModel(providerID: providerID, modelID: modelID, settings: settings)
        if let idx = enabledModels.firstIndex(where: { $0.modelID == modelID }) {
            enabledModels[idx] = updated
        }
    }

    /// Sets or clears (nil) one model's cost warning threshold and
    /// adopts the server's row. Not optimistic: the server validates
    /// the amount, and the model form saves on an explicit action.
    @discardableResult
    public func setModelCostWarning(providerID: String, modelID: String, usd: Double?) async throws -> PsmithUserModel {
        let updated = try await client.modelProviders.setModelCostWarning(providerID: providerID, modelID: modelID, usd: usd)
        if let idx = enabledModels.firstIndex(where: { $0.providerID == providerID && $0.modelID == modelID }) {
            enabledModels[idx] = updated
        }
        return updated
    }

    /// Full edit of every metadata field on an enabled model row. Every
    /// argument is overwrite-when-present / leave-when-nil. `modalities`
    /// uses the proto's update_modalities flag — pass non-nil to replace.
    @discardableResult
    public func updateModelFull(
        providerID: String,
        modelID: String,
        displayName: String?,
        contextWindow: Int32?,
        clearContextWindow: Bool = false,
        maxOutputTokens: Int32?,
        clearMaxOutputTokens: Bool = false,
        pricing: PsmithModelPricing?,
        modalities: [String]?,
        capabilities: PsmithModelCapabilities?,
        knowledgeCutoff: String?,
        clearKnowledgeCutoff: Bool = false,
        defaultSettings: PsmithCallSettings?
    ) async throws -> PsmithUserModel {
        let updated = try await client.modelProviders.updateModelFull(
            providerID: providerID,
            modelID: modelID,
            displayName: displayName,
            contextWindow: contextWindow,
            clearContextWindow: clearContextWindow,
            maxOutputTokens: maxOutputTokens,
            clearMaxOutputTokens: clearMaxOutputTokens,
            pricing: pricing,
            modalities: modalities,
            capabilities: capabilities,
            knowledgeCutoff: knowledgeCutoff,
            clearKnowledgeCutoff: clearKnowledgeCutoff,
            defaultSettings: defaultSettings
        )
        if let idx = enabledModels.firstIndex(where: { $0.modelID == modelID }) {
            enabledModels[idx] = updated
            enabledModels.sort { $0.displayName < $1.displayName }
        }
        return updated
    }

    /// Re-snapshot one model from the current catalog (see
    /// ModelProvidersRepository.refreshModelMetadata). Updates the
    /// in-memory row on a real refresh so the list reflects it on pop.
    public func refreshModelMetadata(providerID: String, modelID: String) async throws -> (model: PsmithUserModel, refreshed: Bool) {
        let result = try await client.modelProviders.refreshModelMetadata(providerID: providerID, modelID: modelID)
        if result.refreshed, let idx = enabledModels.firstIndex(where: { $0.modelID == modelID }) {
            enabledModels[idx] = result.model
            enabledModels.sort { $0.displayName < $1.displayName }
        }
        return result
    }

    public func discoverModels(providerID: String) async throws -> [PsmithDiscoveredModel] {
        try await client.modelProviders.discoverModels(providerID: providerID)
    }

    @discardableResult
    public func enableModels(providerID: String, modelIDs: [String]) async throws -> [PsmithUserModel] {
        let enabled = try await client.modelProviders.enableModels(providerID: providerID, modelIDs: modelIDs)
        if !enabled.isEmpty { hasAnyEnabledModel = true }
        let turnedOn = Set(enabled.map(\.modelID))
        disabledModels.removeAll { turnedOn.contains($0.modelID) }
        let existing = Set(enabledModels.map(\.modelID))
        let fresh = enabled.filter { !existing.contains($0.modelID) }
        enabledModels.append(contentsOf: fresh)
        enabledModels.sort { $0.displayName < $1.displayName }
        return enabled
    }

    /// Adds a manually-described model on the named provider — for models
    /// outside the catalog and outside driver discovery. Inserts the freshly
    /// enabled row into `enabledModels` (sorted) on success.
    @discardableResult
    public func addManualModel(
        providerID: String,
        modelID: String,
        displayName: String,
        contextWindow: Int32?,
        maxOutputTokens: Int32?,
        pricing: PsmithModelPricing?,
        modalities: [String],
        capabilities: PsmithModelCapabilities?,
        knowledgeCutoff: String?,
        defaultSettings: PsmithCallSettings?
    ) async throws -> PsmithUserModel {
        let model = try await client.modelProviders.addManualModel(
            providerID: providerID,
            modelID: modelID,
            displayName: displayName,
            contextWindow: contextWindow,
            maxOutputTokens: maxOutputTokens,
            pricing: pricing,
            modalities: modalities,
            capabilities: capabilities,
            knowledgeCutoff: knowledgeCutoff,
            defaultSettings: defaultSettings
        )
        hasAnyEnabledModel = true
        // Only add when this is the currently-selected provider; otherwise the
        // caller will refresh through selectProvider on its own.
        if selectedID == providerID {
            enabledModels.removeAll { $0.modelID == model.modelID }
            enabledModels.append(model)
            enabledModels.sort { $0.displayName < $1.displayName }
        }
        return model
    }

    // MARK: - Test actions

    /// Triggers a "Test provider" action. Re-callable; the latest result
    /// overwrites any prior result so users can re-test after fixing config.
    /// Transport errors land in `.failure`; per-payload `ok=false` results
    /// land in `.success(result)` with `result.ok == false` so the chip
    /// renders the inline error message rather than the alert banner.
    public func testProvider(_ providerID: String) async {
        providerTestStatus[providerID] = .testing
        do {
            let result = try await client.modelProviders.testProvider(providerID: providerID)
            providerTestStatus[providerID] = .success(result)
        } catch {
            providerTestStatus[providerID] = .failure(PsmithError.display(error))
        }
    }

    /// Triggers a "Test model" action against a specific enabled model.
    /// Same packing convention as `testProvider`.
    public func testModel(providerID: String, modelID: String) async {
        let key = ModelTestKey(providerID: providerID, modelID: modelID)
        modelTestStatus[key] = .testing
        do {
            let result = try await client.modelProviders.testModel(providerID: providerID, modelID: modelID)
            modelTestStatus[key] = .success(result)
        } catch {
            modelTestStatus[key] = .failure(PsmithError.display(error))
        }
    }

    /// Exercise a model and report what it can actually do.
    ///
    /// `apply` defaults to false, so the button a user reaches for first is a
    /// dry run: it costs a few tokens and changes nothing. Applying is a second,
    /// deliberate step once they have read the results.
    ///
    /// On success the model list is reloaded, because an applied probe changes
    /// capability badges that are rendered from `models` rather than from the
    /// probe response.
    public func probeModelCapabilities(providerID: String, modelID: String, apply: Bool = false) async {
        let key = ModelTestKey(providerID: providerID, modelID: modelID)
        capabilityProbeStatus[key] = .probing
        do {
            let probe = try await client.modelProviders.probeModelCapabilities(
                providerID: providerID, modelID: modelID, apply: apply
            )
            capabilityProbeStatus[key] = .done(probe)
            if apply && !probe.enabled.isEmpty, selectedID == providerID {
                // Capability badges render from `enabledModels`, not from the
                // probe response, so an applied probe has to refresh the list
                // or the screen keeps showing the old flags.
                await selectProvider(providerID)
            }
        } catch {
            capabilityProbeStatus[key] = .failure(PsmithError.display(error))
        }
    }
}
