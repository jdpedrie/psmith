import Foundation

/// One change the server's price refresher made to an enabled model's
/// prices (ADR-0023), shown as a note until the user dismisses it.
public struct PsmithModelPriceChange: Sendable, Hashable, Identifiable, Codable {
    public let id: String
    public let providerID: String
    public let modelID: String
    public let displayName: String
    /// The prices as the user last saw them, and as they are now.
    public let oldPricing: PsmithModelPricing
    public let newPricing: PsmithModelPricing
    public let changedAt: Date

    public init(id: String, providerID: String, modelID: String, displayName: String,
                oldPricing: PsmithModelPricing, newPricing: PsmithModelPricing, changedAt: Date) {
        self.id = id
        self.providerID = providerID
        self.modelID = modelID
        self.displayName = displayName
        self.oldPricing = oldPricing
        self.newPricing = newPricing
        self.changedAt = changedAt
    }

    /// The note's heading.
    public var title: String { "\(displayName) price changed" }

    /// One line per price that moved: "Input $15 → $12 per 1M tokens".
    /// Here and not in a view so the Mac, iOS and anything else that
    /// shows a note word it the same way.
    public var lines: [String] {
        let pairs: [(String, Double?, Double?)] = [
            ("Input", oldPricing.inputPerMillion, newPricing.inputPerMillion),
            ("Output", oldPricing.outputPerMillion, newPricing.outputPerMillion),
            ("Cache read", oldPricing.cacheReadPerMillion, newPricing.cacheReadPerMillion),
            ("Cache write", oldPricing.cacheWritePerMillion, newPricing.cacheWritePerMillion),
        ]
        return pairs.compactMap { name, old, new in
            old == new ? nil : "\(name) \(Self.amount(old)) → \(Self.amount(new)) per 1M tokens"
        }
    }

    /// Whole dollars bare, cents to two places, and a sub-cent price in
    /// full: $0.0375 rounded to cents would read as a different price.
    static func amount(_ value: Double?) -> String {
        guard let value else { return "none" }
        if value == value.rounded() { return "$" + String(Int(value)) }
        let cents = (value * 100).rounded() / 100
        if abs(cents - value) < 1e-9 { return "$" + String(format: "%.2f", value) }
        var s = String(format: "%.6f", value)
        while s.hasSuffix("0") { s.removeLast() }
        return "$" + s
    }
}

extension PsmithModelPriceChange {
    init(from p: Psmith_V1_ModelPriceChange) {
        id = p.id
        providerID = p.userModelProviderID
        modelID = p.modelID
        displayName = p.displayName
        oldPricing = PsmithModelPricing(from: p.oldPricing)
        newPricing = PsmithModelPricing(from: p.newPricing)
        changedAt = p.changedAt.date
    }
}
