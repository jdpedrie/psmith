import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The Usage pane on a fake server: the total and the rows it answers
/// with, and the window each range asks for.
@Suite(.serialized)
@MainActor
struct UsagePaneTests {
    static let size = CGSize(width: 1052, height: 640)
    private static let method = "ModelProvidersService/ListProviderCosts"

    nonisolated private static func cost(_ id: String, _ label: String, _ type: String, _ usd: Double, turns: Int64) -> Psmith_V1_ProviderCost {
        var c = Psmith_V1_ProviderCost()
        c.providerID = id
        c.providerLabel = label
        c.providerType = type
        c.totalCostUsd = usd
        c.eventCount = turns
        return c
    }

    nonisolated private static func spending() -> Psmith_V1_ListProviderCostsResponse {
        var out = Psmith_V1_ListProviderCostsResponse()
        out.providers = [
            cost("p-1", "Anthropic", "anthropic", 12.5, turns: 41),
            cost("p-2", "Local", "openai-compatible", 0.25, turns: 1),
            cost("p-3", "Gemini", "google", 0, turns: 0),
            cost("p-4", "Bench rig", "harness", 3, turns: 7),
        ]
        out.grandTotalUsd = 15.75
        return out
    }

    private func asked(_ backend: FakeBackend) -> [Psmith_V1_ListProviderCostsRequest] {
        backend.requests(Self.method, as: Psmith_V1_ListProviderCostsRequest.self)
    }

    private func daysBack(_ req: Psmith_V1_ListProviderCostsRequest) -> Double {
        Date().timeIntervalSince(req.since.date) / 86_400
    }

    @Test
    func theTotalAndEachProvidersShareComeFromTheServer() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.stub(Self.method, Self.spending())
        let world = BenchWorld(backend: backend)
        let bench = await world.mount(CostSettingsView(), size: Self.size)
        defer { bench.close() }
        await bench.waitForLabel("$15.75")
        #expect(bench.has("Spent in the last 30 days"))
        #expect(Bench.isSelected(bench.control("Month")))
        for text in ["Anthropic · 41 turns", "$12.50", "OpenAI-compatible · 1 turn", "$0.25", "Google · no turns in this range", "$0.00", "harness · 7 turns", "$3.00"] {
            #expect(bench.has(text), "missing “\(text)”")
        }
        let first = try #require(asked(backend).first)
        #expect(first.hasSince && !first.hasUntil, "a trailing window has no end")
        #expect(abs(daysBack(first) - 30) < 0.01)
        bench.snapshot("month")
    }

    @Test
    func eachRangeAsksForItsOwnWindowAndRefreshAsksAgain() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.stub(Self.method, Self.spending())
        let world = BenchWorld(backend: backend)
        let bench = await world.mount(CostSettingsView(), size: Self.size)
        defer { bench.close() }
        await bench.waitForLabel("$15.75")
        for (label, headline, days) in [("Day", "Spent in the last 24 hours", 1.0), ("Week", "Spent in the last 7 days", 7),
                                        ("Year", "Spent in the last 365 days", 365), ("Month", "Spent in the last 30 days", 30)] {
            let before = asked(backend).count
            await bench.click(label)
            await bench.waitForLabel(headline)
            await bench.waitFor("\(label) never asked the server") { asked(backend).count == before + 1 }
            let req = try #require(asked(backend).last)
            #expect(abs(daysBack(req) - days) < 0.01, "\(label) asked for \(daysBack(req)) days")
            #expect(Bench.isSelected(bench.control(label)))
        }
        let before = asked(backend).count
        await bench.click("Refresh")
        await bench.waitFor("Refresh never asked the server") { asked(backend).count == before + 1 }
    }

    @Test
    func aCustomRangeSendsWholeDaysAndPutsReversedDatesInOrder() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.stub(Self.method, Self.spending())
        let world = BenchWorld(backend: backend)
        let bench = await world.mount(CostSettingsView(), size: Self.size)
        defer { bench.close() }
        await bench.waitForLabel("$15.75")
        #expect(bench.field("From") == nil, "the dates belong to Custom")
        await bench.click("Custom")
        await bench.waitFor("the date fields never showed") { bench.field("From") != nil && bench.field("To") != nil }
        let day = DateFormatter()
        day.dateFormat = "yyyy-MM-dd"
        #expect(bench.field("To")?.stringValue == day.string(from: Date()), "the range starts ending today")

        // Typed the wrong way round: the later day becomes the end.
        await bench.fill("From", "2026-02-09")
        await bench.fill("To", "2026-01-05")
        await bench.submit("To")
        await bench.waitFor("the dates weren't put in order") {
            bench.field("From")?.stringValue == "2026-01-05" && bench.field("To")?.stringValue == "2026-02-09"
        }
        await bench.waitFor("the range never asked the server") {
            guard let req = asked(backend).last, req.hasUntil else { return false }
            return day.string(from: req.since.date) == "2026-01-05"
        }
        let req = try #require(asked(backend).last)
        let cal = Calendar.current
        #expect(req.since.date == cal.startOfDay(for: try #require(day.date(from: "2026-01-05"))))
        // The end is exclusive, so the last day is sent as the start of the next.
        #expect(req.until.date == cal.startOfDay(for: try #require(day.date(from: "2026-02-10"))))
        #expect(bench.has("Spent from Jan 5 to Feb 9, 2026"))
        bench.snapshot("custom-range")

        // A date that isn't one leaves the range as it was.
        let count = asked(backend).count
        await bench.fill("From", "last tuesday")
        await bench.submit("From")
        await bench.waitFor("the bad date wasn't put back") { bench.field("From")?.stringValue == "2026-01-05" }
        #expect(asked(backend).count == count)
    }

    @Test
    func noSpendingAndAFailedLoadEachSaySo() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var small = Psmith_V1_ListProviderCostsResponse()
        small.grandTotalUsd = 0.0042
        backend.stub(Self.method, small)
        let world = BenchWorld(backend: backend)
        let bench = await world.mount(CostSettingsView(), size: Self.size)
        defer { bench.close() }
        await bench.waitForLabel("No spending in this range yet.")
        // Under a cent the total keeps its first significant digit.
        #expect(bench.has("$0.004"))
        bench.snapshot("empty")

        backend.fail(Self.method, code: "unavailable", "psmithd is restarting")
        await bench.click("Refresh")
        await bench.waitForLabel("Couldn't load spending")
        #expect(bench.has(containing: "psmithd is restarting"))
        bench.snapshot("failed")

        // The next good answer clears the banner.
        backend.stub(Self.method, Self.spending())
        await bench.click("Refresh")
        await bench.waitForLabel("$15.75")
        #expect(!bench.has("Couldn't load spending"))
    }
}
