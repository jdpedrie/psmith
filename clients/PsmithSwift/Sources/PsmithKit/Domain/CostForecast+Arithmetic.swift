import Foundation

extension CostForecast {
    /// The sum behind the figure `warning(at:)` shows at `date`, as a
    /// tooltip: "150,000 input tokens at $6.25 per million (cache
    /// write). Warning level $0.50." once the cache is gone, and
    /// "980,000 cached tokens at $0.50 per million and 4,800 new at
    /// $6.25. Warning level $0.50." while it lives.
    ///
    /// The rates are the ones the server priced with: cached tokens at
    /// the cache-read rate, everything else at the cache-write rate,
    /// each falling back to the input rate when the model has none.
    /// The wording lives here so Mac and web say the same thing.
    public func arithmetic(at date: Date = Date()) -> String {
        let writeRate = cacheWritePerMillion ?? inputPerMillion
        let level = "Warning level \(Self.formatDollars(thresholdUSD))."
        let cached = min(max(cachedTokens, 0), inputTokens)
        guard isWarm(at: date), cached > 0 else {
            let note = cacheWritePerMillion == nil ? "" : " (cache write)"
            return "\(Self.tokens(inputTokens, "input")) at \(Self.formatDollars(writeRate)) per million\(note). \(level)"
        }
        let readRate = cacheReadPerMillion ?? inputPerMillion
        let fresh = inputTokens - cached
        let cachedPart = "\(Self.tokens(cached, "cached")) at \(Self.formatDollars(readRate)) per million"
        guard fresh > 0 else { return "\(cachedPart). \(level)" }
        return "\(cachedPart) and \(Self.grouped(fresh)) new at \(Self.formatDollars(writeRate)). \(level)"
    }

    /// "$6.25", "$0.075": two decimals, more only when the figure has
    /// them (a rate of $0.075 a million must not read $0.08).
    public static func formatDollars(_ usd: Double) -> String {
        var s = String(format: "%.4f", locale: Locale(identifier: "en_US_POSIX"), usd)
        while s.hasSuffix("0"), s.count - (s.firstIndex(of: ".").map { s.distance(from: s.startIndex, to: $0) } ?? 0) > 3 {
            s.removeLast()
        }
        return "$" + s
    }

    /// "150,000". Grouped by hand: the wording is the same in every
    /// locale, like the label's.
    static func grouped(_ n: Int32) -> String {
        let digits = String(abs(Int(n)))
        var out = ""
        for (i, ch) in digits.enumerated() {
            if i > 0, (digits.count - i) % 3 == 0 { out.append(",") }
            out.append(ch)
        }
        return n < 0 ? "-" + out : out
    }

    private static func tokens(_ n: Int32, _ kind: String) -> String {
        "\(grouped(n)) \(kind) \(n == 1 ? "token" : "tokens")"
    }
}
