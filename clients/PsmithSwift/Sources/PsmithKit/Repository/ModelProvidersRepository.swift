import Foundation
import Connect

public final class ModelProvidersRepository: Sendable {
    // Internal, not private: tests read the raw provider message to check
    // what the server leaves out of a signed-in provider's config.
    let client: Psmith_V1_ModelProvidersServiceClientInterface
    private let cache: PsmithCache?

    public init(
        client: Psmith_V1_ModelProvidersServiceClientInterface,
        cache: PsmithCache? = nil
    ) {
        self.client = client
        self.cache = cache
    }

    public func listProviderTypes() async throws -> [PsmithProviderType] {
        let resp = await client.listProviderTypes(request: .init(), headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("list provider types") }
        return msg.types.map(PsmithProviderType.init(from:))
    }

    public func listTemplates() async throws -> [PsmithProviderTemplate] {
        let resp = await client.listProviderTemplates(request: .init(), headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("list provider templates") }
        return msg.templates.map(PsmithProviderTemplate.init(from:))
    }

    public func list() async throws -> [PsmithUserModelProvider] {
        do {
            return try await listFromServer()
        } catch {
            if let cached = await cachedList() { return cached }
            throw error
        }
    }

    /// The server's answer only, never the cache. Callers that draw
    /// conclusions from the list (the onboarding gate: "this account
    /// has no providers") need to know the answer is authoritative; a
    /// cache fallback that looks identical to a fresh read is what
    /// put signed-in users into the setup wizard whenever the server
    /// was unreachable at launch.
    public func listFromServer() async throws -> [PsmithUserModelProvider] {
        // Bounded timeout so a dead server fails over quickly instead
        // of pinning the launch splash for the transport timeout. See
        // RPCTimeout.swift.
        let resp = try? await withRPCTimeout(seconds: 6) { [client] in
            await client.listUserModelProviders(request: .init(), headers: [:])
        }
        guard let msg = resp?.message else {
            throw resp?.error.map(PsmithError.from) ?? .missingPayload("list providers")
        }
        let items = msg.providers.map(PsmithUserModelProvider.init(from:))
        if let cache {
            try? await cache.set(items, kind: CacheKind.providers, id: "all", capBytes: CachePreferences.capBytes)
        }
        return items
    }

    public func cachedList() async -> [PsmithUserModelProvider]? {
        guard let cache else { return nil }
        return await cache.get([PsmithUserModelProvider].self, kind: CacheKind.providers, id: "all")
    }

    /// `timeout` bounds the call for launch-path probes; nil leaves the
    /// transport's own unary timeout in charge.
    public func get(id: String, timeout: TimeInterval? = nil) async throws -> (PsmithUserModelProvider, [PsmithUserModel]) {
        let detail = try await getDetail(id: id, timeout: timeout)
        return (detail.provider, detail.enabled)
    }

    /// `get`, plus the provider's hand-added models that are turned off.
    /// Those keep their metadata on the server so the settings screens can
    /// list them and turn them back on; nothing else should offer them.
    public func getDetail(id: String, timeout: TimeInterval? = nil) async throws -> (provider: PsmithUserModelProvider, enabled: [PsmithUserModel], disabled: [PsmithUserModel]) {
        var req = Psmith_V1_GetUserModelProviderRequest()
        req.id = id
        let resp: ResponseMessage<Psmith_V1_GetUserModelProviderResponse>
        if let timeout {
            resp = try await withRPCTimeout(seconds: timeout) { [client, req] in
                await client.getUserModelProvider(request: req, headers: [:])
            }
        } else {
            resp = await client.getUserModelProvider(request: req, headers: [:])
        }
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("get provider") }
        return (
            PsmithUserModelProvider(from: msg.provider),
            msg.enabledModels.map(PsmithUserModel.init(from:)),
            msg.disabledModels.map(PsmithUserModel.init(from:))
        )
    }

    public func create(type: String, label: String, config: Data) async throws -> PsmithUserModelProvider {
        var req = Psmith_V1_CreateUserModelProviderRequest()
        req.type   = type
        req.label  = label
        req.config = config
        let resp = await client.createUserModelProvider(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("create provider") }
        return PsmithUserModelProvider(from: msg.provider)
    }

    public func update(id: String, label: String? = nil, config: Data? = nil) async throws -> PsmithUserModelProvider {
        var req = Psmith_V1_UpdateUserModelProviderRequest()
        req.id = id
        if let l = label  { req.label  = l }
        if let c = config { req.config = c }
        let resp = await client.updateUserModelProvider(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("update provider") }
        return PsmithUserModelProvider(from: msg.provider)
    }

    public func delete(id: String) async throws {
        var req = Psmith_V1_DeleteUserModelProviderRequest()
        req.id = id
        let resp = await client.deleteUserModelProvider(request: req, headers: [:])
        if resp.message == nil, let err = resp.error { throw PsmithError.from(err) }
    }

    /// Begins a sign-in. `redirectURI` is where the provider sends the
    /// browser afterwards; `providerID` signs an existing provider in
    /// again, so Complete updates it instead of creating one.
    public func startProviderSignIn(
        kind: PsmithProviderSignInKind,
        redirectURI: String,
        providerID: String? = nil
    ) async throws -> PsmithProviderSignInStart {
        var req = Psmith_V1_StartProviderSignInRequest()
        req.kind = kind.rawValue
        req.redirectUri = redirectURI
        if let providerID { req.providerID = providerID }
        let resp = await client.startProviderSignIn(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("start provider sign-in") }
        guard let url = URL(string: msg.authorizeURL) else { throw PsmithError.missingPayload("authorize_url") }
        return PsmithProviderSignInStart(
            flowID: msg.flowID,
            authorizeURL: url,
            redirectURI: msg.redirectUri,
            expiresAt: msg.hasExpiresAt ? msg.expiresAt.date : nil
        )
    }

    /// Finishes a sign-in. `callback` is the address the browser was sent
    /// back to, query string included, or a bare code.
    public func completeProviderSignIn(flowID: String, callback: String) async throws -> PsmithUserModelProvider {
        var req = Psmith_V1_CompleteProviderSignInRequest()
        req.flowID = flowID
        req.callback = callback
        let resp = await client.completeProviderSignIn(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("complete provider sign-in") }
        return PsmithUserModelProvider(from: msg.provider)
    }

    public func discoverModels(providerID: String) async throws -> [PsmithDiscoveredModel] {
        var req = Psmith_V1_DiscoverModelsRequest()
        req.userModelProviderID = providerID
        let resp = await client.discoverModels(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("discover models") }
        return msg.models.map(PsmithDiscoveredModel.init(from:))
    }

    public func enableModels(providerID: String, modelIDs: [String]) async throws -> [PsmithUserModel] {
        var req = Psmith_V1_EnableModelsRequest()
        req.userModelProviderID = providerID
        req.modelIds = modelIDs
        let resp = await client.enableModels(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("enable models") }
        return msg.enabled.map(PsmithUserModel.init(from:))
    }

    /// Turns models off. The server deletes discovered rows and keeps a
    /// hand-added one turned off (its metadata exists nowhere else);
    /// `deleteManual` deletes those too.
    public func disableModels(providerID: String, modelIDs: [String], deleteManual: Bool = false) async throws {
        var req = Psmith_V1_DisableModelsRequest()
        req.userModelProviderID = providerID
        req.modelIds = modelIDs
        req.deleteManual = deleteManual
        let resp = await client.disableModels(request: req, headers: [:])
        if resp.message == nil, let err = resp.error { throw PsmithError.from(err) }
    }

    public func listModels(providerID: String) async throws -> [PsmithUserModel] {
        var req = Psmith_V1_ListUserModelsRequest()
        req.userModelProviderID = providerID
        let resp = await client.listUserModels(request: req, headers: [:])
        if let msg = resp.message {
            let items = msg.models.map(PsmithUserModel.init(from:))
            if let cache {
                try? await cache.set(items, kind: CacheKind.availableModels, id: providerID, capBytes: CachePreferences.capBytes)
            }
            return items
        }
        if let cache,
           let cached: [PsmithUserModel] = await cache.get([PsmithUserModel].self, kind: CacheKind.availableModels, id: providerID) {
            return cached
        }
        throw resp.error.map(PsmithError.from) ?? .missingPayload("list models")
    }

    public func toggleModelFavorite(providerID: String, modelID: String, favorite: Bool) async throws -> PsmithUserModel {
        var req = Psmith_V1_ToggleUserModelFavoriteRequest()
        req.userModelProviderID = providerID
        req.modelID = modelID
        req.favorite = favorite
        let resp = await client.toggleUserModelFavorite(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("toggle favorite") }
        return PsmithUserModel(from: msg.model)
    }

    /// Replace the provider-level default CallSettings (bottom layer of the
    /// resolution chain). Sparse — empty fields on `settings` are stored as
    /// "unset," letting upper layers contribute. Pass `PsmithCallSettings()` to
    /// effectively clear the column.
    public func updateProviderDefaultSettings(providerID: String, settings: PsmithCallSettings) async throws -> PsmithUserModelProvider {
        var req = Psmith_V1_UpdateUserModelProviderRequest()
        req.id = providerID
        req.defaultSettings = settings.proto
        let resp = await client.updateUserModelProvider(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("update provider default_settings") }
        return PsmithUserModelProvider(from: msg.provider)
    }

    /// Replace the per-model default CallSettings. Same sparse semantics as
    /// `updateProviderDefaultSettings`. The model row must already be enabled
    /// on the provider — otherwise the server returns NotFound.
    public func updateModel(providerID: String, modelID: String, settings: PsmithCallSettings) async throws -> PsmithUserModel {
        var req = Psmith_V1_UpdateUserModelRequest()
        req.userModelProviderID = providerID
        req.modelID = modelID
        req.defaultSettings = settings.proto
        let resp = await client.updateUserModel(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("update model") }
        return PsmithUserModel(from: msg.userModel)
    }

    /// Sets this model's own cost warning threshold, in USD. Nil clears
    /// it, so the user's global threshold applies again. The server
    /// refuses amounts <= 0.
    public func setModelCostWarning(providerID: String, modelID: String, usd: Double?) async throws -> PsmithUserModel {
        var req = Psmith_V1_UpdateUserModelRequest()
        req.userModelProviderID = providerID
        req.modelID = modelID
        if let usd {
            req.costWarningUsd = usd
        } else {
            req.clearCostWarningUsd_p = true
        }
        let resp = await client.updateUserModel(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("set model cost warning") }
        return PsmithUserModel(from: msg.userModel)
    }

    /// Re-snapshot a model's metadata from the current catalog,
    /// discarding hand edits to the snapshotted columns. Per-model
    /// default settings, favorite, and enablement survive. `refreshed`
    /// is false when the catalog has no entry (manual rows, delisted
    /// models) — the row is left untouched.
    public func refreshModelMetadata(providerID: String, modelID: String) async throws -> (model: PsmithUserModel, refreshed: Bool) {
        var req = Psmith_V1_RefreshUserModelMetadataRequest()
        req.userModelProviderID = providerID
        req.modelID = modelID
        let resp = await client.refreshUserModelMetadata(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("refresh model metadata") }
        return (PsmithUserModel(from: msg.userModel), msg.refreshed)
    }

    /// Full edit: every field present overrides, every nil leaves the column
    /// alone. `modelID` is the row key and is never updatable. `modalities`
    /// honors the proto's `update_modalities` flag — pass non-nil to replace
    /// (empty array clears), nil to leave unchanged.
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
        var req = Psmith_V1_UpdateUserModelRequest()
        req.userModelProviderID = providerID
        req.modelID = modelID
        if let dn = displayName { req.displayName = dn }
        // Server contract: an UNSET optional field means "leave the column
        // alone." To clear a column to NULL we set the explicit clear flag.
        // (Earlier `req.clearFoo()` calls UN-set the field, which the server
        // correctly read as "no change" — silently no-op on user "clear"
        // intent.)
        if let cw = contextWindow {
            req.contextWindow = cw
        } else if clearContextWindow {
            req.clearContextWindow_p = true
        }
        if let mo = maxOutputTokens {
            req.maxOutputTokens = mo
        } else if clearMaxOutputTokens {
            req.clearMaxOutputTokens_p = true
        }
        if let p = pricing {
            req.pricing = p.toProto()
        }
        if let m = modalities {
            req.updateModalities = true
            req.modalities = m
        }
        if let c = capabilities {
            var cap = Psmith_V1_ModelCapabilities()
            cap.streaming     = c.streaming
            cap.thinking      = c.thinking
            cap.toolUse       = c.toolUse
            cap.vision        = c.vision
            cap.promptCaching = c.promptCaching
            cap.generatesImages = c.generatesImages
            req.capabilities = cap
        }
        if let kc = knowledgeCutoff {
            req.knowledgeCutoff = kc
        } else if clearKnowledgeCutoff {
            req.clearKnowledgeCutoff_p = true
        }
        if let s = defaultSettings { req.defaultSettings = s.proto }
        let resp = await client.updateUserModel(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("update model") }
        return PsmithUserModel(from: msg.userModel)
    }

    /// Add a manually-described model to a provider — the equivalent of
    /// EnableModels but for models that aren't in the catalog and aren't
    /// surfaced by driver discovery (private fine-tunes, custom endpoints
    /// serving non-listed models, renamed-but-real models).
    ///
    /// `metadata_source` on the resulting row is `manual`. The server rejects
    /// duplicates with AlreadyExists; pre-flight via `listModels` if the UI
    /// wants to differentiate "add" vs "edit".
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
        var req = Psmith_V1_AddManualModelRequest()
        req.userModelProviderID = providerID
        req.modelID = modelID
        req.displayName = displayName
        if let cw = contextWindow { req.contextWindow = cw }
        if let mo = maxOutputTokens { req.maxOutputTokens = mo }
        if let p = pricing {
            req.pricing = p.toProto()
        }
        req.modalities = modalities
        if let c = capabilities {
            var cap = Psmith_V1_ModelCapabilities()
            cap.streaming     = c.streaming
            cap.thinking      = c.thinking
            cap.toolUse       = c.toolUse
            cap.vision        = c.vision
            cap.promptCaching = c.promptCaching
            cap.generatesImages = c.generatesImages
            req.capabilities = cap
        }
        if let kc = knowledgeCutoff, !kc.isEmpty { req.knowledgeCutoff = kc }
        if let ds = defaultSettings { req.defaultSettings = ds.proto }

        let resp = await client.addManualModel(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("add manual model") }
        return PsmithUserModel(from: msg.userModel)
    }

    /// Verifies a provider's auth + reachability. Server returns ok=false in
    /// the response payload (not as an RPC error) for normal "your key is
    /// wrong" failures — we surface those inline. Connection-level errors
    /// (couldn't reach psmithd at all) still throw.
    public func testProvider(providerID: String) async throws -> PsmithProviderTestResult {
        var req = Psmith_V1_TestUserModelProviderRequest()
        req.userModelProviderID = providerID
        let resp = await client.testUserModelProvider(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("test provider") }
        return PsmithProviderTestResult(from: msg)
    }

    /// Sends a tiny prompt to the named model. Same packing convention as
    /// testProvider: ok=false in the body for "your auth was good but the
    /// model errored", thrown errors only for transport-level issues.
    public func testModel(providerID: String, modelID: String) async throws -> PsmithModelTestResult {
        var req = Psmith_V1_TestUserModelRequest()
        req.userModelProviderID = providerID
        req.modelID = modelID
        let resp = await client.testUserModel(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("test model") }
        return PsmithModelTestResult(from: msg)
    }

    /// Exercises the model to find out what it can actually do, and folds the
    /// answer into its stored capabilities.
    ///
    /// The empirical counterpart to `refreshModelMetadata`: that re-reads what
    /// the catalog claims, this reports what the model does. Bills a handful of
    /// tokens per capability, which is why it is a button rather than something
    /// that happens on its own.
    ///
    /// `apply` defaults to false so the first call is a dry run. Results come
    /// back either way, so a user can read them before changing anything.
    public func probeModelCapabilities(
        providerID: String,
        modelID: String,
        apply: Bool = false
    ) async throws -> PsmithCapabilityProbe {
        var req = Psmith_V1_ProbeUserModelRequest()
        req.userModelProviderID = providerID
        req.modelID = modelID
        req.apply = apply
        let resp = await client.probeUserModel(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("probe model") }
        return PsmithCapabilityProbe(from: msg)
    }

    /// Per-provider running cost totals for the Cost settings screen.
    /// Returns (rows, grand total). Server-computed grand total sidesteps
    /// floating-point reconciliation across clients. The optional
    /// (since, until) window is half-open: events at `since` are
    /// included; events at `until` are excluded — so consecutive
    /// non-overlapping windows compose without double-counting.
    public func listProviderCosts(
        since: Date? = nil,
        until: Date? = nil
    ) async throws -> (providers: [PsmithProviderCost], grandTotal: Double) {
        var req = Psmith_V1_ListProviderCostsRequest()
        if let since {
            req.since = .init(date: since)
        }
        if let until {
            req.until = .init(date: until)
        }
        let resp = await client.listProviderCosts(request: req, headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("list provider costs") }
        return (msg.providers.map(PsmithProviderCost.init(from:)), msg.grandTotalUsd)
    }

    /// The price changes the server made to the caller's enabled models
    /// that they haven't dismissed, newest first.
    public func listModelPriceChanges() async throws -> [PsmithModelPriceChange] {
        let resp = await client.listModelPriceChanges(request: .init(), headers: [:])
        guard let msg = resp.message else { throw resp.error.map(PsmithError.from) ?? .missingPayload("list model price changes") }
        return msg.changes.map(PsmithModelPriceChange.init(from:))
    }

    /// Dismisses one note, on every device. Throws when it isn't the
    /// caller's or is already gone.
    public func dismissModelPriceChange(id: String) async throws {
        var req = Psmith_V1_DismissModelPriceChangeRequest()
        req.id = id
        let resp = await client.dismissModelPriceChange(request: req, headers: [:])
        if resp.message == nil { throw resp.error.map(PsmithError.from) ?? .missingPayload("dismiss model price change") }
    }
}

/// One row in the per-provider cost rollup. `eventCount` doubles as a
/// "have we sent through this provider yet?" signal — zero means the row
/// is included for UI completeness, not because anything was billed.
public struct PsmithProviderCost: Sendable, Hashable, Identifiable, Codable {
    public let providerID: String
    public let providerLabel: String
    public let providerType: String
    public let totalCostUsd: Double
    public let eventCount: Int64

    public var id: String { providerID }

    public init(
        providerID: String,
        providerLabel: String,
        providerType: String,
        totalCostUsd: Double,
        eventCount: Int64
    ) {
        self.providerID = providerID
        self.providerLabel = providerLabel
        self.providerType = providerType
        self.totalCostUsd = totalCostUsd
        self.eventCount = eventCount
    }

    init(from p: Psmith_V1_ProviderCost) {
        self.init(
            providerID: p.providerID,
            providerLabel: p.providerLabel,
            providerType: p.providerType,
            totalCostUsd: p.totalCostUsd,
            eventCount: p.eventCount
        )
    }
}

/// What `StartProviderSignIn` hands back: the flow to complete and the
/// address to open in a browser.
public struct PsmithProviderSignInStart: Sendable, Hashable {
    public let flowID: String
    public let authorizeURL: URL
    /// The redirect address in effect.
    public let redirectURI: String
    /// When the server forgets the flow.
    public let expiresAt: Date?

    public init(flowID: String, authorizeURL: URL, redirectURI: String, expiresAt: Date?) {
        self.flowID = flowID
        self.authorizeURL = authorizeURL
        self.redirectURI = redirectURI
        self.expiresAt = expiresAt
    }
}
