import Foundation
import Testing
@testable import PsmithKit

/// Pure tests for the cost label's tooltip sentence. No server.
@Suite("CostForecast arithmetic")
struct CostForecastArithmeticTests {
    private let t0 = Date(timeIntervalSince1970: 1_800_000_000)

    private func forecast(
        threshold: Double = 0.50,
        expiresIn: TimeInterval? = nil,
        input: Int32 = 150_000,
        cached: Int32 = 0,
        rate: Double = 5,
        read: Double? = 0.50,
        write: Double? = 6.25
    ) -> CostForecast {
        CostForecast(
            thresholdUSD: threshold, thresholdSource: .globalShare, sharePercent: 10,
            warmCostUSD: 0.08, coldCostUSD: 0.94,
            cacheExpiresAt: expiresIn.map { t0.addingTimeInterval($0) }, coldReason: .expired,
            inputTokens: input, cachedTokens: cached,
            inputPerMillion: rate, cacheReadPerMillion: read, cacheWritePerMillion: write
        )
    }

    @Test("cold: the whole prompt at the cache-write rate")
    func cold() {
        #expect(forecast().arithmetic(at: t0)
            == "150,000 input tokens at $6.25 per million (cache write). Warning level $0.50.")
    }

    @Test("cold with no cache-write rate prices at the input rate and says nothing about a write")
    func coldWithoutAWriteRate() {
        #expect(forecast(write: nil).arithmetic(at: t0)
            == "150,000 input tokens at $5.00 per million. Warning level $0.50.")
    }

    @Test("warm: cached tokens at the read rate and the rest at the write rate")
    func warm() {
        let f = forecast(expiresIn: 240, input: 984_800, cached: 980_000)
        #expect(f.arithmetic(at: t0)
            == "980,000 cached tokens at $0.50 per million and 4,800 new at $6.25. Warning level $0.50.")
    }

    @Test("warm rates fall back to the input rate")
    func warmFallsBackToTheInputRate() {
        let f = forecast(expiresIn: 240, input: 984_800, cached: 980_000, read: nil, write: nil)
        #expect(f.arithmetic(at: t0)
            == "980,000 cached tokens at $5.00 per million and 4,800 new at $5.00. Warning level $0.50.")
    }

    @Test("the sentence turns cold at the expiry instant, like the label")
    func turnsColdAtExpiry() {
        let f = forecast(expiresIn: 240, input: 984_800, cached: 980_000)
        #expect(f.arithmetic(at: t0.addingTimeInterval(239.9)).hasPrefix("980,000 cached tokens"))
        #expect(f.arithmetic(at: t0.addingTimeInterval(240))
            == "984,800 input tokens at $6.25 per million (cache write). Warning level $0.50.")
    }

    @Test("a live cache that serves nothing reads as the cold sum")
    func warmWithNothingCached() {
        #expect(forecast(expiresIn: 240).arithmetic(at: t0)
            == "150,000 input tokens at $6.25 per million (cache write). Warning level $0.50.")
    }

    @Test("a fully cached prompt has no new part")
    func fullyCached() {
        let f = forecast(expiresIn: 240, input: 150_000, cached: 150_000)
        #expect(f.arithmetic(at: t0) == "150,000 cached tokens at $0.50 per million. Warning level $0.50.")
    }

    @Test("more cached than input is clamped to the prompt")
    func cachedIsClamped() {
        let f = forecast(expiresIn: 240, input: 1_000, cached: 9_000)
        #expect(f.arithmetic(at: t0) == "1,000 cached tokens at $0.50 per million. Warning level $0.50.")
    }

    @Test("dollars keep the decimals a small rate needs")
    func dollars() {
        #expect(CostForecast.formatDollars(6.25) == "$6.25")
        #expect(CostForecast.formatDollars(5) == "$5.00")
        #expect(CostForecast.formatDollars(0.075) == "$0.075")
        #expect(CostForecast.formatDollars(0.0375) == "$0.0375")
        #expect(CostForecast.formatDollars(0.5) == "$0.50")
        #expect(CostForecast.formatDollars(12) == "$12.00")
        #expect(forecast(threshold: 0.005).arithmetic(at: t0).hasSuffix("Warning level $0.005."))
    }

    @Test("token counts group in threes and one token is singular")
    func grouping() {
        #expect(CostForecast.grouped(0) == "0")
        #expect(CostForecast.grouped(999) == "999")
        #expect(CostForecast.grouped(1_000) == "1,000")
        #expect(CostForecast.grouped(12_345_678) == "12,345,678")
        #expect(forecast(input: 1).arithmetic(at: t0).hasPrefix("1 input token at"))
    }
}
