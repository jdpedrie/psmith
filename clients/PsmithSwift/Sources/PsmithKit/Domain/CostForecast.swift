import Foundation

/// The server's prediction of what the next message's input will cost,
/// with the threshold past which the composer warns. Mirror of the
/// `CostForecast` proto; a forecast the server marks unavailable never
/// becomes one of these (the repository returns nil).
///
/// Two costs, because the answer depends on the provider's prompt
/// cache: `warmCostUSD` while it lives, `coldCostUSD` once it is gone.
/// `cacheExpiresAt` is when it goes.
public struct CostForecast: Sendable, Hashable {
    public enum ThresholdSource: String, Sendable, Hashable {
        /// The model's own override.
        case model
        /// The user's fixed amount.
        case globalFixed
        /// The user's share of the model's input price.
        case globalShare
    }

    public enum ColdReason: String, Sendable, Hashable {
        /// No cache to lose: nothing caches, caching is off, or the
        /// history changed since the last reply.
        case none
        /// The cache lifetime ran out, or will at `cacheExpiresAt`.
        case expired
        /// The model about to be sent to is not the one that produced
        /// the last reply.
        case modelChanged
    }

    public let thresholdUSD: Double
    public let thresholdSource: ThresholdSource
    /// The percent applied, when `thresholdSource` is `.globalShare`.
    public let sharePercent: Double?

    public let warmCostUSD: Double
    public let coldCostUSD: Double
    /// Nil when there is no live cache: it already expired, the model
    /// changed, or nothing caches.
    public let cacheExpiresAt: Date?
    public let coldReason: ColdReason

    /// The whole predicted prompt, and the part of it a live cache
    /// serves. Rates are USD per million tokens. A nil cache-read rate
    /// means cached tokens price at the input rate; a nil cache-write
    /// rate means uncached tokens do.
    public let inputTokens: Int32
    public let cachedTokens: Int32
    public let inputPerMillion: Double
    public let cacheReadPerMillion: Double?
    public let cacheWritePerMillion: Double?

    public init(
        thresholdUSD: Double,
        thresholdSource: ThresholdSource,
        sharePercent: Double? = nil,
        warmCostUSD: Double,
        coldCostUSD: Double,
        cacheExpiresAt: Date? = nil,
        coldReason: ColdReason = .none,
        inputTokens: Int32 = 0,
        cachedTokens: Int32 = 0,
        inputPerMillion: Double = 0,
        cacheReadPerMillion: Double? = nil,
        cacheWritePerMillion: Double? = nil
    ) {
        self.thresholdUSD = thresholdUSD
        self.thresholdSource = thresholdSource
        self.sharePercent = sharePercent
        self.warmCostUSD = warmCostUSD
        self.coldCostUSD = coldCostUSD
        self.cacheExpiresAt = cacheExpiresAt
        self.coldReason = coldReason
        self.inputTokens = inputTokens
        self.cachedTokens = cachedTokens
        self.inputPerMillion = inputPerMillion
        self.cacheReadPerMillion = cacheReadPerMillion
        self.cacheWritePerMillion = cacheWritePerMillion
    }

    /// True while the provider cache is predicted to be alive.
    public func isWarm(at date: Date) -> Bool {
        guard let cacheExpiresAt else { return false }
        return date < cacheExpiresAt
    }

    /// The cost that applies at `date`: warm before the cache expires,
    /// cold from that moment on.
    public func cost(at date: Date) -> Double {
        isWarm(at: date) ? warmCostUSD : coldCostUSD
    }

    /// What the composer shows at `date`, or nil for nothing. A warning
    /// shows only when the applicable cost is strictly over the
    /// threshold. It carries a reason only when the cold cost is the
    /// one shown; a warm send that is over the threshold is just
    /// expensive.
    public func warning(at date: Date = Date()) -> CostWarning? {
        let warm = isWarm(at: date)
        let amount = warm ? warmCostUSD : coldCostUSD
        guard amount > thresholdUSD else { return nil }
        guard !warm else { return CostWarning(amountUSD: amount, reason: .none) }
        switch coldReason {
        case .expired: return CostWarning(amountUSD: amount, reason: .cacheExpired)
        case .modelChanged: return CostWarning(amountUSD: amount, reason: .modelChanged)
        case .none: return CostWarning(amountUSD: amount, reason: .none)
        }
    }

    /// The next moment after `date` at which `warning(at:)` can give a
    /// different answer, or nil when it never will. Views schedule one
    /// refresh for this instead of polling.
    public func nextChange(after date: Date = Date()) -> Date? {
        guard let cacheExpiresAt, cacheExpiresAt > date else { return nil }
        return cacheExpiresAt
    }
}

extension CostForecast {
    /// Nil when the server had nothing to price.
    init?(from p: Psmith_V1_CostForecast) {
        guard p.available else { return nil }
        let source: ThresholdSource
        switch p.thresholdSource {
        case .model: source = .model
        case .globalFixed: source = .globalFixed
        case .globalShare: source = .globalShare
        default: return nil
        }
        let reason: ColdReason
        switch p.coldReason {
        case .expired: reason = .expired
        case .modelChanged: reason = .modelChanged
        default: reason = .none
        }
        self.init(
            thresholdUSD: p.thresholdUsd,
            thresholdSource: source,
            sharePercent: p.hasSharePercent ? p.sharePercent : nil,
            warmCostUSD: p.warmCostUsd,
            coldCostUSD: p.coldCostUsd,
            cacheExpiresAt: p.hasCacheExpiresAt ? p.cacheExpiresAt.date : nil,
            coldReason: reason,
            inputTokens: p.inputTokens,
            cachedTokens: p.cachedTokens,
            inputPerMillion: p.inputPerMillionTokens,
            cacheReadPerMillion: p.hasCacheReadPerMillionTokens ? p.cacheReadPerMillionTokens : nil,
            cacheWritePerMillion: p.hasCacheWritePerMillionTokens ? p.cacheWritePerMillionTokens : nil
        )
    }
}

/// The composer's cost label. The wordings live here so iOS, Mac and
/// web say the same thing.
public struct CostWarning: Sendable, Hashable {
    public enum Reason: String, Sendable, Hashable {
        /// Over the threshold with nothing to blame.
        case none
        case cacheExpired
        case modelChanged
    }

    public let amountUSD: Double
    public let reason: Reason

    public init(amountUSD: Double, reason: Reason) {
        self.amountUSD = amountUSD
        self.reason = reason
    }

    /// "$0.94". Two decimals. Below one cent, "under $0.01".
    public static func formatAmount(_ usd: Double) -> String {
        guard usd >= 0.01 else { return "under $0.01" }
        return String(format: "$%.2f", locale: Locale(identifier: "en_US_POSIX"), usd)
    }

    /// "about $0.94", or "under $0.01". The phone's short form.
    public var shortLabel: String {
        Self.approximate(amountUSD)
    }

    /// "Cache expired · about $0.94", "Model changed · about $0.94",
    /// "About $0.52 to send".
    public var label: String {
        switch reason {
        case .cacheExpired: return "Cache expired · \(shortLabel)"
        case .modelChanged: return "Model changed · \(shortLabel)"
        case .none: return Self.capitalized(shortLabel) + " to send"
        }
    }

    /// "Cache expired, about $0.94 to send".
    public var accessibilityLabel: String {
        switch reason {
        case .cacheExpired: return "Cache expired, \(shortLabel) to send"
        case .modelChanged: return "Model changed, \(shortLabel) to send"
        case .none: return Self.capitalized(shortLabel) + " to send"
        }
    }

    private static func approximate(_ usd: Double) -> String {
        usd >= 0.01 ? "about \(formatAmount(usd))" : formatAmount(usd)
    }

    private static func capitalized(_ s: String) -> String {
        s.prefix(1).uppercased() + s.dropFirst()
    }
}

/// The cost warning threshold for one model, resolved the way the
/// server resolves it. Settings screens use it to show what a global
/// setting comes to for a given model without a round trip.
public struct CostThreshold: Sendable, Hashable {
    public let usd: Double
    public let source: CostForecast.ThresholdSource

    /// The model's override, else the fixed amount, else the share of
    /// the model's flat input price. Nil when share mode has no input
    /// price to take a share of.
    public static func resolve(preferences: PsmithUserPreferences, model: PsmithUserModel) -> CostThreshold? {
        resolve(preferences: preferences, modelOverrideUSD: model.costWarningUSD, inputPerMillion: model.pricing?.inputPerMillion)
    }

    public static func resolve(preferences: PsmithUserPreferences, modelOverrideUSD: Double?, inputPerMillion: Double?) -> CostThreshold? {
        if let modelOverrideUSD, modelOverrideUSD > 0 {
            return CostThreshold(usd: modelOverrideUSD, source: .model)
        }
        switch preferences.costWarningMode {
        case .fixed:
            guard preferences.costWarningFixedUSD > 0 else { return nil }
            return CostThreshold(usd: preferences.costWarningFixedUSD, source: .globalFixed)
        case .share:
            guard let inputPerMillion, inputPerMillion > 0, preferences.costWarningSharePercent > 0 else { return nil }
            return CostThreshold(usd: preferences.costWarningSharePercent / 100 * inputPerMillion, source: .globalShare)
        }
    }
}

/// The context meter: how full the conversation is against the user's
/// warning level.
public struct ContextMeter: Sendable, Hashable {
    public enum State: String, Sendable, Hashable {
        case normal
        /// From 90% of the warning level.
        case near
        /// At or past it.
        case over
    }

    /// Tokens over warning level, capped at 1. 0 when no level is set.
    public let fraction: Double
    public let state: State

    public static let nearFraction = 0.9

    public init(fraction: Double, state: State) {
        self.fraction = fraction
        self.state = state
    }

    /// `warningLevel` 0 (or less) means the user set none: the meter
    /// reads empty rather than guessing a scale.
    public static func evaluate(tokens: Int32?, warningLevel: Int32) -> ContextMeter {
        guard warningLevel > 0, let tokens, tokens > 0 else {
            return ContextMeter(fraction: 0, state: .normal)
        }
        let raw = Double(tokens) / Double(warningLevel)
        let state: State = raw >= 1 ? .over : (raw >= nearFraction ? .near : .normal)
        return ContextMeter(fraction: min(raw, 1), state: state)
    }
}
