import Foundation
import HealthKit
import XCTest
@testable import PsmithiOS
import PsmithKit

/// A health store with known contents. It filters by date, sorts and
/// limits the way HealthKit does, and records every call so a test can
/// check the query a handler built.
final class FakeHealthStore: HealthStoring, @unchecked Sendable {
    struct SampleCall: Equatable {
        let type: String
        let start: Date?
        let end: Date?
        let limit: Int
        let ascending: Bool?
    }
    struct StatCall: Equatable {
        let type: String
        let start: Date
        let end: Date
        let sum: Bool
    }
    struct Boom: Error {}

    private let lock = NSLock()
    private var _samples: [String: [HKSample]] = [:]
    private var _stats: [String: HKQuantity] = [:]
    private var _sampleCalls: [SampleCall] = []
    private var _statCalls: [StatCall] = []
    private var _authRequests: [Set<String>] = []
    private var _failing: Set<String> = []
    private var _available = true

    var isAvailable: Bool { lock.withLock { _available } }
    var sampleCalls: [SampleCall] { lock.withLock { _sampleCalls } }
    var statCalls: [StatCall] { lock.withLock { _statCalls } }
    var authRequests: [Set<String>] { lock.withLock { _authRequests } }

    func setAvailable(_ on: Bool) { lock.withLock { _available = on } }
    func put(_ samples: [HKSample], for type: HKSampleType) { lock.withLock { _samples[type.identifier] = samples } }
    func put(_ quantity: HKQuantity, for id: HKQuantityTypeIdentifier) { lock.withLock { _stats[id.rawValue] = quantity } }
    func fail(_ id: HKQuantityTypeIdentifier) { lock.withLock { _ = _failing.insert(id.rawValue) } }

    func requestAuthorization(read: Set<HKObjectType>) async throws {
        lock.withLock { _authRequests.append(Set(read.map(\.identifier))) }
    }

    func samples(of type: HKSampleType, start: Date?, end: Date?, limit: Int, ascending: Bool?) async throws -> [HKSample] {
        try lock.withLock {
            _sampleCalls.append(SampleCall(type: type.identifier, start: start, end: end, limit: limit, ascending: ascending))
            if _failing.contains(type.identifier) { throw Boom() }
            var out = _samples[type.identifier] ?? []
            if let start, let end { out = out.filter { $0.endDate >= start && $0.startDate <= end } }
            if let ascending {
                out.sort { ascending ? $0.startDate < $1.startDate : $0.startDate > $1.startDate }
            }
            if limit != HKObjectQueryNoLimit { out = Array(out.prefix(limit)) }
            return out
        }
    }

    func statistic(of type: HKQuantityType, start: Date, end: Date, option: HKStatisticsOptions) async throws -> HKQuantity? {
        try lock.withLock {
            _statCalls.append(StatCall(type: type.identifier, start: start, end: end, sum: option == .cumulativeSum))
            if _failing.contains(type.identifier) { throw Boom() }
            return _stats[type.identifier]
        }
    }
}

final class HealthToolsTests: XCTestCase {
    /// Noon on a fixed day, so "today" and "the last 36 hours" are known.
    private let now: Date = {
        var c = DateComponents()
        c.year = 2026; c.month = 3; c.day = 14; c.hour = 12; c.minute = 30
        return Calendar.current.date(from: c)!
    }()

    private func json(_ data: Data) throws -> [String: Any] {
        try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    private func input(_ fields: [String: Any]) -> Data {
        try! JSONSerialization.data(withJSONObject: fields)
    }

    private func iso(_ date: Date) -> String { ISO8601DateFormatter().string(from: date) }

    private func quantitySample(_ id: HKQuantityTypeIdentifier, _ value: Double, _ unit: HKUnit, at date: Date) -> HKQuantitySample {
        HKQuantitySample(type: HKQuantityType(id), quantity: HKQuantity(unit: unit, doubleValue: value), start: date, end: date)
    }

    private func sleep(_ stage: HKCategoryValueSleepAnalysis, from start: Date, minutes: Double) -> HKCategorySample {
        HKCategorySample(type: HKCategoryType(.sleepAnalysis), value: stage.rawValue,
                         start: start, end: start.addingTimeInterval(minutes * 60))
    }

    private func assertDenied(_ run: () async throws -> Data, file: StaticString = #filePath, line: UInt = #line) async {
        do {
            _ = try await run()
            XCTFail("ran against an unavailable store", file: file, line: line)
        } catch let DeviceToolError.permissionDenied(what) {
            XCTAssertEqual(what, "health (not available on this device)", file: file, line: line)
        } catch {
            XCTFail("threw \(error)", file: file, line: line)
        }
    }

    // MARK: Availability

    func testEveryHandlerRefusesWhenHealthIsUnavailable() async {
        let store = FakeHealthStore()
        store.setAvailable(false)
        let now = now
        await assertDenied { try await HealthTools.todaySummary(Data(), store: store, now: now) }
        await assertDenied {
            try await HealthTools.recentWorkouts(self.input(["start_date": self.iso(now), "end_date": self.iso(now)]), store: store)
        }
        await assertDenied { try await HealthTools.sleepLastNight(Data(), store: store, now: now) }
        await assertDenied { try await HealthTools.vitalsRecent(Data(), store: store, now: now) }
        await assertDenied { try await HealthTools.healthQuery(self.input(["data_type": "stepCount"]), store: store, now: now) }
        XCTAssertTrue(store.authRequests.isEmpty, "asked for permission on a device without Health")
        XCTAssertTrue(store.sampleCalls.isEmpty)
        XCTAssertTrue(store.statCalls.isEmpty)
    }

    func testRegisterAdvertisesTheFiveHealthTools() {
        HealthTools.register()
        let names = DeviceToolRegistry.shared.registeredNames()
        for name in ["health_today_summary", "health_recent_workouts", "health_sleep_last_night",
                     "health_vitals_recent", "health_query"] {
            XCTAssertTrue(names.contains(name), "\(name) isn't registered")
        }
    }

    // MARK: Today

    func testTodaySummarySumsSinceMidnightInItsOwnUnits() async throws {
        let store = FakeHealthStore()
        store.put(HKQuantity(unit: .count(), doubleValue: 8_421.7), for: .stepCount)
        store.put(HKQuantity(unit: .largeCalorie(), doubleValue: 512.5), for: .activeEnergyBurned)
        // Stored in hours and miles: the handler reports minutes and metres.
        store.put(HKQuantity(unit: .hour(), doubleValue: 0.5), for: .appleExerciseTime)
        store.put(HKQuantity(unit: .mile(), doubleValue: 2), for: .distanceWalkingRunning)
        let midnight = Calendar.current.startOfDay(for: now)
        let stand = HKCategoryType(.appleStandHour)
        store.put((0..<5).map { i in
            HKCategorySample(type: stand,
                             value: (i == 2 ? HKCategoryValueAppleStandHour.idle : .stood).rawValue,
                             start: midnight.addingTimeInterval(Double(i) * 3600),
                             end: midnight.addingTimeInterval(Double(i) * 3600 + 60))
        }, for: stand)

        let out = try json(try await HealthTools.todaySummary(Data(), store: store, now: now))

        XCTAssertEqual(out["steps"] as? Int, 8_421, "steps truncate to a whole count")
        XCTAssertEqual(out["active_energy_kcal"] as? Double, 512.5)
        XCTAssertEqual(out["exercise_minutes"] as? Int, 30)
        XCTAssertEqual(try XCTUnwrap(out["distance_meters"] as? Double), 3_218.688, accuracy: 0.01)
        XCTAssertEqual(out["stand_hours"] as? Int, 4, "idle hours don't count as stood")
        XCTAssertEqual(out["date"] as? String, iso(midnight))

        XCTAssertEqual(store.authRequests, [Set(HealthTools.readTypes.map(\.identifier))])
        XCTAssertEqual(Set(store.statCalls.map(\.type)),
                       Set([HKQuantityTypeIdentifier.stepCount, .activeEnergyBurned, .appleExerciseTime, .distanceWalkingRunning]
                           .map(\.rawValue)))
        for call in store.statCalls {
            XCTAssertEqual(call.start, midnight, "\(call.type) didn't start at midnight")
            XCTAssertEqual(call.end, now)
            XCTAssertTrue(call.sum)
        }
        XCTAssertEqual(store.sampleCalls, [
            .init(type: stand.identifier, start: midnight, end: now, limit: HKObjectQueryNoLimit, ascending: nil),
        ])
    }

    /// One metric failing doesn't sink the summary: it reads as zero.
    func testTodaySummaryReportsZeroForAMetricThatFails() async throws {
        let store = FakeHealthStore()
        store.put(HKQuantity(unit: .count(), doubleValue: 900), for: .stepCount)
        store.fail(.activeEnergyBurned)
        let out = try json(try await HealthTools.todaySummary(Data(), store: store, now: now))
        XCTAssertEqual(out["steps"] as? Int, 900)
        XCTAssertEqual(out["active_energy_kcal"] as? Double, 0)
        XCTAssertEqual(out["exercise_minutes"] as? Int, 0)
        XCTAssertEqual(out["stand_hours"] as? Int, 0)
        XCTAssertEqual(out["distance_meters"] as? Double, 0)
    }

    // MARK: Workouts

    private func workout(_ type: HKWorkoutActivityType, start: Date, minutes: Double) -> HKWorkout {
        HKWorkout(activityType: type, start: start, end: start.addingTimeInterval(minutes * 60))
    }

    func testRecentWorkoutsListsNewestFirstWithinTheRange() async throws {
        let store = FakeHealthStore()
        let day = now.addingTimeInterval(-86_400)
        let run = workout(.running, start: day, minutes: 42.5)
        let yoga = workout(.yoga, start: day.addingTimeInterval(7_200), minutes: 30)
        let old = workout(.cycling, start: day.addingTimeInterval(-30 * 86_400), minutes: 60)
        store.put([run, yoga, old], for: .workoutType())

        let start = now.addingTimeInterval(-7 * 86_400)
        let out = try json(try await HealthTools.recentWorkouts(
            input(["start_date": iso(start), "end_date": iso(now)]), store: store))
        let rows = try XCTUnwrap(out["workouts"] as? [[String: Any]])

        XCTAssertEqual(rows.map { $0["activity"] as? String }, ["yoga", "running"])
        XCTAssertEqual(rows.map { $0["id"] as? String }, [yoga.uuid.uuidString, run.uuid.uuidString])
        XCTAssertEqual(rows.map { $0["duration_minutes"] as? Int }, [30, 42], "duration truncates to whole minutes")
        XCTAssertEqual(rows[1]["start"] as? String, iso(run.startDate))
        XCTAssertEqual(rows[1]["end"] as? String, iso(run.endDate))
        XCTAssertNil(rows[0]["active_energy_kcal"], "a workout without energy samples must not claim zero")
        XCTAssertNil(rows[0]["distance_meters"])

        let call = try XCTUnwrap(store.sampleCalls.first)
        XCTAssertEqual(call.type, HKObjectType.workoutType().identifier)
        XCTAssertEqual(call.limit, 50)
        XCTAssertEqual(call.ascending, false)
        XCTAssertEqual(try XCTUnwrap(call.start).timeIntervalSince(start), 0, accuracy: 1)
        XCTAssertEqual(try XCTUnwrap(call.end).timeIntervalSince(now), 0, accuracy: 1)
        XCTAssertEqual(store.authRequests.count, 1)
    }

    func testRecentWorkoutsClampsTheLimit() async throws {
        for (asked, used) in [(0, 1), (-4, 1), (7, 7), (200, 200), (5_000, 200)] {
            let store = FakeHealthStore()
            _ = try await HealthTools.recentWorkouts(
                input(["start_date": iso(now), "end_date": iso(now), "limit": asked]), store: store)
            XCTAssertEqual(store.sampleCalls.first?.limit, used, "limit \(asked)")
        }
    }

    func testRecentWorkoutsNeedsARange() async {
        let store = FakeHealthStore()
        do {
            _ = try await HealthTools.recentWorkouts(input(["limit": 3]), store: store)
            XCTFail("ran without a range")
        } catch {
            XCTAssertTrue(error is DecodingError, "\(error)")
        }
        XCTAssertTrue(store.authRequests.isEmpty, "asked for permission before checking the input")
    }

    func testWorkoutActivityLabels() {
        let cases: [(HKWorkoutActivityType, String)] = [
            (.running, "running"), (.walking, "walking"), (.cycling, "cycling"), (.hiking, "hiking"),
            (.swimming, "swimming"), (.yoga, "yoga"), (.functionalStrengthTraining, "strength-training"),
            (.traditionalStrengthTraining, "strength-training"), (.highIntensityIntervalTraining, "hiit"),
            (.pilates, "pilates"), (.rowing, "rowing"), (.elliptical, "elliptical"), (.stairs, "stairs"),
            (.stairClimbing, "stairs"), (.coreTraining, "core-training"), (.flexibility, "flexibility"),
            (.mixedCardio, "mixed-cardio"), (.cardioDance, "dance"), (.socialDance, "dance"), (.soccer, "soccer"),
            (.basketball, "basketball"), (.tennis, "tennis"), (.golf, "golf"), (.climbing, "climbing"),
            (.surfingSports, "surfing"), (.skatingSports, "skating"), (.snowSports, "snow-sports"),
            (.crossCountrySkiing, "snow-sports"), (.downhillSkiing, "snow-sports"), (.snowboarding, "snow-sports"),
            (.other, "other"), (.archery, "other"), (.fencing, "other"),
        ]
        for (type, label) in cases {
            XCTAssertEqual(workoutActivityLabel(type), label, "activity \(type.rawValue)")
        }
    }

    // MARK: Sleep

    func testSleepLastNightWithNoSamplesIsEmpty() async throws {
        let store = FakeHealthStore()
        let out = try json(try await HealthTools.sleepLastNight(Data(), store: store, now: now))
        XCTAssertNil(out["sleep"])
        XCTAssertNil(out["bedtime"], "an empty night must not look like a summary")
        XCTAssertNil(out["time_asleep_minutes"])

        let sleepType = HKCategoryType(.sleepAnalysis)
        XCTAssertEqual(store.sampleCalls, [
            .init(type: sleepType.identifier, start: now.addingTimeInterval(-36 * 3600), end: now,
                  limit: HKObjectQueryNoLimit, ascending: true),
        ])
    }

    /// The night is the last run of samples under an hour apart; a nap
    /// earlier in the window stays out of it. Stages total by kind.
    func testSleepLastNightSummarisesTheMostRecentSession() async throws {
        let store = FakeHealthStore()
        let bed = now.addingTimeInterval(-14 * 3600)
        let nap = sleep(.asleepCore, from: bed.addingTimeInterval(-8 * 3600), minutes: 45)
        let night: [HKCategorySample] = [
            sleep(.inBed, from: bed, minutes: 480),
            sleep(.asleepCore, from: bed.addingTimeInterval(10 * 60), minutes: 200),
            sleep(.asleepDeep, from: bed.addingTimeInterval(210 * 60), minutes: 70),
            sleep(.awake, from: bed.addingTimeInterval(280 * 60), minutes: 12),
            sleep(.asleepREM, from: bed.addingTimeInterval(292 * 60), minutes: 95),
            sleep(.asleepUnspecified, from: bed.addingTimeInterval(387 * 60), minutes: 60),
        ]
        store.put([nap] + night.reversed(), for: HKCategoryType(.sleepAnalysis))

        let out = try json(try await HealthTools.sleepLastNight(Data(), store: store, now: now))

        XCTAssertEqual(out["bedtime"] as? String, iso(bed))
        XCTAssertEqual(out["wake_time"] as? String, iso(bed.addingTimeInterval(480 * 60)))
        XCTAssertEqual(out["time_in_bed_minutes"] as? Int, 480)
        XCTAssertEqual(out["time_asleep_minutes"] as? Int, 200 + 70 + 95 + 60)
        let stages = try XCTUnwrap(out["stages"] as? [String: Int])
        XCTAssertEqual(stages, ["rem_minutes": 95, "core_minutes": 200, "deep_minutes": 70, "awake_minutes": 12])
    }

    /// Without an in-bed sample, time in bed is the session's span.
    func testSleepWithoutInBedSamplesUsesTheSessionSpan() {
        let bed = now.addingTimeInterval(-10 * 3600)
        let out = HealthTools.summariseSleep([
            sleep(.asleepCore, from: bed, minutes: 120),
            // 50 minutes after the last one ended: still the same night.
            sleep(.asleepDeep, from: bed.addingTimeInterval(170 * 60), minutes: 60),
        ])
        XCTAssertEqual(out.bedtime, bed)
        XCTAssertEqual(out.wakeTime, bed.addingTimeInterval(230 * 60))
        XCTAssertEqual(out.timeInBedMinutes, 230)
        XCTAssertEqual(out.timeAsleepMinutes, 180)
        XCTAssertEqual(out.stages.coreMinutes, 120)
        XCTAssertEqual(out.stages.deepMinutes, 60)
        XCTAssertEqual(out.stages.remMinutes, 0)
    }

    func testSleepSessionBreaksAtAGapOverAnHour() {
        let bed = now.addingTimeInterval(-10 * 3600)
        let out = HealthTools.summariseSleep([
            sleep(.asleepCore, from: bed.addingTimeInterval(-4 * 3600), minutes: 60),
            sleep(.asleepCore, from: bed, minutes: 90),
        ])
        XCTAssertEqual(out.bedtime, bed, "a block three hours earlier joined the night")
        XCTAssertEqual(out.timeAsleepMinutes, 90)
    }

    func testSleepSummaryOfNothingIsBlank() {
        let out = HealthTools.summariseSleep([])
        XCTAssertNil(out.bedtime)
        XCTAssertNil(out.wakeTime)
        XCTAssertEqual(out.timeAsleepMinutes, 0)
    }

    // MARK: Vitals

    func testVitalsRecentConvertsUnitsAndTakesTheLatestWeight() async throws {
        let store = FakeHealthStore()
        let perSecond = HKUnit.count().unitDivided(by: .second())
        store.put([
            quantitySample(.restingHeartRate, 1, perSecond, at: now.addingTimeInterval(-86_400)),
            quantitySample(.restingHeartRate, 0.9, perSecond, at: now.addingTimeInterval(-2 * 86_400)),
            quantitySample(.restingHeartRate, 2, perSecond, at: now.addingTimeInterval(-40 * 86_400)),
        ], for: HKQuantityType(.restingHeartRate))
        store.put([quantitySample(.heartRateVariabilitySDNN, 0.048, .second(), at: now.addingTimeInterval(-3_600))],
                  for: HKQuantityType(.heartRateVariabilitySDNN))
        store.put([
            quantitySample(.bodyMass, 80_000, .gram(), at: now.addingTimeInterval(-200 * 86_400)),
            quantitySample(.bodyMass, 78_500, .gram(), at: now.addingTimeInterval(-100 * 86_400)),
        ], for: HKQuantityType(.bodyMass))

        let out = try json(try await HealthTools.vitalsRecent(Data(), store: store, now: now))

        XCTAssertEqual(out["window_days"] as? Int, 14)
        let hr = try XCTUnwrap(out["resting_heart_rate_bpm"] as? [[String: Any]])
        XCTAssertEqual(hr.count, 2, "a reading from 40 days ago is outside a 14 day window")
        XCTAssertEqual(try XCTUnwrap(hr[0]["value"] as? Double), 60, accuracy: 0.001)
        XCTAssertEqual(try XCTUnwrap(hr[1]["value"] as? Double), 54, accuracy: 0.001)
        XCTAssertEqual(hr[0]["date"] as? String, iso(now.addingTimeInterval(-86_400)))
        let hrv = try XCTUnwrap(out["heart_rate_variability_ms"] as? [[String: Any]])
        XCTAssertEqual(try XCTUnwrap(hrv.first?["value"] as? Double), 48, accuracy: 0.001)
        XCTAssertEqual(try XCTUnwrap(out["body_mass_kg"] as? Double), 78.5, accuracy: 0.001,
                       "weight is the latest reading however old, not the latest in the window")

        let weight = try XCTUnwrap(store.sampleCalls.first { $0.type == HKQuantityTypeIdentifier.bodyMass.rawValue })
        XCTAssertEqual(weight, .init(type: weight.type, start: nil, end: nil, limit: 1, ascending: false))
        let rate = try XCTUnwrap(store.sampleCalls.first { $0.type == HKQuantityTypeIdentifier.restingHeartRate.rawValue })
        XCTAssertEqual(rate.limit, 30)
        XCTAssertEqual(rate.ascending, false)
        XCTAssertEqual(rate.end, now)
        XCTAssertEqual(rate.start, Calendar.current.date(byAdding: .day, value: -14, to: now))
    }

    func testVitalsRecentClampsTheWindowAndOmitsAMissingWeight() async throws {
        for (asked, used) in [(0, 1), (30, 30), (400, 90)] {
            let store = FakeHealthStore()
            let out = try json(try await HealthTools.vitalsRecent(input(["days": asked]), store: store, now: now))
            XCTAssertEqual(out["window_days"] as? Int, used)
            XCTAssertNil(out["body_mass_kg"])
            XCTAssertEqual((out["resting_heart_rate_bpm"] as? [Any])?.count, 0)
            let rate = try XCTUnwrap(store.sampleCalls.first { $0.type == HKQuantityTypeIdentifier.restingHeartRate.rawValue })
            XCTAssertEqual(rate.start, Calendar.current.date(byAdding: .day, value: -used, to: now), "days \(asked)")
        }
    }

    // MARK: Generic query

    func testQueryRejectsAnUnknownType() async {
        let store = FakeHealthStore()
        do {
            _ = try await HealthTools.healthQuery(input(["data_type": "moodRing"]), store: store, now: now)
            XCTFail("accepted an unknown type")
        } catch let DeviceToolError.message(text) {
            XCTAssertTrue(text.contains("unknown health data_type 'moodRing'"), text)
        } catch {
            XCTFail("threw \(error)")
        }
        XCTAssertTrue(store.authRequests.isEmpty)
    }

    func testQuerySamplesDefaultsToThirtyDaysNewestFirstInTheRegistryUnit() async throws {
        let store = FakeHealthStore()
        store.put([
            quantitySample(.bodyMass, 172, .pound(), at: now.addingTimeInterval(-5 * 86_400)),
            quantitySample(.bodyMass, 170, .pound(), at: now.addingTimeInterval(-86_400)),
            quantitySample(.bodyMass, 180, .pound(), at: now.addingTimeInterval(-60 * 86_400)),
        ], for: HKQuantityType(.bodyMass))

        let out = try json(try await HealthTools.healthQuery(input(["data_type": "bodyMass"]), store: store, now: now))

        XCTAssertEqual(out["data_type"] as? String, "bodyMass")
        XCTAssertEqual(out["unit"] as? String, "kg")
        let rows = try XCTUnwrap(out["samples"] as? [[String: Any]])
        XCTAssertEqual(rows.count, 2)
        XCTAssertEqual(try XCTUnwrap(rows[0]["value"] as? Double), 77.11, accuracy: 0.01)
        XCTAssertEqual(try XCTUnwrap(rows[1]["value"] as? Double), 78.02, accuracy: 0.01)
        XCTAssertEqual(rows[0]["date"] as? String, iso(now.addingTimeInterval(-86_400)))

        XCTAssertEqual(store.authRequests, [[HKQuantityTypeIdentifier.bodyMass.rawValue]],
                       "the generic query asks for its one type, not the union")
        XCTAssertEqual(store.sampleCalls, [
            .init(type: HKQuantityTypeIdentifier.bodyMass.rawValue,
                  start: Calendar.current.date(byAdding: .day, value: -30, to: now), end: now, limit: 100, ascending: false),
        ])
    }

    func testQuerySamplesHonoursTheRangeAndClampsTheLimit() async throws {
        let start = now.addingTimeInterval(-3 * 86_400), end = now.addingTimeInterval(-86_400)
        for (asked, used) in [(0, 1), (25, 25), (9_999, 500)] {
            let store = FakeHealthStore()
            _ = try await HealthTools.healthQuery(
                input(["data_type": "heartRate", "start_date": iso(start), "end_date": iso(end), "limit": asked,
                       "aggregation": "nonsense"]),
                store: store, now: now)
            let call = try XCTUnwrap(store.sampleCalls.first, "an unknown aggregation falls back to samples")
            XCTAssertEqual(call.limit, used, "limit \(asked)")
            XCTAssertEqual(try XCTUnwrap(call.start).timeIntervalSince(start), 0, accuracy: 1)
            XCTAssertEqual(try XCTUnwrap(call.end).timeIntervalSince(end), 0, accuracy: 1)
        }
    }

    func testQuerySumAndAverage() async throws {
        let store = FakeHealthStore()
        store.put(HKQuantity(unit: .mile(), doubleValue: 1), for: .distanceCycling)
        store.put(HKQuantity(unit: HKUnit.count().unitDivided(by: .second()), doubleValue: 1.2), for: .heartRate)

        let sum = try json(try await HealthTools.healthQuery(
            input(["data_type": "distanceCycling", "aggregation": "sum"]), store: store, now: now))
        XCTAssertEqual(sum["unit"] as? String, "m")
        XCTAssertEqual(try XCTUnwrap(sum["sum"] as? Double), 1_609.344, accuracy: 0.001)
        XCTAssertEqual(sum["sample_count"] as? Int, 1)

        let avg = try json(try await HealthTools.healthQuery(
            input(["data_type": "heartRate", "aggregation": "average"]), store: store, now: now))
        XCTAssertEqual(avg["unit"] as? String, "count/min")
        XCTAssertEqual(try XCTUnwrap(avg["average"] as? Double), 72, accuracy: 0.001)
        XCTAssertNil(avg["sum"])

        XCTAssertEqual(store.statCalls.map(\.sum), [true, false])
        XCTAssertEqual(store.statCalls.map(\.end), [now, now])
    }

    /// No samples in range: zero, and a count of zero so the model can
    /// tell "nothing recorded" from "recorded zero".
    func testQuerySumOfAnEmptyRangeSaysSo() async throws {
        let store = FakeHealthStore()
        let out = try json(try await HealthTools.healthQuery(
            input(["data_type": "stepCount", "aggregation": "sum"]), store: store, now: now))
        XCTAssertEqual(out["sum"] as? Double, 0)
        XCTAssertEqual(out["sample_count"] as? Int, 0)
    }

    func testQueryLatestIgnoresTheRange() async throws {
        let store = FakeHealthStore()
        let old = now.addingTimeInterval(-400 * 86_400)
        store.put([
            quantitySample(.height, 180, .meterUnit(with: .centi), at: old),
            quantitySample(.height, 179, .meterUnit(with: .centi), at: old.addingTimeInterval(-86_400)),
        ], for: HKQuantityType(.height))

        let out = try json(try await HealthTools.healthQuery(
            input(["data_type": "height", "aggregation": "latest"]), store: store, now: now))
        XCTAssertEqual(try XCTUnwrap(out["value"] as? Double), 1.8, accuracy: 0.0001)
        XCTAssertEqual(out["unit"] as? String, "m")
        XCTAssertEqual(out["date"] as? String, iso(old))
        XCTAssertEqual(store.sampleCalls, [
            .init(type: HKQuantityTypeIdentifier.height.rawValue, start: nil, end: nil, limit: 1, ascending: false),
        ])
    }

    func testQueryLatestWithNothingRecorded() async throws {
        let store = FakeHealthStore()
        let out = try json(try await HealthTools.healthQuery(
            input(["data_type": "vo2Max", "aggregation": "latest"]), store: store, now: now))
        XCTAssertEqual(out["data_type"] as? String, "vo2Max")
        XCTAssertEqual(out["unit"] as? String, "mL/(kg·min)")
        XCTAssertNil(out["value"])
        XCTAssertNil(out["date"])
    }

    /// Every advertised type resolves and reads back in a unit HealthKit
    /// accepts for it (an incompatible unit raises in `doubleValue`).
    func testEveryRegisteredTypeAcceptsItsUnit() async throws {
        let names = ["heartRate", "restingHeartRate", "walkingHeartRateAverage", "heartRateVariabilitySDNN",
                     "bloodPressureSystolic", "bloodPressureDiastolic", "bloodGlucose", "oxygenSaturation",
                     "respiratoryRate", "vo2Max", "bodyTemperature", "bodyMass", "bodyMassIndex", "bodyFatPercentage",
                     "leanBodyMass", "height", "waistCircumference", "stepCount", "distanceWalkingRunning",
                     "distanceCycling", "distanceSwimming", "flightsClimbed", "activeEnergyBurned", "basalEnergyBurned",
                     "appleExerciseTime", "appleStandTime", "walkingSpeed", "walkingStepLength",
                     "walkingAsymmetryPercentage", "walkingDoubleSupportPercentage", "sixMinuteWalkTestDistance",
                     "stairAscentSpeed", "stairDescentSpeed", "dietaryEnergyConsumed", "dietaryWater", "dietaryCaffeine",
                     "dietaryProtein", "dietaryCarbohydrates", "dietaryFatTotal", "dietarySodium", "dietarySugar",
                     "environmentalAudioExposure", "headphoneAudioExposure"]
        XCTAssertEqual(Set(HealthTools.quantityRegistry.keys), Set(names))
        for name in names {
            let store = FakeHealthStore()
            let entry = try XCTUnwrap(HealthTools.quantityRegistry[name], name)
            let type = entry.type
            XCTAssertTrue(type.is(compatibleWith: entry.unit), "\(name) can't be read in its unit")
            let out = try json(try await HealthTools.healthQuery(
                input(["data_type": name, "aggregation": "latest"]), store: store, now: now))
            XCTAssertEqual(out["data_type"] as? String, name)
            XCTAssertEqual(store.authRequests, [[type.identifier]], name)
        }
    }
}
