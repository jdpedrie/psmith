import Foundation

public struct PsmithProviderType: Sendable, Identifiable, Hashable, Codable {
    public var id: String { name }
    public let name: String          // "anthropic", "openai-compatible"
    public let displayName: String
    public let stateful: Bool
}

extension PsmithProviderType {
    init(from p: Psmith_V1_ProviderType) {
        name        = p.name
        displayName = p.displayName
        stateful    = p.stateful
    }
}

public struct PsmithProviderTemplate: Sendable, Identifiable, Hashable, Codable {
    public var id: String { catalogProviderID }
    public let catalogProviderID: String   // "groq", "anthropic"
    public let name: String                // "Groq"
    public let driverType: String          // "openai-compatible"
    public let apiBase: String?
    public let envKey: String?
    public let docURL: String?
    /// PresetID for openai-compatible entries — must be persisted in the
    /// driver config blob as `preset_id` so the server-side driver loads
    /// the right Quirks overlay (xAI cache header, etc.). Nil for native
    /// driver entries (anthropic, google).
    public let presetID: String?
    /// LobeHub icon slug. The client renders the corresponding bundled
    /// SVG asset (`Logos/<slug>.svg`). Nil when no logo is available
    /// (custom OpenAI-compatible).
    public let logoSlug: String?
    /// The sign-in kind this template offers ("openrouter", "chatgpt"),
    /// as the server names it. Nil when a key is the only way in.
    public let signIn: String?
    /// True when there is no key to paste: signing in is the only way
    /// to add it (ChatGPT plan usage).
    public let signInOnly: Bool

    /// `signIn` as a kind this client can run, nil for none or for a
    /// kind a newer server offers that this build doesn't know.
    public var signInKind: PsmithProviderSignInKind? {
        signIn.flatMap(PsmithProviderSignInKind.init(rawValue:))
    }

    public init(
        catalogProviderID: String,
        name: String,
        driverType: String,
        apiBase: String? = nil,
        envKey: String? = nil,
        docURL: String? = nil,
        presetID: String? = nil,
        logoSlug: String? = nil,
        signIn: String? = nil,
        signInOnly: Bool = false
    ) {
        self.catalogProviderID = catalogProviderID
        self.name = name
        self.driverType = driverType
        self.apiBase = apiBase
        self.envKey = envKey
        self.docURL = docURL
        self.presetID = presetID
        self.logoSlug = logoSlug
        self.signIn = signIn
        self.signInOnly = signInOnly
    }
}

extension PsmithProviderTemplate {
    init(from p: Psmith_V1_ProviderTemplate) {
        catalogProviderID = p.catalogProviderID
        name              = p.name
        driverType        = p.driverType
        apiBase           = p.hasApiBase   ? p.apiBase   : nil
        envKey            = p.hasEnvKey    ? p.envKey    : nil
        docURL            = p.hasDocURL    ? p.docURL    : nil
        presetID          = p.hasPresetID  ? p.presetID  : nil
        logoSlug          = p.hasLogoSlug  ? p.logoSlug  : nil
        signIn            = p.hasSignIn && !p.signIn.isEmpty ? p.signIn : nil
        signInOnly        = p.signInOnly
    }
}

/// The sign-in kinds this client can run through `StartProviderSignIn`.
/// Raw values are the server's names.
public enum PsmithProviderSignInKind: String, Sendable, Hashable, Codable, CaseIterable {
    case openRouter = "openrouter"
    case chatGPT = "chatgpt"
}

/// How a signed-in provider is connected.
public struct PsmithProviderSignIn: Sendable, Hashable, Codable {
    /// "openrouter" or "chatgpt", as the server names it.
    public let kind: String
    /// The account that signed in. Nil when the provider reports none
    /// (OpenRouter).
    public let accountEmail: String?
    /// True when the saved sign-in was rejected for good: the provider
    /// can't send until the user signs in again.
    public let needsSignIn: Bool
    /// When the current access token expires. Nil for a credential that
    /// doesn't expire (OpenRouter's key). The server refreshes on its
    /// own, so a past date is not by itself a reason to sign in again.
    public let expiresAt: Date?

    public var knownKind: PsmithProviderSignInKind? { PsmithProviderSignInKind(rawValue: kind) }

    public init(kind: String, accountEmail: String? = nil, needsSignIn: Bool = false, expiresAt: Date? = nil) {
        self.kind = kind
        self.accountEmail = accountEmail
        self.needsSignIn = needsSignIn
        self.expiresAt = expiresAt
    }

    init(from p: Psmith_V1_ProviderSignIn) {
        kind = p.kind
        accountEmail = p.accountEmail.isEmpty ? nil : p.accountEmail
        needsSignIn = p.needsSignIn
        expiresAt = p.hasExpiresAt ? p.expiresAt.date : nil
    }
}

public struct PsmithUserModelProvider: Sendable, Identifiable, Hashable, Codable {
    public let id: String
    public let type: String       // driver type name
    public let label: String
    public let createdAt: Date
    public let updatedAt: Date
    /// Provider-level default CallSettings — bottom of the resolution chain.
    /// Sparse: any unset field has no effect on the merge.
    public let defaultSettings: PsmithCallSettings?
    /// `base_url` extracted from the driver-specific config blob — only
    /// populated for openai-compatible providers, where it's the upstream
    /// endpoint root. Surfaced so the edit form can show the user what's
    /// currently set instead of asking them to re-type it from memory.
    /// `api_key` is intentionally not exposed here — it's a secret.
    public let baseURL: String?
    /// `preset_id` extracted from the driver config blob — names the
    /// openai-compatible preset (xai, deepseek, ...) the driver uses to
    /// pick its Quirks overlay. Empty for native drivers and for legacy
    /// "custom" configs without a preset id. Used by the UI to render
    /// the right provider logo and a friendly display name.
    public let presetID: String?
    /// `catalog_provider_id` from the driver config blob: the models.dev
    /// provider whose metadata describes this provider's models. Nil when
    /// the config names none.
    public let catalogProviderID: String?
    /// Set when the provider was connected by signing in. Its tokens
    /// stay on the server; this is only what Settings shows.
    public let signIn: PsmithProviderSignIn?

    public init(
        id: String,
        type: String,
        label: String,
        createdAt: Date,
        updatedAt: Date,
        defaultSettings: PsmithCallSettings? = nil,
        baseURL: String? = nil,
        presetID: String? = nil,
        catalogProviderID: String? = nil,
        signIn: PsmithProviderSignIn? = nil
    ) {
        self.id = id
        self.type = type
        self.label = label
        self.createdAt = createdAt
        self.updatedAt = updatedAt
        self.defaultSettings = defaultSettings
        self.baseURL = baseURL
        self.presetID = presetID
        self.catalogProviderID = catalogProviderID
        self.signIn = signIn
    }

    /// The preset this provider is drawn as: its own, or for an
    /// openai-compatible provider saved without one (made as Custom, or
    /// before presets existed) the one its endpoint or catalog id plainly
    /// belongs to. Display only: the server never loads a preset's quirks
    /// from a guess.
    public var markPresetID: String? {
        guard type == "openai-compatible" else { return presetID }
        return presetID ?? PsmithProviderMark.inferredPresetID(catalogProviderID: catalogProviderID, baseURL: baseURL)
    }
}

/// Recognises whose service an openai-compatible provider talks to when
/// its config carries no preset id. The server holds the same rules in
/// `openai.InferPreset`.
public enum PsmithProviderMark {
    /// Registrable hosts and the preset each belongs to. A subdomain
    /// matches too (`dashscope-intl.aliyuncs.com`, `api.groq.com`).
    static let presetHosts: [String: String] = [
        "openai.com": "openai", "x.ai": "xai", "deepseek.com": "deepseek", "groq.com": "groq",
        "openrouter.ai": "openrouter", "mistral.ai": "mistral", "together.ai": "together",
        "together.xyz": "together", "cerebras.ai": "cerebras", "aliyuncs.com": "qwen",
        "perplexity.ai": "perplexity",
    ]

    /// models.dev provider ids that are, or differ from, a preset id.
    /// ChatGPT is absent: it shares OpenAI's endpoint and only a sign-in
    /// creates one, so it is never a guess.
    static let catalogPresets: [String: String] = [
        "openai": "openai", "xai": "xai", "deepseek": "deepseek", "groq": "groq", "openrouter": "openrouter",
        "mistral": "mistral", "together": "together", "togetherai": "together", "cerebras": "cerebras",
        "qwen": "qwen", "alibaba": "qwen", "ollama": "ollama", "perplexity": "perplexity",
    ]

    /// The endpoint outranks the catalog id: a proxy may borrow another
    /// provider's catalog for model metadata.
    public static func inferredPresetID(catalogProviderID: String?, baseURL: String?) -> String? {
        if let baseURL, let url = URLComponents(string: baseURL.trimmingCharacters(in: .whitespaces)),
           let host = url.host?.lowercased(), !host.isEmpty {
            for (suffix, preset) in presetHosts where host == suffix || host.hasSuffix("." + suffix) {
                return preset
            }
            if url.port == 11434 { return "ollama" }
        }
        guard let catalog = catalogProviderID?.trimmingCharacters(in: .whitespaces).lowercased() else { return nil }
        return catalogPresets[catalog]
    }
}

extension PsmithUserModelProvider {
    init(from p: Psmith_V1_UserModelProvider) {
        id        = p.id
        type      = p.type
        label     = p.label
        createdAt = p.hasCreatedAt ? p.createdAt.date : Date(timeIntervalSince1970: 0)
        updatedAt = p.hasUpdatedAt ? p.updatedAt.date : Date(timeIntervalSince1970: 0)
        defaultSettings = p.hasDefaultSettings ? PsmithCallSettings(from: p.defaultSettings) : nil
        let dict = Self.parseConfig(p.config)
        baseURL = (dict["base_url"] as? String).flatMap { $0.isEmpty ? nil : $0 }
        presetID = (dict["preset_id"] as? String).flatMap { $0.isEmpty ? nil : $0 }
        catalogProviderID = (dict["catalog_provider_id"] as? String).flatMap { $0.isEmpty ? nil : $0 }
        signIn = p.hasSignIn ? PsmithProviderSignIn(from: p.signIn) : nil
    }

    /// Parses the JSON config blob into a dictionary. Returns an empty
    /// dictionary for any shape we can't decode (malformed JSON, native
    /// driver configs that aren't dictionaries, harness providers, etc.).
    private static func parseConfig(_ config: Data) -> [String: Any] {
        guard !config.isEmpty,
              let any = try? JSONSerialization.jsonObject(with: config),
              let dict = any as? [String: Any]
        else { return [:] }
        return dict
    }
}

public struct PsmithModelPricing: Sendable, Hashable, Codable {
    public let inputPerMillion: Double?
    public let outputPerMillion: Double?
    public let cacheReadPerMillion: Double?
    public let cacheWritePerMillion: Double?
    /// Context-size price tiers. No client edits these yet, but the
    /// server replaces pricing as a block, so every pricing write has
    /// to carry them back or it silently deletes them.
    public let tiers: [PsmithPricingTier]

    public init(
        inputPerMillion: Double?,
        outputPerMillion: Double?,
        cacheReadPerMillion: Double?,
        cacheWritePerMillion: Double?,
        tiers: [PsmithPricingTier] = []
    ) {
        self.inputPerMillion = inputPerMillion
        self.outputPerMillion = outputPerMillion
        self.cacheReadPerMillion = cacheReadPerMillion
        self.cacheWritePerMillion = cacheWritePerMillion
        self.tiers = tiers
    }

    private enum CodingKeys: String, CodingKey {
        case inputPerMillion, outputPerMillion, cacheReadPerMillion, cacheWritePerMillion, tiers
    }

    /// Tolerates cache entries written before `tiers` existed.
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        inputPerMillion = try c.decodeIfPresent(Double.self, forKey: .inputPerMillion)
        outputPerMillion = try c.decodeIfPresent(Double.self, forKey: .outputPerMillion)
        cacheReadPerMillion = try c.decodeIfPresent(Double.self, forKey: .cacheReadPerMillion)
        cacheWritePerMillion = try c.decodeIfPresent(Double.self, forKey: .cacheWritePerMillion)
        tiers = try c.decodeIfPresent([PsmithPricingTier].self, forKey: .tiers) ?? []
    }
}

public struct PsmithPricingTier: Sendable, Hashable, Codable {
    public let thresholdTokens: Int32
    public let inputPerMillion: Double?
    public let outputPerMillion: Double?
    public let cacheReadPerMillion: Double?
    public let cacheWritePerMillion: Double?

    public init(
        thresholdTokens: Int32,
        inputPerMillion: Double?,
        outputPerMillion: Double?,
        cacheReadPerMillion: Double?,
        cacheWritePerMillion: Double?
    ) {
        self.thresholdTokens = thresholdTokens
        self.inputPerMillion = inputPerMillion
        self.outputPerMillion = outputPerMillion
        self.cacheReadPerMillion = cacheReadPerMillion
        self.cacheWritePerMillion = cacheWritePerMillion
    }
}

extension PsmithModelPricing {
    init(from p: Psmith_V1_ModelPricing) {
        inputPerMillion      = p.hasInputPerMillionTokens      ? p.inputPerMillionTokens      : nil
        outputPerMillion     = p.hasOutputPerMillionTokens     ? p.outputPerMillionTokens     : nil
        cacheReadPerMillion  = p.hasCacheReadPerMillionTokens  ? p.cacheReadPerMillionTokens  : nil
        cacheWritePerMillion = p.hasCacheWritePerMillionTokens ? p.cacheWritePerMillionTokens : nil
        tiers = p.tiers.map { t in
            PsmithPricingTier(
                thresholdTokens: t.thresholdTokens,
                inputPerMillion: t.hasInputPerMillionTokens ? t.inputPerMillionTokens : nil,
                outputPerMillion: t.hasOutputPerMillionTokens ? t.outputPerMillionTokens : nil,
                cacheReadPerMillion: t.hasCacheReadPerMillionTokens ? t.cacheReadPerMillionTokens : nil,
                cacheWritePerMillion: t.hasCacheWritePerMillionTokens ? t.cacheWritePerMillionTokens : nil
            )
        }
    }

    /// Wire form, tiers included.
    func toProto() -> Psmith_V1_ModelPricing {
        var pr = Psmith_V1_ModelPricing()
        if let v = inputPerMillion      { pr.inputPerMillionTokens      = v }
        if let v = outputPerMillion     { pr.outputPerMillionTokens     = v }
        if let v = cacheReadPerMillion  { pr.cacheReadPerMillionTokens  = v }
        if let v = cacheWritePerMillion { pr.cacheWritePerMillionTokens = v }
        pr.tiers = tiers.map { t in
            var w = Psmith_V1_PricingTier()
            w.thresholdTokens = t.thresholdTokens
            if let v = t.inputPerMillion      { w.inputPerMillionTokens      = v }
            if let v = t.outputPerMillion     { w.outputPerMillionTokens     = v }
            if let v = t.cacheReadPerMillion  { w.cacheReadPerMillionTokens  = v }
            if let v = t.cacheWritePerMillion { w.cacheWritePerMillionTokens = v }
            return w
        }
        return pr
    }
}

public struct PsmithModelCapabilities: Sendable, Hashable, Codable {
    public let streaming: Bool
    public let thinking: Bool
    public let toolUse: Bool
    public let vision: Bool
    public let promptCaching: Bool
    public let generatesImages: Bool

    public init(
        streaming: Bool,
        thinking: Bool,
        toolUse: Bool,
        vision: Bool,
        promptCaching: Bool,
        generatesImages: Bool = false
    ) {
        self.streaming = streaming
        self.thinking = thinking
        self.toolUse = toolUse
        self.vision = vision
        self.promptCaching = promptCaching
        self.generatesImages = generatesImages
    }
}

extension PsmithModelCapabilities {
    init(from p: Psmith_V1_ModelCapabilities) {
        streaming       = p.streaming
        thinking        = p.thinking
        toolUse         = p.toolUse
        vision          = p.vision
        promptCaching   = p.promptCaching
        generatesImages = p.generatesImages
    }

    /// Zero-value caps — convenient default for "model has no capability info."
    public static let empty = PsmithModelCapabilities(
        streaming: false,
        thinking: false,
        toolUse: false,
        vision: false,
        promptCaching: false,
        generatesImages: false
    )

    /// True when no field is true. Used by callers that want to short-circuit
    /// "this model lacks capabilities" UI when no requirements are set.
    public var isEmpty: Bool {
        !(streaming || thinking || toolUse || vision || promptCaching || generatesImages)
    }

    /// Returns the names of capability fields set on `self` but missing from
    /// `actual`. Mirrors the server-side `ModelCapabilityRequirements.Names()`
    /// for shortfall checks: empty result means `actual` satisfies every
    /// requirement set on `self`.
    public func shortfall(against actual: PsmithModelCapabilities) -> [String] {
        var out: [String] = []
        if streaming       && !actual.streaming       { out.append("streaming") }
        if thinking        && !actual.thinking        { out.append("thinking") }
        if toolUse         && !actual.toolUse         { out.append("tool_use") }
        if vision          && !actual.vision          { out.append("vision") }
        if promptCaching   && !actual.promptCaching   { out.append("prompt_caching") }
        if generatesImages && !actual.generatesImages { out.append("generates_images") }
        return out
    }
}

public struct PsmithUserModel: Sendable, Identifiable, Hashable, Codable {
    public var id: String { modelID }
    public let providerID: String
    public let modelID: String
    public let displayName: String
    public let contextWindow: Int32?
    public let maxOutputTokens: Int32?
    public let pricing: PsmithModelPricing?
    public let knowledgeCutoff: String?
    public let modalities: [String]
    public let capabilities: PsmithModelCapabilities?
    public let favorite: Bool
    /// Per-model default CallSettings. Resolves below the profile layer in
    /// the merge chain — a profile's `defaultSettings.callSettings` overrides
    /// any field this layer sets.
    public let defaultSettings: PsmithCallSettings?
    /// Server-supplied UI guardrails for this model (clamped temperature
    /// ranges, locked-at values, hidden-control list). Sourced from
    /// server/modelmeta/constraints.go and empirically refreshed via
    /// cmd/discover-constraints. nil = no known constraints; the UI
    /// offers the full range and reactively renders any upstream
    /// rejection inline.
    public let constraints: PsmithModelConstraints?
    /// Where the snapshotted metadata came from: "catalog" rows can be
    /// re-synced via RefreshUserModelMetadata; "manual" and
    /// "driver" rows have nothing to refresh against. Mirrors the
    /// proto MetadataSource enum as its lowercase name.
    public let metadataSource: String
    /// This model's own cost warning threshold in USD. Nil means the
    /// user's global threshold applies.
    public let costWarningUSD: Double?

    public init(
        providerID: String,
        modelID: String,
        displayName: String,
        contextWindow: Int32?,
        maxOutputTokens: Int32?,
        pricing: PsmithModelPricing?,
        knowledgeCutoff: String?,
        modalities: [String],
        capabilities: PsmithModelCapabilities?,
        favorite: Bool,
        defaultSettings: PsmithCallSettings? = nil,
        constraints: PsmithModelConstraints? = nil,
        metadataSource: String = "manual",
        costWarningUSD: Double? = nil
    ) {
        self.providerID = providerID
        self.modelID = modelID
        self.displayName = displayName
        self.contextWindow = contextWindow
        self.maxOutputTokens = maxOutputTokens
        self.pricing = pricing
        self.knowledgeCutoff = knowledgeCutoff
        self.modalities = modalities
        self.capabilities = capabilities
        self.favorite = favorite
        self.defaultSettings = defaultSettings
        self.constraints = constraints
        self.metadataSource = metadataSource
        self.costWarningUSD = costWarningUSD
    }
}

extension PsmithUserModel {
    init(from p: Psmith_V1_UserModel) {
        providerID     = p.userModelProviderID
        modelID        = p.modelID
        displayName    = p.displayName
        contextWindow  = p.hasContextWindow  ? p.contextWindow  : nil
        maxOutputTokens = p.hasMaxOutputTokens ? p.maxOutputTokens : nil
        pricing        = p.hasPricing        ? PsmithModelPricing(from: p.pricing)        : nil
        knowledgeCutoff = p.hasKnowledgeCutoff ? p.knowledgeCutoff : nil
        modalities     = p.modalities
        capabilities   = p.hasCapabilities   ? PsmithModelCapabilities(from: p.capabilities) : nil
        favorite       = p.favorite
        defaultSettings = p.hasDefaultSettings ? PsmithCallSettings(from: p.defaultSettings) : nil
        constraints   = p.hasConstraints    ? PsmithModelConstraints(from: p.constraints)  : nil
        switch p.metadataSource {
        case .catalog:   metadataSource = "catalog"
        case .driver:    metadataSource = "driver"
        case .manual:    metadataSource = "manual"
        default:         metadataSource = "manual"
        }
        costWarningUSD = p.hasCostWarningUsd ? p.costWarningUsd : nil
    }
}

/// Per-model UI guardrails for CallSettings. Sparse — any field left
/// nil means "no known constraint." Mirrors the Go `modelmeta.Constraints`
/// + `proto Psmith_V1_ModelConstraints`. Source-of-truth table lives in
/// `server/modelmeta/constraints.go`.
public struct PsmithModelConstraints: Sendable, Hashable, Codable {
    /// Accepted temperature interval. nil = no constraint; UI offers
    /// the full slider range.
    public let temperature: PsmithRange?
    /// Dotted CallSettings field paths the model is known to reject
    /// (e.g. "openai.response_format" on some Z.AI models). UIs should
    /// hide or disable controls for any path in this list.
    public let unsupported: [String]

    public init(temperature: PsmithRange? = nil, unsupported: [String] = []) {
        self.temperature = temperature
        self.unsupported = unsupported
    }

    init(from p: Psmith_V1_ModelConstraints) {
        temperature = p.hasTemperature ? PsmithRange(from: p.temperature) : nil
        unsupported = p.unsupported
    }

    /// Convenience: true when the named field path is in `unsupported`.
    public func isUnsupported(_ path: String) -> Bool {
        unsupported.contains(path)
    }
}

/// Supported numeric range for a single setting. Min/max inclusive;
/// `lockedAt`, when set, overrides both — the only valid value is
/// exactly `lockedAt` (e.g. OpenAI's o-series + gpt-5 family lock
/// temperature at 1.0).
public struct PsmithRange: Sendable, Hashable, Codable {
    public let min: Double?
    public let max: Double?
    public let lockedAt: Double?

    public init(min: Double? = nil, max: Double? = nil, lockedAt: Double? = nil) {
        self.min = min
        self.max = max
        self.lockedAt = lockedAt
    }

    init(from p: Psmith_V1_Range) {
        min = p.hasMin ? p.min : nil
        max = p.hasMax ? p.max : nil
        lockedAt = p.hasLockedAt ? p.lockedAt : nil
    }

    /// Clamp `value` to the range. If `lockedAt` is set, returns it
    /// unconditionally. Otherwise applies min/max bounds.
    public func clamp(_ value: Double) -> Double {
        if let l = lockedAt { return l }
        var v = value
        if let lo = min, v < lo { v = lo }
        if let hi = max, v > hi { v = hi }
        return v
    }
}

public struct PsmithDiscoveredModel: Sendable, Identifiable, Hashable {
    public var id: String { modelID }
    public let modelID: String
    public let displayName: String
    public let contextWindow: Int32?
    public let pricing: PsmithModelPricing?
    public let capabilities: PsmithModelCapabilities?
    public let alreadyEnabled: Bool

    public init(
        modelID: String,
        displayName: String,
        contextWindow: Int32? = nil,
        pricing: PsmithModelPricing? = nil,
        capabilities: PsmithModelCapabilities? = nil,
        alreadyEnabled: Bool = false
    ) {
        self.modelID = modelID
        self.displayName = displayName
        self.contextWindow = contextWindow
        self.pricing = pricing
        self.capabilities = capabilities
        self.alreadyEnabled = alreadyEnabled
    }
}

extension PsmithDiscoveredModel {
    init(from p: Psmith_V1_DiscoveredModel) {
        modelID       = p.modelID
        displayName   = p.displayName
        contextWindow = p.hasContextWindow ? p.contextWindow : nil
        pricing       = p.hasPricing       ? PsmithModelPricing(from: p.pricing)        : nil
        capabilities  = p.hasCapabilities  ? PsmithModelCapabilities(from: p.capabilities) : nil
        alreadyEnabled = p.alreadyEnabled
    }
}

// MARK: - Test results

/// Outcome of a "Test provider" action — verifies auth + reachability via
/// the driver's DiscoverModels. Server packs failures into the response so
/// clients can render them inline next to successful results.
public struct PsmithProviderTestResult: Sendable, Hashable {
    public let ok: Bool
    public let errorMessage: String
    public let modelCount: Int32
    public let latencyMs: Int64

    public init(ok: Bool, errorMessage: String, modelCount: Int32, latencyMs: Int64) {
        self.ok = ok
        self.errorMessage = errorMessage
        self.modelCount = modelCount
        self.latencyMs = latencyMs
    }
}

extension PsmithProviderTestResult {
    init(from p: Psmith_V1_TestUserModelProviderResponse) {
        ok = p.ok
        errorMessage = p.errorMessage
        modelCount = p.modelCount
        latencyMs = p.latencyMs
    }
}

/// Outcome of a "Test model" action — sends a tiny "Reply with the single
/// word OK." prompt and reports latency, tokens, and a sample of the reply.
public struct PsmithModelTestResult: Sendable, Hashable {
    public let ok: Bool
    public let errorMessage: String
    public let latencyMs: Int64
    public let inputTokens: Int32
    public let outputTokens: Int32
    public let sampleText: String

    public init(ok: Bool, errorMessage: String, latencyMs: Int64,
                inputTokens: Int32, outputTokens: Int32, sampleText: String) {
        self.ok = ok
        self.errorMessage = errorMessage
        self.latencyMs = latencyMs
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.sampleText = sampleText
    }
}

extension PsmithModelTestResult {
    init(from p: Psmith_V1_TestUserModelResponse) {
        ok = p.ok
        errorMessage = p.errorMessage
        latencyMs = p.latencyMs
        inputTokens = p.inputTokens
        outputTokens = p.outputTokens
        sampleText = p.sampleText
    }
}


// MARK: - Capability probe

/// What one capability probe learned.
public enum PsmithProbeOutcome: Sendable, Hashable {
    /// The model demonstrated it.
    case supported
    /// The upstream refused in a way that named the capability. Reported, but
    /// never acted on: a probe can switch a capability on and never off.
    case unsupported
    /// Could not tell. Every network failure, timeout and ambiguous reply
    /// lands here, so a bad minute is never recorded as a fact about a model.
    case inconclusive
    /// Not worth probing. Distinct from inconclusive on purpose: "we did not
    /// ask" and "we asked and could not tell" are different answers.
    case skipped
}

public struct PsmithCapabilityProbeResult: Sendable, Hashable, Identifiable {
    /// One of the ModelCapabilities field names.
    public let capability: String
    public let outcome: PsmithProbeOutcome
    /// Human-readable reason. For a refusal this is the upstream's own first
    /// line, usually the most useful thing anyone will read.
    public let detail: String
    public let latencyMs: Int64

    public var id: String { capability }

    /// "tool_use" reads badly in a list of otherwise prose labels.
    public var displayName: String {
        capability.split(separator: "_").map(\.capitalized).joined(separator: " ")
    }

    public init(capability: String, outcome: PsmithProbeOutcome, detail: String, latencyMs: Int64) {
        self.capability = capability
        self.outcome = outcome
        self.detail = detail
        self.latencyMs = latencyMs
    }
}

public struct PsmithCapabilityProbe: Sendable, Hashable {
    public let results: [PsmithCapabilityProbeResult]
    /// Capabilities as they now stand: the merged set when applied, the stored
    /// set on a dry run.
    public let capabilities: PsmithModelCapabilities
    /// Names the probe switched on. Empty means the definition already agreed
    /// with reality.
    public let enabled: [String]
    /// Names the definition claims but the probe saw refused. Surfaced for the
    /// user to act on; the server never clears a flag itself.
    public let contradicted: [String]

    public init(
        results: [PsmithCapabilityProbeResult],
        capabilities: PsmithModelCapabilities,
        enabled: [String],
        contradicted: [String]
    ) {
        self.results = results
        self.capabilities = capabilities
        self.enabled = enabled
        self.contradicted = contradicted
    }
}

extension PsmithProbeOutcome {
    init(from p: Psmith_V1_ProbeOutcome) {
        switch p {
        case .supported: self = .supported
        case .unsupported: self = .unsupported
        case .skipped: self = .skipped
        default: self = .inconclusive
        }
    }
}

extension PsmithCapabilityProbeResult {
    init(from p: Psmith_V1_CapabilityProbeResult) {
        capability = p.capability
        outcome = PsmithProbeOutcome(from: p.outcome)
        detail = p.detail
        latencyMs = p.latencyMs
    }
}

extension PsmithCapabilityProbe {
    init(from p: Psmith_V1_ProbeUserModelResponse) {
        results = p.results.map(PsmithCapabilityProbeResult.init(from:))
        capabilities = PsmithModelCapabilities(from: p.capabilities)
        enabled = p.enabled
        contradicted = p.contradicted
    }
}
