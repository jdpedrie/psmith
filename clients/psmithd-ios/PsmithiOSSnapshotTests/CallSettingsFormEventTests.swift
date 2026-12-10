import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
import PsmithKit
import PsmithUI

@Observable
@MainActor
private final class CallSettingsBox {
    var settings: PsmithCallSettings
    init(_ settings: PsmithCallSettings = PsmithCallSettings()) { self.settings = settings }
}

private struct CallSettingsHarness: View {
    let box: CallSettingsBox
    var inherited: PsmithCallSettings?
    var driverType = "anthropic"
    var capabilities: PsmithModelCapabilities?
    var constraints: PsmithModelConstraints?
    var showAll = true
    var style: IKCallSettingsForm.Style = .page

    var body: some View {
        ScrollView {
            IKCallSettingsForm(settings: Binding(get: { box.settings }, set: { box.settings = $0 }),
                               inherited: inherited, driverType: driverType, capabilities: capabilities,
                               constraints: constraints, showAllProviderSections: showAll, style: style)
                .padding(16)
        }
    }
}

/// The call-settings editor driven through its own controls, in both the
/// conversation page look and the Settings look. Each test checks the
/// sparse layer the form wrote. Menus' pickers don't run headless, so the
/// menu fields are checked by what they show.
@MainActor
final class CallSettingsFormEventTests: XCTestCase {
    private func mount(_ box: CallSettingsBox, inherited: PsmithCallSettings? = nil, driver: String = "anthropic",
                       capabilities: PsmithModelCapabilities? = nil, constraints: PsmithModelConstraints? = nil,
                       showAll: Bool = true, style: IKCallSettingsForm.Style = .page) -> IKEventHost {
        IKEventHost(CallSettingsHarness(box: box, inherited: inherited, driverType: driver, capabilities: capabilities,
                                        constraints: constraints, showAll: showAll, style: style))
    }

    // MARK: Steppers

    func testStepperStartsFromTheInheritedValueThenStepsAndResets() {
        let box = CallSettingsBox()
        let host = mount(box, inherited: PsmithCallSettings(maxOutputTokens: 4_096))
        XCTAssertTrue(host.hasText("4,096 (Inherited)"))
        XCTAssertFalse(host.has("Reset to inherited (4,096)"), "an unset field offered a reset")

        host.press("Increase max output tokens")
        XCTAssertEqual(box.settings.maxOutputTokens, 4_096, "the first tap takes the inherited value as its own")
        host.press("Increase max output tokens")
        XCTAssertEqual(box.settings.maxOutputTokens, 4_352)
        host.press("Decrease max output tokens")
        host.press("Decrease max output tokens")
        XCTAssertEqual(box.settings.maxOutputTokens, 3_840)
        XCTAssertTrue(host.has("Overridden here"))

        host.press("Reset to inherited (4,096)")
        XCTAssertNil(box.settings.maxOutputTokens)
        XCTAssertTrue(box.settings.isEmpty)
    }

    func testStepperStopsAtItsRange() {
        let box = CallSettingsBox(PsmithCallSettings(maxOutputTokens: 199_900, topK: 1))
        let host = mount(box)
        host.press("Increase max output tokens")
        XCTAssertEqual(box.settings.maxOutputTokens, 200_000)
        host.press("Increase max output tokens")
        XCTAssertEqual(box.settings.maxOutputTokens, 200_000)
        host.press("Decrease top k")
        XCTAssertEqual(box.settings.topK, 1)
        host.press("Increase top k")
        XCTAssertEqual(box.settings.topK, 2)
    }

    func testSettingsStyleStepperResetsByName() {
        let box = CallSettingsBox(PsmithCallSettings(topK: 40))
        let host = mount(box, style: .settings)
        host.press("Increase top k")
        XCTAssertEqual(box.settings.topK, 41)
        host.press("Reset top k")
        XCTAssertNil(box.settings.topK)
    }

    // MARK: Sliders

    func testSliderStepsWithinTheDriversRange() {
        let box = CallSettingsBox(PsmithCallSettings(temperature: 0.95))
        let host = mount(box)
        XCTAssertEqual(host.value(of: "Temperature"), "0.95")
        host.adjust("Temperature", up: true, times: 3)
        XCTAssertEqual(try XCTUnwrap(box.settings.temperature), 1, accuracy: 0.0001, "Anthropic stops at 1")
        host.adjust("Temperature", up: false)
        XCTAssertEqual(try XCTUnwrap(box.settings.temperature), 0.95, accuracy: 0.0001)
        XCTAssertTrue(host.hasText("Anthropic clamps to [0, 1]"))

        host.adjust("Top P", up: true)
        XCTAssertEqual(try XCTUnwrap(box.settings.topP), 0.05, accuracy: 0.0001)
    }

    func testOpenAITemperatureRunsToTwo() {
        let box = CallSettingsBox(PsmithCallSettings(temperature: 1.95))
        let host = mount(box, driver: "openai-compatible")
        host.adjust("Temperature", up: true, times: 3)
        XCTAssertEqual(try XCTUnwrap(box.settings.temperature), 2, accuracy: 0.0001)
        XCTAssertTrue(host.hasText("Range [0, 2]"))
    }

    func testAModelsTemperatureRangeBoundsTheSlider() {
        let box = CallSettingsBox(PsmithCallSettings(temperature: 0.55))
        let host = mount(box, constraints: PsmithModelConstraints(temperature: PsmithRange(min: 0.5, max: 0.6)))
        XCTAssertTrue(host.hasText("This model accepts 0.50 to 0.60."))
        host.adjust("Temperature", up: true, times: 4)
        XCTAssertEqual(try XCTUnwrap(box.settings.temperature), 0.6, accuracy: 0.0001)
        host.adjust("Temperature", up: false, times: 6)
        XCTAssertEqual(try XCTUnwrap(box.settings.temperature), 0.5, accuracy: 0.0001)
    }

    func testAHalfOpenTemperatureRangeReadsAsAny() {
        let host = mount(CallSettingsBox(), constraints: PsmithModelConstraints(temperature: PsmithRange(min: 0.2)))
        XCTAssertTrue(host.hasText("This model accepts 0.20 to any."), "\(host.labels())")
    }

    func testALockedTemperatureHasNoSlider() {
        let box = CallSettingsBox()
        let host = mount(box, constraints: PsmithModelConstraints(temperature: PsmithRange(lockedAt: 1)))
        XCTAssertTrue(host.hasText("This model locks temperature at 1.00."))
        XCTAssertTrue(host.has("locked"))
        XCTAssertNil(host.element("Temperature")?.accessibilityValue, "a locked temperature still drew its slider")
    }

    func testSettingsStyleShowsASliderOnlyOnceTheFieldIsSet() {
        let box = CallSettingsBox()
        let host = mount(box, driver: "google", style: .settings)
        XCTAssertNil(host.value(of: "Temperature"))
        XCTAssertFalse(host.hasText("Range 0 to 2. Higher is more creative."), "the description shows only on a set field")

        box.settings.temperature = 0.4
        host.settle()
        XCTAssertEqual(host.value(of: "Temperature"), "0.40")
        XCTAssertTrue(host.hasText("Range 0 to 2. Higher is more creative."))
        host.adjust("Temperature", up: true)
        XCTAssertEqual(try XCTUnwrap(box.settings.temperature), 0.45, accuracy: 0.0001)
        host.press("Reset temperature")
        XCTAssertNil(box.settings.temperature)
    }

    func testSettingsStyleTemperatureCopyPerDriver() {
        XCTAssertTrue(mount(CallSettingsBox(PsmithCallSettings(temperature: 0.5)), style: .settings)
            .hasText("Anthropic clamps to 0 to 1."))
        XCTAssertTrue(mount(CallSettingsBox(PsmithCallSettings(temperature: 0.5)), driver: "claude-code", style: .settings)
            .hasText("Sampling temperature."))
    }

    // MARK: Stop sequences

    func testStopSequencesAddTypeRemoveAndReset() throws {
        let box = CallSettingsBox()
        let host = mount(box, inherited: PsmithCallSettings(stopSequences: ["END", "STOP"]))
        XCTAssertTrue(host.has("Inherits (2)"))

        host.press("Add stop sequence")
        XCTAssertEqual(box.settings.stopSequences, [""])
        host.type("###", into: try XCTUnwrap(host.field(placeholder: "Stop sequence")))
        XCTAssertEqual(box.settings.stopSequences, ["###"])

        host.press("Add stop sequence")
        XCTAssertEqual(box.settings.stopSequences, ["###", ""])
        host.press("Remove stop sequence")
        XCTAssertEqual(box.settings.stopSequences.count, 1)

        host.press("Reset stop sequences")
        XCTAssertEqual(box.settings.stopSequences, [])
        XCTAssertTrue(host.has("Inherits (2)"))
    }

    func testSettingsStyleStopSequencesCountAndRemove() throws {
        let box = CallSettingsBox(PsmithCallSettings(stopSequences: ["A"]))
        let host = mount(box, style: .settings)
        host.press(containing: "Add stop sequence")
        XCTAssertEqual(box.settings.stopSequences, ["A", ""])
        host.type("B", into: try XCTUnwrap(host.field(holding: "")))
        XCTAssertEqual(box.settings.stopSequences, ["A", "B"])
        host.press("Remove stop sequence")
        XCTAssertEqual(box.settings.stopSequences.count, 1)
    }

    // MARK: Caching and thinking

    func testExplicitCachingTogglesAndResets() {
        let box = CallSettingsBox()
        let host = mount(box, inherited: PsmithCallSettings(explicitCache: true))
        XCTAssertTrue(host.has("Enabled (Inherited)"))
        host.press("Explicit caching")
        XCTAssertEqual(box.settings.explicitCache, false, "the switch starts from the inherited value")
        XCTAssertTrue(host.has("Disabled"))
        host.press("Explicit caching")
        XCTAssertEqual(box.settings.explicitCache, true)
        host.press("Reset to inherited (On)")
        XCTAssertNil(box.settings.explicitCache)
    }

    func testSettingsStyleExplicitCachingSaysWhatItDoesPerDriver() {
        let box = CallSettingsBox(PsmithCallSettings(explicitCache: true))
        let host = mount(box, driver: "google", style: .settings)
        XCTAssertTrue(host.hasText("Enabled · Google places cached content, billed per hour"), "\(host.labels())")
        host.press("Reset explicit caching")
        XCTAssertNil(box.settings.explicitCache)
        XCTAssertTrue(host.hasText("Inherit · Google places cached content"))

        XCTAssertTrue(mount(CallSettingsBox(), driver: "anthropic", style: .settings)
            .hasText("raises Anthropic’s cache TTL to 1 hour"))
        XCTAssertTrue(mount(CallSettingsBox(), driver: "openai-compatible", style: .settings)
            .hasText("does nothing on this provider"))
    }

    func testAModelWithoutThinkingSaysTheSettingIsIgnored() {
        let caps = PsmithModelCapabilities(streaming: true, thinking: false, toolUse: true, vision: false, promptCaching: false)
        XCTAssertTrue(mount(CallSettingsBox(), capabilities: caps).hasText("doesn't support thinking"))
        let thinks = PsmithModelCapabilities(streaming: true, thinking: true, toolUse: true, vision: false, promptCaching: false)
        XCTAssertFalse(mount(CallSettingsBox(), capabilities: thinks).hasText("doesn't support thinking"))
    }

    func testMenusShowTheStoredValueOrWhatTheyInherit() {
        var stored = PsmithCallSettings(thinking: PsmithThinkingSettings(effort: .high))
        var anthropic = PsmithAnthropicExtras()
        anthropic.cacheTTL = .oneHour
        stored.anthropic = anthropic
        var below = PsmithCallSettings(thinking: PsmithThinkingSettings(effort: .low))
        var belowAnthropic = PsmithAnthropicExtras()
        belowAnthropic.cacheEnabled = false
        belowAnthropic.cacheTTL = .fiveMinutes
        below.anthropic = belowAnthropic

        let set = mount(CallSettingsBox(stored), inherited: below)
        XCTAssertEqual(set.values(of: "Effort"), [PsmithThinkingEffort.high.label])
        XCTAssertEqual(set.values(of: "Cache TTL"), ["1 hour"])
        XCTAssertEqual(set.values(of: "Prompt caching"), ["Inherit (Off)"])
        XCTAssertTrue(set.has("Reset to inherited (\(PsmithThinkingEffort.low.label))"))

        let box = CallSettingsBox(stored)
        let host = mount(box, inherited: below)
        host.press("Reset to inherited (\(PsmithThinkingEffort.low.label))")
        XCTAssertNil(box.settings.thinking, "clearing the only thinking field drops the whole block")
        host.press("Reset to inherited (5 min)")
        XCTAssertNil(box.settings.anthropic)
    }

    // MARK: Provider extras

    func testExtrasTabsFollowTheDriverThenTheTap() {
        let host = mount(CallSettingsBox(), driver: "google")
        XCTAssertTrue(host.has("Applies to the currently selected model’s provider."))
        XCTAssertTrue(host.has("Candidate count"))
        XCTAssertFalse(host.has("Seed"))

        host.press("OpenAI")
        XCTAssertTrue(host.has("Saved, but only used when running on OpenAI."))
        XCTAssertTrue(host.has("Seed"))
        XCTAssertFalse(host.has("Candidate count"))

        host.press("Anthropic")
        XCTAssertTrue(host.has("Cache TTL"))
        XCTAssertTrue(host.has("Saved, but only used when running on Anthropic."))
    }

    func testProviderLayersShowOnlyTheirOwnExtras() {
        let openai = mount(CallSettingsBox(), driver: "openai-compatible", showAll: false, style: .settings)
        XCTAssertTrue(openai.has("OpenAI extras"))
        XCTAssertTrue(openai.has("Seed"))
        XCTAssertFalse(openai.has("Cache TTL"))
        XCTAssertFalse(openai.has("Provider extras"))

        let anthropic = mount(CallSettingsBox(), driver: "anthropic", showAll: false, style: .settings)
        XCTAssertTrue(anthropic.has("Anthropic extras"))
        XCTAssertTrue(anthropic.has("1 hour costs more to write but survives stop-and-resume work."))

        let google = mount(CallSettingsBox(), driver: "google", showAll: false, style: .settings)
        XCTAssertTrue(google.has("Google extras"))
        XCTAssertTrue(google.has("Harassment"))

        let other = mount(CallSettingsBox(), driver: "claude-code", showAll: false, style: .settings)
        XCTAssertFalse(other.hasText("extras"))
    }

    func testOpenAIExtrasWriteTheirOwnBlockAndDropItWhenEmpty() {
        let box = CallSettingsBox()
        var below = PsmithOpenAIExtras()
        below.seed = 42
        let host = mount(box, inherited: PsmithCallSettings(openai: below), driver: "openai-compatible")

        host.press("Increase seed")
        XCTAssertEqual(box.settings.openai?.seed, 42)
        host.press("Increase seed")
        XCTAssertEqual(box.settings.openai?.seed, 43)

        host.press("Increase top logprobs")
        XCTAssertEqual(box.settings.openai?.topLogprobs, 0, "an unset count starts at the bottom of its range")
        host.press("Increase top logprobs")
        XCTAssertEqual(box.settings.openai?.topLogprobs, 1)

        host.adjust("Frequency penalty", up: true)
        XCTAssertEqual(try XCTUnwrap(box.settings.openai?.frequencyPenalty), -1.9, accuracy: 0.0001)
        host.adjust("Presence penalty", up: false)
        XCTAssertEqual(try XCTUnwrap(box.settings.openai?.presencePenalty), -2, accuracy: 0.0001)

        host.press("Reset to inherited (42)")
        XCTAssertNil(box.settings.openai?.seed)
        box.settings.openai?.topLogprobs = nil
        box.settings.openai?.presencePenalty = nil
        host.settle()
        host.press("Reset to inherited")
        XCTAssertNil(box.settings.openai, "the last cleared field should drop the OpenAI block")
    }

    func testLogitBiasIsTypedAsJSON() throws {
        let box = CallSettingsBox()
        let host = mount(box, driver: "openai-compatible")
        let editor = try XCTUnwrap(host.textViews().first, "no JSON editor")
        host.type(#"{"50256": -100, "198": 2.5, "nope": 1}"#, into: editor)
        XCTAssertEqual(box.settings.openai?.logitBias, [50_256: -100, 198: 2.5], "non-numeric token ids are dropped")
        XCTAssertFalse(host.has("Doesn't parse as JSON."))

        host.type("{oops", into: editor)
        XCTAssertTrue(host.has("Doesn't parse as JSON."), "\(host.labels())")
        XCTAssertNil(box.settings.openai, "text that isn't a JSON object clears the bias")
    }

    func testStoredLogitBiasShowsSortedAndResets() throws {
        var extras = PsmithOpenAIExtras()
        extras.logitBias = [7: 1.5, 3: -2]
        let box = CallSettingsBox(PsmithCallSettings(openai: extras))
        let host = mount(box, driver: "openai-compatible")
        let editor = try XCTUnwrap(host.textViews().first)
        let text = try XCTUnwrap(editor.text)
        XCTAssertLessThan(try XCTUnwrap(text.range(of: "\"3\"")).lowerBound, try XCTUnwrap(text.range(of: "\"7\"")).lowerBound)
        host.press("Reset logit bias")
        XCTAssertNil(box.settings.openai)
    }

    func testInheritedLogitBiasIsSummarised() {
        var extras = PsmithOpenAIExtras()
        extras.logitBias = [7: 1.5, 3: -2]
        let host = mount(CallSettingsBox(), inherited: PsmithCallSettings(openai: extras), driver: "openai-compatible")
        XCTAssertTrue(host.has("Inherits (2 entries)"), "\(host.labels())")
    }

    func testAJSONSchemaFormatEditsItsNameDescriptionAndStrictness() throws {
        var extras = PsmithOpenAIExtras()
        extras.responseFormat = .jsonSchema(name: "", description: nil, schema: Data(), strict: nil)
        let box = CallSettingsBox(PsmithCallSettings(openai: extras))
        let host = mount(box, driver: "openai-compatible")

        host.type("invoice", into: try XCTUnwrap(host.field(placeholder: "Schema name")))
        host.type("One invoice", into: try XCTUnwrap(host.field(placeholder: "Description (optional)")))
        host.press("Strict")
        let schemaEditor = try XCTUnwrap(host.textViewsInOrder().first)
        host.type(#"{"type":"object"}"#, into: schemaEditor)

        guard case .jsonSchema(let name, let description, let schema, let strict) = box.settings.openai?.responseFormat else {
            return XCTFail("the format changed kind: \(String(describing: box.settings.openai?.responseFormat))")
        }
        XCTAssertEqual(name, "invoice")
        XCTAssertEqual(description, "One invoice")
        XCTAssertEqual(strict, true)
        XCTAssertEqual(String(data: schema, encoding: .utf8), #"{"type":"object"}"#)

        host.type("", into: try XCTUnwrap(host.field(holding: "One invoice")))
        guard case .jsonSchema(_, let cleared, _, _) = box.settings.openai?.responseFormat else { return XCTFail() }
        XCTAssertNil(cleared, "an emptied description is stored as none")
    }

    func testGoogleExtrasWriteTheirOwnBlock() throws {
        let box = CallSettingsBox()
        var below = PsmithGoogleExtras()
        below.responseMimeType = "text/plain"
        below.responseSchema = Data("{}".utf8)
        let host = mount(box, inherited: PsmithCallSettings(google: below), driver: "google")
        XCTAssertTrue(host.has("Inherits (set)"))

        host.type("application/json", into: try XCTUnwrap(host.field(placeholder: "Inherits text/plain")))
        XCTAssertEqual(box.settings.google?.responseMimeType, "application/json")
        host.press("Reset response mime type")
        XCTAssertNil(box.settings.google, "clearing the only Google field drops the block")

        host.press("Increase candidate count")
        XCTAssertEqual(box.settings.google?.candidateCount, 1)
        host.press("Increase candidate count")
        XCTAssertEqual(box.settings.google?.candidateCount, 2)

        let editor = try XCTUnwrap(host.textViews().first)
        host.type(#"{"type":"string"}"#, into: editor)
        XCTAssertEqual(box.settings.google?.responseSchema.flatMap { String(data: $0, encoding: .utf8) }, #"{"type":"string"}"#)
        host.press("Reset response schema")
        XCTAssertNil(box.settings.google?.responseSchema)
        XCTAssertEqual(box.settings.google?.candidateCount, 2)
    }

    func testGoogleSafetyShowsStoredAndInheritedThresholds() {
        var safety = PsmithSafetySettings()
        safety.harassment = .blockOnlyHigh
        var extras = PsmithGoogleExtras()
        extras.safetySettings = safety
        var belowSafety = PsmithSafetySettings()
        belowSafety.hateSpeech = .blockLowAndAbove
        belowSafety.sexuallyExplicit = .blockMediumAndAbove
        belowSafety.dangerousContent = .blockNone
        var below = PsmithGoogleExtras()
        below.safetySettings = belowSafety
        let host = mount(CallSettingsBox(PsmithCallSettings(google: extras)),
                         inherited: PsmithCallSettings(google: below), driver: "google")
        XCTAssertEqual(host.values(of: "Harassment"), ["High"])
        XCTAssertEqual(host.values(of: "Hate speech"), ["Inherit (Low+)"])
        XCTAssertEqual(host.values(of: "Sexually explicit"), ["Inherit (Med+)"])
        XCTAssertEqual(host.values(of: "Dangerous content"), ["Inherit (None)"])
    }

    func testOpenAIMenusShowInheritedLabels() {
        var below = PsmithOpenAIExtras()
        below.parallelToolCalls = false
        below.serviceTier = .priority
        below.responseFormat = .jsonObject
        let host = mount(CallSettingsBox(), inherited: PsmithCallSettings(openai: below), driver: "openai-compatible")
        XCTAssertEqual(host.values(of: "Parallel tool calls"), ["Inherit (Off)"])
        XCTAssertEqual(host.values(of: "Service tier"), ["Inherit (Priority)"])
        XCTAssertEqual(host.values(of: "Response format"), ["Inherit (JSON object)"])
    }

    // MARK: Pure helpers

    func testJSONEditorParseCheck() {
        XCTAssertTrue(IKJSONEditor.parses(#"  {"a": 1}  "#))
        XCTAssertTrue(IKJSONEditor.parses("[1, 2]"))
        XCTAssertFalse(IKJSONEditor.parses("{a: 1}"))
        XCTAssertFalse(IKJSONEditor.parses(""))
    }

    func testDiffCountsFieldsNotBlocks() {
        let empty = PsmithCallSettings()
        XCTAssertEqual(IKCallSettingsDiff.count(empty, empty), 0)
        XCTAssertEqual(IKCallSettingsDiff.setCount(empty), 0)

        var a = PsmithCallSettings(temperature: 0.4, maxOutputTokens: 1_024, stopSequences: ["END"],
                                   thinking: PsmithThinkingSettings(effort: .medium), explicitCache: true)
        var openai = PsmithOpenAIExtras()
        openai.seed = 7
        openai.logitBias = [1: 2]
        openai.responseFormat = .jsonObject
        a.openai = openai
        var safety = PsmithSafetySettings()
        safety.harassment = .blockNone
        var google = PsmithGoogleExtras()
        google.safetySettings = safety
        google.candidateCount = 2
        a.google = google
        XCTAssertEqual(IKCallSettingsDiff.setCount(a), 10)

        var b = a
        b.temperature = 0.5
        b.openai?.seed = nil
        b.google?.safetySettings?.hateSpeech = .blockOnlyHigh
        XCTAssertEqual(IKCallSettingsDiff.count(a, b), 3)
        XCTAssertEqual(IKCallSettingsDiff.count(b, a), 3)

        // An empty block and a missing one are the same layer.
        var c = empty
        c.openai = PsmithOpenAIExtras()
        c.stopSequences = []
        XCTAssertEqual(IKCallSettingsDiff.count(empty, c), 0)

        XCTAssertEqual(IKCallSettingsDiff.summary(1), "1 unsaved change")
        XCTAssertEqual(IKCallSettingsDiff.summary(3), "3 unsaved changes")
    }

    func testExtrasTabFollowsTheDriver() {
        XCTAssertEqual(IKCallSettingsForm.ExtrasTab(driverType: "openai-compatible"), .openai)
        XCTAssertEqual(IKCallSettingsForm.ExtrasTab(driverType: "google"), .google)
        XCTAssertEqual(IKCallSettingsForm.ExtrasTab(driverType: "anthropic"), .anthropic)
        XCTAssertEqual(IKCallSettingsForm.ExtrasTab(driverType: "claude-code"), .anthropic)
    }
}
