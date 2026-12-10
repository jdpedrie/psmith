import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// `SKCallSettings`, one layer of call settings as the Models pane and a
/// profile's Model tab draw it, driven with real clicks and typed text
/// against a binding the test reads back.
@Suite(.serialized)
@MainActor
struct SKCallSettingsTests {
    @Observable
    final class Box {
        var settings: PsmithCallSettings
        init(_ settings: PsmithCallSettings = PsmithCallSettings()) { self.settings = settings }
    }

    private struct Host: View {
        @Bindable var box: Box
        var inherited: PsmithCallSettings?
        var inheritedFrom: String?
        let driver: String
        var driverTabs = false
        var constraints: PsmithModelConstraints?

        var body: some View {
            ScrollView {
                SKCallSettings(settings: $box.settings, inherited: inherited, inheritedFrom: inheritedFrom,
                               driver: driver, driverTabs: driverTabs, constraints: constraints)
                    .padding(20)
            }
            .background(SK.window)
        }
    }

    private func mount(_ box: Box, driver: String, inherited: PsmithCallSettings? = nil, from: String? = nil, tabs: Bool = false,
                       constraints: PsmithModelConstraints? = nil, height: CGFloat = 1_150) async -> Bench {
        await Bench.mount(Host(box: box, inherited: inherited, inheritedFrom: from, driver: driver, driverTabs: tabs, constraints: constraints),
                          size: CGSize(width: 780, height: height))
    }

    private func sliders(_ bench: Bench) -> [NSObject] { bench.elements().filter { MacE2E.role($0) == "AXSlider" } }

    /// A press on a slider's track at `fraction` of its width.
    private func set(_ bench: Bench, slider index: Int, to fraction: CGFloat, sourceLocation: SourceLocation = #_sourceLocation) async {
        let all = sliders(bench)
        guard all.indices.contains(index), let f = bench.frame(all[index]) else {
            Issue.record("No slider \(index) of \(all.count)", sourceLocation: sourceLocation)
            return
        }
        await bench.click(at: CGPoint(x: f.minX + f.width * fraction, y: f.midY))
    }

    // MARK: Pure

    @Test
    func anUnknownDriverIsTreatedAsOpenAICompatible() {
        #expect(SKCallSettings.normalized("anthropic") == "anthropic")
        #expect(SKCallSettings.normalized("google") == "google")
        #expect(SKCallSettings.normalized("openai") == "openai-compatible")
        #expect(SKCallSettings.normalized("ollama") == "openai-compatible")
        #expect(SKCallSettings.effortLabel(.xhigh) == "Max")
        #expect(SKCallSettings.effortLabel(.medium) == "Medium")
    }

    @Test
    func logitBiasRoundTripsThroughItsJSONAndRefusesWhatIsNotTokenToNumber() {
        #expect(SKCallSettings.encodeBias([:]) == Data())
        #expect(String(data: SKCallSettings.encodeBias([50256: -100, 7: 2.5]), encoding: .utf8) == #"{"7":2.5,"50256":-100}"#)
        #expect(SKCallSettings.decodeBias(Data()) == [:])
        #expect(SKCallSettings.decodeBias(Data(#"{"50256": -100, "7": 2.5}"#.utf8)) == [50256: -100, 7: 2.5])
        #expect(SKCallSettings.decodeBias(Data(#"{"word": 1}"#.utf8)) == nil, "a key that isn't a token id")
        #expect(SKCallSettings.decodeBias(Data(#"{"7": "high"}"#.utf8)) == nil, "a value that isn't a number")
        #expect(SKCallSettings.decodeBias(Data("[1, 2]".utf8)) == nil)
    }

    // MARK: Sampling

    @Test
    func theSteppersStartAtTheBoundStepClampAndClear() async throws {
        let box = Box()
        let bench = await mount(box, driver: "anthropic")
        defer { bench.close() }
        #expect(!bench.has("Reset Max output tokens"), "nothing to reset while it inherits")

        await bench.click("Increase", after: "Max output tokens")
        #expect(box.settings.maxOutputTokens == 1, "the first step lands on the lower bound")
        await bench.click("Increase", after: "Max output tokens")
        #expect(box.settings.maxOutputTokens == 257)
        #expect(bench.field("Value")?.stringValue == "257")
        await bench.click("Decrease", after: "Max output tokens")
        await bench.click("Decrease", after: "Max output tokens")
        #expect(box.settings.maxOutputTokens == 1, "it stops at the bound")

        await bench.fill("Value", "4,096")
        await bench.submit("Value")
        #expect(box.settings.maxOutputTokens == 4_096)
        await bench.fill("Value", "999999")
        await bench.submit("Value")
        #expect(box.settings.maxOutputTokens == 200_000, "typed past the range, it clamps")
        #expect(bench.field("Value")?.stringValue == "200,000")
        await bench.fill("Value", "lots")
        await bench.submit("Value")
        #expect(box.settings.maxOutputTokens == nil, "no digits means inherit")

        await bench.click("Decrease", after: "Top K")
        #expect(box.settings.topK == 1)
        await bench.click("Reset Top K")
        #expect(box.settings.topK == nil)
        #expect(!bench.has("Reset Top K"))
    }

    @Test
    func theSlidersSetAValueOnTheirStepAndResetClearsIt() async throws {
        let box = Box()
        let bench = await mount(box, driver: "openai-compatible")
        defer { bench.close() }
        #expect(bench.has("0 to 2. Higher is more varied."))
        try #require(sliders(bench).count == 4, "temperature, top P and the two penalties")

        await set(bench, slider: 0, to: 0.5)
        #expect(box.settings.temperature == 1.0)
        await bench.waitForLabel("1.00")
        await set(bench, slider: 1, to: 0.25)
        #expect(abs((box.settings.topP ?? -1) - 0.25) < 0.001)
        await bench.click("Reset Temperature")
        #expect(box.settings.temperature == nil)
        #expect(box.settings.topP != nil, "one reset clears one field")

        await set(bench, slider: 2, to: 0.75)
        #expect(abs((box.settings.openai?.frequencyPenalty ?? -9) - 1.0) < 0.001)
        await set(bench, slider: 3, to: 0.25)
        #expect(abs((box.settings.openai?.presencePenalty ?? -9) + 1.0) < 0.001)
        await bench.waitForLabel("-1.0")
        await bench.click("Reset Frequency penalty")
        await bench.click("Reset Presence penalty")
        #expect(box.settings.openai == nil, "the last cleared extra takes the empty group with it")
    }

    @Test
    func stopSequencesAreAddedOnceRemovedByTheirChipAndReset() async throws {
        let box = Box()
        let bench = await mount(box, driver: "anthropic")
        defer { bench.close() }
        await bench.click("Add", after: "Stop sequences")
        await bench.fill("Stop sequence", "END")
        await bench.submit("Stop sequence")
        #expect(box.settings.stopSequences == ["END"])
        #expect(bench.field("Stop sequence") == nil, "the field closes once the sequence is in")

        await bench.click("Add", after: "Stop sequences")
        await bench.fill("Stop sequence", "END")
        await bench.submit("Stop sequence")
        #expect(box.settings.stopSequences == ["END"], "a duplicate is not added")
        await bench.click("Add", after: "Stop sequences")
        await bench.submit("Stop sequence")
        #expect(box.settings.stopSequences == ["END"], "nor an empty one")
        await bench.click("Add", after: "Stop sequences")
        await bench.fill("Stop sequence", "###")
        await bench.submit("Stop sequence")
        #expect(box.settings.stopSequences == ["END", "###"])
        bench.snapshot("stop-sequences")

        await bench.click("END")
        #expect(box.settings.stopSequences == ["###"])
        await bench.click("Reset Stop sequences")
        #expect(box.settings.stopSequences.isEmpty)
    }

    // MARK: Thinking and caching

    @Test
    func thinkingEffortAndLongCacheSetAndGoBackToInherit() async throws {
        let box = Box()
        let bench = await mount(box, driver: "anthropic")
        defer { bench.close() }
        await bench.click("Max")
        #expect(box.settings.thinking?.effort == .xhigh)
        #expect(Bench.isSelected(bench.control("Max")))
        await bench.click("Inherit", after: "Thinking effort")
        #expect(box.settings.thinking == nil)
        await bench.click("Low")
        await bench.click("Reset Thinking effort")
        #expect(box.settings.thinking == nil)

        #expect(bench.value("Long cache") == "0")
        await bench.click("Long cache")
        #expect(box.settings.explicitCache == true)
        await bench.click("Long cache")
        #expect(box.settings.explicitCache == false, "off is a setting of its own, not inherit")
        #expect(bench.has("Reset Long cache"))
        await bench.click("Reset Long cache")
        #expect(box.settings.explicitCache == nil)
    }

    @Test
    func unsetFieldsSayWhatTheyInheritAndFromWhere() async throws {
        let inherited = PsmithCallSettings(temperature: 0.7, topP: 0.9, maxOutputTokens: 4_096, stopSequences: ["END", "###"], topK: 40,
                                           thinking: PsmithThinkingSettings(effort: .xhigh), explicitCache: true)
        let box = Box(PsmithCallSettings(topK: 12))
        let bench = await mount(box, driver: "anthropic", inherited: inherited, from: "Claude Opus and Anthropic")
        defer { bench.close() }
        #expect(bench.has("0 to 1 for Anthropic. Inherits 0.70 from Claude Opus and Anthropic"))
        #expect(bench.has("Inherits 0.90 from Claude Opus and Anthropic"))
        #expect(bench.has("Inherits 4,096 from Claude Opus and Anthropic"))
        #expect(bench.has("Inherits 2 from Claude Opus and Anthropic"), "stop sequences are counted")
        #expect(bench.has("Inherits Max from Claude Opus and Anthropic"))
        #expect(bench.has(containing: "Inherits on from Claude Opus and Anthropic"))
        #expect(bench.has("Anthropic and Google only."), "a field this layer sets drops its inherits line")
        #expect(bench.value("Long cache") == "1", "the switch shows the inherited state")
        bench.snapshot("inheriting")

        let plain = await mount(Box(), driver: "anthropic", inherited: inherited)
        defer { plain.close() }
        #expect(!plain.has(containing: "Inherits"), "with no source named there is nothing to say")
    }

    @Test
    func aModelsTemperatureLimitsAreNamedAndALockDisablesTheSlider() async throws {
        let ranged = await mount(Box(), driver: "anthropic", constraints: PsmithModelConstraints(temperature: PsmithRange(min: 0.2, max: 0.8)))
        defer { ranged.close() }
        #expect(ranged.has("This model accepts 0.20 to 0.80."))

        let box = Box()
        let locked = await mount(box, driver: "openai-compatible", constraints: PsmithModelConstraints(temperature: PsmithRange(lockedAt: 1)))
        defer { locked.close() }
        #expect(locked.has("This model locks temperature at 1.00."))
        #expect(!Bench.isEnabled(sliders(locked).first))
        await set(locked, slider: 0, to: 0.5)
        #expect(box.settings.temperature == nil, "a locked slider takes no press")
    }

    // MARK: Anthropic

    @Test
    func anthropicCachingChoicesAreKeptAsAGroupThatEmptiesItself() async throws {
        let box = Box()
        let bench = await mount(box, driver: "anthropic")
        defer { bench.close() }
        #expect(bench.has("On by default"))
        #expect(bench.has("5 min by default"))
        #expect(bench.has("Shown for this provider's driver. Profiles and conversations also see the other drivers' settings."))
        await bench.click("1 hour")
        #expect(box.settings.anthropic?.cacheTTL == .oneHour)
        #expect(!bench.has("5 min by default"))
        await bench.click("Off", after: "Prompt caching")
        #expect(box.settings.anthropic?.cacheEnabled == false)
        #expect(!bench.isEnabled("1 hour"), "a lifetime means nothing with caching off")
        await bench.click("On")
        #expect(box.settings.anthropic?.cacheEnabled == true)
        await bench.click("Inherit", after: "Prompt caching")
        await bench.click("Inherit", after: "Cache lifetime")
        #expect(box.settings.anthropic == nil)
    }

    // MARK: OpenAI

    @Test
    func openAISettingsSaveIntoTheirGroupAndASchemaOpensItsRows() async throws {
        let box = Box()
        let bench = await mount(box, driver: "openai-compatible", height: 1_500)
        defer { bench.close() }
        #expect(bench.has("OpenAI"))
        await bench.click("Increase", after: "Seed")
        #expect(box.settings.openai?.seed == -1_000_000)
        await bench.fill("Value", "42", index: 2)
        await bench.submit("Value", index: 2)
        #expect(box.settings.openai?.seed == 42)
        await bench.click("Increase", after: "Top logprobs")
        await bench.click("Increase", after: "Top logprobs")
        #expect(box.settings.openai?.topLogprobs == 1)
        await bench.click("On", after: "Parallel tool calls")
        #expect(box.settings.openai?.parallelToolCalls == true)
        await bench.click("Priority")
        #expect(box.settings.openai?.serviceTier == .priority)
        await bench.click("Text")
        #expect(box.settings.openai?.responseFormat == .text)
        await bench.click("JSON")
        #expect(box.settings.openai?.responseFormat == .jsonObject)
        #expect(bench.field("Schema name") == nil)

        await bench.click("JSON schema")
        await bench.waitFor("the schema rows never showed") { bench.field("Schema name") != nil }
        #expect(bench.field("Schema name")?.stringValue == "answer")
        #expect(bench.value("Strict") == "1")
        await bench.fill("Schema name", "reply")
        await bench.click("Strict")
        guard await bench.waitFor("no schema and bias editors", { bench.editors().count == 2 }) else { return }
        await bench.profilesTypeVerbatim(#"{"type":"object"}"#, into: bench.editors()[0])
        guard case .jsonSchema(let name, _, let schema, let strict)? = box.settings.openai?.responseFormat else {
            Issue.record("no schema format: \(String(describing: box.settings.openai?.responseFormat))")
            return
        }
        #expect(name == "reply")
        #expect(strict == false)
        #expect(String(data: schema, encoding: .utf8) == #"{"type":"object"}"#)
        bench.snapshot("openai-schema")

        // Text that doesn't parse is flagged and the last good schema is kept.
        await bench.profilesTypeVerbatim(#"{"type":"#, into: bench.editors()[0])
        await bench.waitForLabel("Doesn't parse as JSON.")
        if case .jsonSchema(_, _, let kept, _)? = box.settings.openai?.responseFormat {
            #expect(String(data: kept, encoding: .utf8) == #"{"type":"object"}"#)
        }

        await bench.profilesTypeVerbatim(#"{"50256": -100}"#, into: bench.editors()[1])
        #expect(box.settings.openai?.logitBias == [50256: -100])
        await bench.profilesTypeVerbatim(#"{"word": 1}"#, into: bench.editors()[1])
        #expect(box.settings.openai?.logitBias == [50256: -100], "a bias that isn't token to number is not taken")
        await bench.type("", into: bench.editors()[1])
        #expect(box.settings.openai?.logitBias.isEmpty == true)

        await bench.click("Reset Response format")
        #expect(box.settings.openai?.responseFormat == nil)
        #expect(bench.field("Schema name") == nil)
        await bench.click("Reset Seed")
        await bench.click("Reset Top logprobs")
        await bench.click("Inherit", after: "Parallel tool calls")
        await bench.click("Inherit", after: "Service tier")
        #expect(box.settings.openai == nil)
    }

    @Test
    func aStoredBiasAndSchemaAreShownAsTheirJSON() async throws {
        let box = Box(PsmithCallSettings(openai: PsmithOpenAIExtras(
            responseFormat: .jsonSchema(name: "verdict", description: "A ruling", schema: Data(#"{"type":"string"}"#.utf8), strict: nil),
            logitBias: [9: 5])))
        let bench = await mount(box, driver: "openai-compatible", height: 1_500)
        defer { bench.close() }
        guard await bench.waitFor("no schema and bias editors", { bench.editors().count == 2 }) else { return }
        #expect(bench.editors()[0].string == #"{"type":"string"}"#)
        #expect(bench.editors()[1].string == #"{"9":5}"#)
        #expect(bench.value("Strict") == "0", "unset reads as off")
        await bench.fill("Schema name", "ruling")
        guard case .jsonSchema(let name, let description, _, _)? = box.settings.openai?.responseFormat else {
            Issue.record("the schema format was lost")
            return
        }
        #expect(name == "ruling")
        #expect(description == "A ruling", "a rename keeps the rest of the schema")
    }

    // MARK: Google

    @Test
    func googleSafetyRowsResponseTypeAndCandidatesSaveAndClear() async throws {
        let box = Box()
        let bench = await mount(box, driver: "google", height: 1_300)
        defer { bench.close() }
        #expect(bench.has("Thresholds block replies that score at or above them."))
        await bench.click("Medium+", after: "Harassment")
        await bench.click("None", after: "Hate speech")
        await bench.click("Low+", after: "Sexually explicit")
        await bench.click("High", after: "Dangerous content")
        let safety = box.settings.google?.safetySettings
        #expect(safety?.harassment == .blockMediumAndAbove)
        #expect(safety?.hateSpeech == .blockNone)
        #expect(safety?.sexuallyExplicit == .blockLowAndAbove)
        #expect(safety?.dangerousContent == .blockOnlyHigh)

        await bench.fill("Response type", "application/json")
        #expect(box.settings.google?.responseMimeType == "application/json")
        await bench.click("Increase", after: "Candidates")
        await bench.click("Increase", after: "Candidates")
        #expect(box.settings.google?.candidateCount == 2)
        bench.snapshot("google-set")

        await bench.click("Reset Harassment")
        #expect(box.settings.google?.safetySettings?.harassment == nil)
        await bench.click("Inherit", after: "Hate speech")
        await bench.click("Reset Sexually explicit")
        await bench.click("Reset Dangerous content")
        #expect(box.settings.google?.safetySettings == nil, "the last cleared threshold takes the group with it")
        await bench.fill("Response type", "")
        await bench.click("Reset Candidates")
        #expect(box.settings.google == nil)
    }

    // MARK: Driver tabs

    @Test
    func theDriverSwitchShowsAnotherProvidersSettingsAndSaysTheyWait() async throws {
        let box = Box()
        let bench = await mount(box, driver: "anthropic", tabs: true, height: 1_500)
        defer { bench.close() }
        #expect(bench.has("Provider settings"))
        #expect(bench.has("Prompt caching"))
        #expect(bench.has("Applies to the selected model's provider."))
        #expect(Bench.isSelected(bench.control("Anthropic")))

        await bench.click("Google")
        await bench.waitForLabel("Harassment")
        #expect(!bench.has("Prompt caching"))
        #expect(bench.has("Saved, and used only when the conversation runs on this provider."))
        await bench.click("Low+", after: "Harassment")
        #expect(box.settings.google?.safetySettings?.harassment == .blockLowAndAbove)

        await bench.click("OpenAI")
        await bench.waitForLabel("Seed")
        #expect(bench.has("Saved, and used only when the conversation runs on this provider."))
        bench.snapshot("tabs-other-provider")
        await bench.click("Anthropic")
        await bench.waitForLabel("Prompt caching")
        #expect(bench.has("Applies to the selected model's provider."))
    }
}
