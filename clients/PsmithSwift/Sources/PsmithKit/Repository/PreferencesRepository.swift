import Foundation
import Connect

/// How the global cost warning threshold is derived. A model's own
/// override (`PsmithUserModel.costWarningUSD`) beats both.
public enum PsmithCostWarningMode: String, Sendable, Hashable, Codable, CaseIterable {
    /// A percent of the model's input price per million tokens, read
    /// as dollars: 10% of $5/M is $0.50.
    case share
    /// One dollar amount for every model.
    case fixed
}

/// Per-user preferences stored on the server, so every device the user
/// signs in on reads the same values. Mirror of `UserPreferences`.
public struct PsmithUserPreferences: Sendable, Hashable, Codable {
    /// Conversation context size past which the clients warn; 0 = off.
    public var contextWarningTokens: Int32
    public var costWarningMode: PsmithCostWarningMode
    /// Share mode's percent, in (0, 1000].
    public var costWarningSharePercent: Double
    /// Fixed mode's threshold in USD, > 0.
    public var costWarningFixedUSD: Double

    public static let defaultCostWarningSharePercent = 10.0
    public static let defaultCostWarningFixedUSD = 0.50
    public static let maxCostWarningSharePercent = 1000.0

    public init(
        contextWarningTokens: Int32 = 0,
        costWarningMode: PsmithCostWarningMode = .share,
        costWarningSharePercent: Double = PsmithUserPreferences.defaultCostWarningSharePercent,
        costWarningFixedUSD: Double = PsmithUserPreferences.defaultCostWarningFixedUSD
    ) {
        self.contextWarningTokens = contextWarningTokens
        self.costWarningMode = costWarningMode
        self.costWarningSharePercent = costWarningSharePercent
        self.costWarningFixedUSD = costWarningFixedUSD
    }

    public static let defaults = PsmithUserPreferences()

    // A copy cached by a build that predates a field has no key for it.
    // Missing keys take the default so the cache stays readable.
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let d = PsmithUserPreferences.defaults
        contextWarningTokens = try c.decodeIfPresent(Int32.self, forKey: .contextWarningTokens) ?? d.contextWarningTokens
        costWarningMode = try c.decodeIfPresent(PsmithCostWarningMode.self, forKey: .costWarningMode) ?? d.costWarningMode
        costWarningSharePercent = try c.decodeIfPresent(Double.self, forKey: .costWarningSharePercent) ?? d.costWarningSharePercent
        costWarningFixedUSD = try c.decodeIfPresent(Double.self, forKey: .costWarningFixedUSD) ?? d.costWarningFixedUSD
    }
}

extension PsmithUserPreferences {
    init(from p: Psmith_V1_UserPreferences) {
        self.init(
            contextWarningTokens: p.contextWarningTokens,
            costWarningMode: p.costWarningMode == .fixed ? .fixed : .share,
            costWarningSharePercent: p.costWarningSharePercent,
            costWarningFixedUSD: p.costWarningFixedUsd
        )
    }
}

public final class PreferencesRepository: Sendable {
    private let client: Psmith_V1_PreferencesServiceClientInterface
    private let cache: PsmithCache?

    public init(client: Psmith_V1_PreferencesServiceClientInterface, cache: PsmithCache? = nil) {
        self.client = client
        self.cache = cache
    }

    /// The server's values (cached on success), falling back to the
    /// last cached copy when the server can't be reached.
    public func get() async throws -> PsmithUserPreferences {
        // Read at launch alongside the other launch loads, so bounded
        // like them (see RPCTimeout.swift).
        let resp = try? await withRPCTimeout(seconds: 6) { [client] in
            await client.getPreferences(request: Psmith_V1_GetPreferencesRequest(), headers: [:])
        }
        if let msg = resp?.message {
            let prefs = PsmithUserPreferences(from: msg.preferences)
            await store(prefs)
            return prefs
        }
        if let cached = await cachedGet() { return cached }
        throw resp?.error.map(PsmithError.from) ?? .missingPayload("get preferences")
    }

    public func cachedGet() async -> PsmithUserPreferences? {
        guard let cache else { return nil }
        return await cache.get(PsmithUserPreferences.self, kind: CacheKind.preferences, id: "me")
    }

    /// Sparse: nil leaves the stored value alone. Returns everything
    /// stored after the write.
    public func update(
        contextWarningTokens: Int32? = nil,
        costWarningMode: PsmithCostWarningMode? = nil,
        costWarningSharePercent: Double? = nil,
        costWarningFixedUSD: Double? = nil
    ) async throws -> PsmithUserPreferences {
        var req = Psmith_V1_UpdatePreferencesRequest()
        if let v = contextWarningTokens { req.contextWarningTokens = v }
        if let v = costWarningMode { req.costWarningMode = v == .fixed ? .fixed : .share }
        if let v = costWarningSharePercent { req.costWarningSharePercent = v }
        if let v = costWarningFixedUSD { req.costWarningFixedUsd = v }
        let resp = await client.updatePreferences(request: req, headers: [:])
        guard let msg = resp.message else {
            throw resp.error.map(PsmithError.from) ?? .missingPayload("update preferences")
        }
        let prefs = PsmithUserPreferences(from: msg.preferences)
        await store(prefs)
        return prefs
    }

    private func store(_ prefs: PsmithUserPreferences) async {
        guard let cache else { return }
        try? await cache.set(prefs, kind: CacheKind.preferences, id: "me", capBytes: CachePreferences.capBytes)
    }
}
