import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The shared `CallSettingsForm`, operated: each control writes through
/// to the settings it is bound to, and unset ones say what they inherit.
@Suite(.serialized)
@MainActor
struct CallSettingsFormTests {
    @Observable
    final class Box {
        var settings: PsmithCallSettings
        init(_ settings: PsmithCallSettings = PsmithCallSettings()) { self.settings = settings }
    }

    private struct Host: View {
        @Bindable var box: Box
        var inherited: PsmithCallSettings?
        let driver: String
        var capabilities: PsmithModelCapabilities? = SnapshotFixtures.capabilitiesAllOn()
        var constraints: PsmithModelConstraints?
        var allSections = true

        var body: some View {
            ScrollView {
                CallSettingsForm(settings: $box.settings, inheritedSettings: inherited, driverType: driver, modelCapabilities: capabilities,
                                 modelConstraints: constraints, showAllProviderSections: allSections)
                    .padding(20)
            }
            .background(SK.window)
        }
    }

    private func mount(_ box: Box, driver: String, inherited: PsmithCallSettings? = nil,
                       capabilities: PsmithModelCapabilities? = SnapshotFixtures.capabilitiesAllOn(),
                       constraints: PsmithModelConstraints? = nil, all: Bool = true, height: CGFloat = 1_700) async -> Bench {
        await Bench.mount(Host(box: box, inherited: inherited, driver: driver, capabilities: capabilities, constraints: constraints, allSections: all),
                          size: CGSize(width: 640, height: height))
    }

    // The form's sliders, steppers, segmented pickers and switches are
    // AppKit controls, so they are set and sent their action (see
    // `ProfilesFormsBench`). The reset, add and remove buttons are SwiftUI
    // buttons and take real clicks.

    private func controls(_ bench: Bench, _ role: String) -> [NSObject] { bench.elements().filter { MacE2E.role($0) == role } }

    /// Moves the `index`th slider to `fraction` of its range.
    private func slide(_ bench: Bench, _ index: Int, to fraction: Double, sourceLocation: SourceLocation = #_sourceLocation) async {
        let all = bench.profilesControls(NSSlider.self)
        guard all.indices.contains(index) else {
            Issue.record("No slider \(index) of \(all.count)", sourceLocation: sourceLocation)
            return
        }
        all[index].doubleValue = all[index].minValue + (all[index].maxValue - all[index].minValue) * fraction
        await bench.profilesSend(all[index])
    }

    /// One press of the `index`th stepper's up or down arrow, `times` over.
    private func step(_ bench: Bench, _ index: Int, up: Bool = true, times: Int = 1, sourceLocation: SourceLocation = #_sourceLocation) async {
        for _ in 0..<times {
            let all = bench.profilesControls(NSStepper.self)
            guard all.indices.contains(index) else {
                Issue.record("No stepper \(index) of \(all.count)", sourceLocation: sourceLocation)
                return
            }
            all[index].doubleValue += up ? all[index].increment : -all[index].increment
            await bench.profilesSend(all[index])
        }
    }

    /// The segmented pickers' names, top to bottom, as accessibility reads them.
    private func groups(_ bench: Bench) -> [String] { controls(bench, "AXRadioGroup").map(MacE2E.name) }

    private func choose(_ bench: Bench, _ group: String, _ label: String, sourceLocation: SourceLocation = #_sourceLocation) async {
        guard let index = groups(bench).firstIndex(of: group) else {
            Issue.record("No picker “\(group)”. Have: \(groups(bench))", sourceLocation: sourceLocation)
            return
        }
        await bench.profilesSelect(segment: label, in: index, sourceLocation: sourceLocation)
    }

    private func segments(_ bench: Bench, _ group: String) -> [String] {
        let all = bench.elements()
        guard let g = all.firstIndex(where: { MacE2E.role($0) == "AXRadioGroup" && MacE2E.name($0) == group }) else { return [] }
        return all[(g + 1)...].prefix { MacE2E.role($0) != "AXRadioGroup" }.filter { MacE2E.role($0) == "AXRadioButton" }.map(MacE2E.name)
    }

    private static let reset = "arrow.counterclockwise"

    // MARK: Common

    @Test
    func theCommonControlsWriteThroughAndEachResetClearsItsOwnField() async throws {
        let box = Box()
        let bench = await mount(box, driver: "openai-compatible")
        defer { bench.close() }
        #expect(bench.has("Sampling temperature. Range [0, 2]; higher = more creative."))
        #expect(bench.all(Self.reset).isEmpty, "nothing to reset while everything inherits")

        await slide(bench, 0, to: 0.5)
        #expect(box.settings.temperature == 1.0, "half of the driver's 0 to 2")
        #expect(bench.has("1.00"))
        await slide(bench, 1, to: 1)
        #expect(box.settings.topP == 1.0)
        await step(bench, 0)
        #expect(box.settings.maxOutputTokens == 257, "one step of 256 up from the floor")
        await step(bench, 1, times: 3)
        #expect(box.settings.topK == 4)
        await step(bench, 1, up: false)
        #expect(box.settings.topK == 3)

        try #require(bench.all(Self.reset).count == 4)
        await bench.click(Self.reset, index: 0)
        #expect(box.settings.temperature == nil)
        #expect(box.settings.topP != nil && box.settings.maxOutputTokens == 257 && box.settings.topK == 3)
        await bench.click(Self.reset, index: 2)
        #expect(box.settings.topK == nil)
        await bench.click(Self.reset, index: 1)
        await bench.click(Self.reset, index: 0)
        #expect(box.settings == PsmithCallSettings())
    }

    @Test
    func stopSequencesAreAddedEditedRemovedAndReset() async throws {
        let box = Box()
        let bench = await mount(box, driver: "anthropic")
        defer { bench.close() }
        await bench.click("Add stop sequence")
        #expect(box.settings.stopSequences == [""])
        await bench.fill("Stop sequence", "END")
        #expect(box.settings.stopSequences == ["END"])
        await bench.click("Add stop sequence")
        await bench.fill("Stop sequence", "###", index: 1)
        #expect(box.settings.stopSequences == ["END", "###"])
        bench.snapshot("stop-sequences")

        await bench.click("Remove", index: 0)
        #expect(box.settings.stopSequences == ["###"])
        // Stop sequences is the only field set, so its reset is the only one.
        await bench.click(Self.reset)
        #expect(box.settings.stopSequences.isEmpty)
        #expect(bench.all("Remove").isEmpty)
    }

    @Test
    func unsetFieldsShowWhatTheyInherit() async throws {
        let inherited = PsmithCallSettings(
            temperature: 0.7, topP: 0.9, maxOutputTokens: 4_096, stopSequences: ["END", "###"], topK: 40,
            thinking: PsmithThinkingSettings(effort: .high),
            anthropic: PsmithAnthropicExtras(cacheEnabled: false, cacheTTL: .oneHour),
            openai: PsmithOpenAIExtras(seed: 7, parallelToolCalls: true, serviceTier: .priority,
                                       responseFormat: .jsonObject, logitBias: [5: 1]),
            google: PsmithGoogleExtras(), explicitCache: true)
        let box = Box()
        let bench = await mount(box, driver: "anthropic", inherited: inherited)
        defer { bench.close() }
        #expect(bench.has("0.70 (Inherited)"))
        #expect(bench.has("0.90 (Inherited)"))
        #expect(bench.has("4,096 (Inherited)"))
        #expect(bench.has("40 (Inherited)"))
        #expect(bench.has("Inherits (2)"), "stop sequences are counted")
        #expect(segments(bench, "Effort").first == "Inherit (High)")
        #expect(bench.has("Enabled (Inherited)"))
        #expect(segments(bench, "Prompt caching").first == "Inherit (Off)")
        #expect(segments(bench, "Cache TTL").first == "Inherit (1 hour)")
        bench.snapshot("inheriting")

        await choose(bench, "Provider extras", "OpenAI")
        await bench.waitFor("the OpenAI extras never showed") { !segments(bench, "Service tier").isEmpty }
        #expect(bench.has("7 (Inherited)"))
        #expect(segments(bench, "Parallel tool calls").first == "Inherit (On)")
        #expect(segments(bench, "Service tier").first == "Inherit (Priority)")
        #expect(segments(bench, "Response format").first == "Inherit (JSON object)")
    }

    @Test
    func aModelsTemperatureRuleIsStatedAndALockReplacesTheSlider() async throws {
        let locked = await mount(Box(), driver: "anthropic", constraints: PsmithModelConstraints(temperature: PsmithRange(lockedAt: 1)), height: 700)
        defer { locked.close() }
        #expect(locked.has("This model locks temperature at 1.00. The slider is disabled."))
        #expect(locked.has("locked"))
        #expect(controls(locked, "AXSlider").count == 1, "only Top P keeps a slider")

        let floor = await mount(Box(), driver: "anthropic", constraints: PsmithModelConstraints(temperature: PsmithRange(min: 0.2)), height: 700)
        defer { floor.close() }
        #expect(floor.has("Sampling temperature. This model accepts [0.20, ∞]."))
        let ceiling = await mount(Box(), driver: "google", constraints: PsmithModelConstraints(temperature: PsmithRange(max: 1.5)), height: 700)
        defer { ceiling.close() }
        #expect(ceiling.has("Sampling temperature. This model accepts [0, 1.50]."))
        // A range that runs backwards is ignored and the driver's own applies.
        let box = Box()
        let backwards = await mount(box, driver: "anthropic", constraints: PsmithModelConstraints(temperature: PsmithRange(min: 0.9, max: 0.1)), height: 700)
        defer { backwards.close() }
        await slide(backwards, 0, to: 1)
        #expect(box.settings.temperature == 1.0, "Anthropic's own ceiling")

        let plain = await mount(Box(), driver: "ollama", all: false, height: 700)
        defer { plain.close() }
        #expect(plain.has("Sampling temperature."))
        #expect(!plain.has(containing: "EXTRAS"), "an unknown driver has no extras of its own")
    }

    // MARK: Thinking and caching

    @Test
    func effortAndExplicitCachingSetAndGoBackToInherit() async throws {
        let box = Box()
        let bench = await mount(box, driver: "anthropic", capabilities: SnapshotFixtures.capabilitiesNoThinking())
        defer { bench.close() }
        #expect(bench.has(containing: "The selected model doesn't support thinking"))
        #expect(segments(bench, "Effort") == ["Inherit", "Off", "Low", "Medium", "High", "Extra high"])
        await choose(bench, "Effort", "Extra high")
        #expect(box.settings.thinking?.effort == .xhigh)
        await choose(bench, "Effort", "Inherit")
        #expect(box.settings.thinking == nil)

        #expect(bench.has("Inherit"))
        let toggle = try #require(controls(bench, "AXCheckBox").first)
        await bench.press(toggle)
        #expect(box.settings.explicitCache == true)
        await bench.waitForLabel("Enabled")
        await bench.press(try #require(controls(bench, "AXCheckBox").first))
        #expect(box.settings.explicitCache == false)
        await bench.waitForLabel("Disabled")
        await bench.click(Self.reset)
        #expect(box.settings.explicitCache == nil)
    }

    // MARK: Provider extras

    @Test
    func anthropicCachingChoicesAreStoredAndEmptyOutTogether() async throws {
        let box = Box()
        let bench = await mount(box, driver: "anthropic")
        defer { bench.close() }
        #expect(bench.has("Applies to the currently selected model's provider."))
        #expect(segments(bench, "Prompt caching").first == "Inherit (On, default)")
        #expect(segments(bench, "Cache TTL").first == "Inherit (5 min, default)")
        await choose(bench, "Cache TTL", "1 hour")
        #expect(box.settings.anthropic?.cacheTTL == .oneHour)
        await choose(bench, "Prompt caching", "Off")
        #expect(box.settings.anthropic?.cacheEnabled == false)
        await choose(bench, "Prompt caching", "On")
        #expect(box.settings.anthropic?.cacheEnabled == true)
        await choose(bench, "Cache TTL", "5 min")
        #expect(box.settings.anthropic?.cacheTTL == .fiveMinutes)
        await choose(bench, "Prompt caching", "Inherit (On, default)")
        await choose(bench, "Cache TTL", "Inherit (5 min, default)")
        #expect(box.settings.anthropic == nil)

        await choose(bench, "Provider extras", "Google")
        await bench.waitForLabel("Saved, but only used when running on Google.")
        await choose(bench, "Provider extras", "OpenAI")
        await bench.waitForLabel("Saved, but only used when running on OpenAI.")
    }

    @Test
    func openAIExtrasWriteThroughAndASchemaOpensItsEditor() async throws {
        let box = Box()
        let bench = await mount(box, driver: "openai-compatible", height: 2_100)
        defer { bench.close() }
        // Steppers: max tokens, top K, then seed and top logprobs. Sliders:
        // temperature, top P, then the two penalties.
        await step(bench, 2, times: 2)
        #expect(box.settings.openai?.seed == -999_998)
        await step(bench, 3, times: 2)
        #expect(box.settings.openai?.topLogprobs == 2)
        await slide(bench, 2, to: 1)
        #expect(box.settings.openai?.frequencyPenalty == 2.0)
        await slide(bench, 3, to: 0.75)
        #expect(box.settings.openai?.presencePenalty == 1.0)
        await choose(bench, "Parallel tool calls", "Off")
        #expect(box.settings.openai?.parallelToolCalls == false)
        await choose(bench, "Service tier", "Standard")
        #expect(box.settings.openai?.serviceTier == .standard)
        await choose(bench, "Response format", "Text")
        #expect(box.settings.openai?.responseFormat == .text)
        await choose(bench, "Response format", "JSON object")
        #expect(box.settings.openai?.responseFormat == .jsonObject)
        #expect(bench.field("Schema name") == nil)

        await choose(bench, "Response format", "JSON schema")
        await bench.waitFor("the schema editor never showed") { bench.field("Schema name") != nil }
        await bench.fill("Schema name", "verdict")
        await bench.fill("Description (optional)", "A ruling")
        let strict = try #require(controls(bench, "AXCheckBox").last)
        #expect(MacE2E.name(strict) == "Strict")
        await bench.press(strict)
        guard await bench.waitFor("no schema and bias editors", { bench.editors().count == 2 }) else { return }
        await bench.profilesTypeVerbatim(#"{"type":"object"}"#, into: bench.editors()[0])
        guard case .jsonSchema(let name, let description, let schema, let isStrict)? = box.settings.openai?.responseFormat else {
            Issue.record("no schema format: \(String(describing: box.settings.openai?.responseFormat))")
            return
        }
        #expect(name == "verdict")
        #expect(description == "A ruling")
        #expect(isStrict == true)
        #expect(String(data: schema, encoding: .utf8) == #"{"type":"object"}"#)
        // Picking the format again keeps the schema already written.
        await choose(bench, "Response format", "JSON schema")
        #expect(box.settings.openai?.responseFormat == .jsonSchema(name: "verdict", description: "A ruling", schema: schema, strict: true))
        await bench.fill("Description (optional)", "")
        if case .jsonSchema(_, let cleared, _, _)? = box.settings.openai?.responseFormat { #expect(cleared == nil) }
        bench.snapshot("openai-schema")

        await bench.profilesTypeVerbatim(#"{"type":"#, into: bench.editors()[0])
        await bench.waitForLabel("Doesn't parse as JSON.")

        // Token ids that aren't integers and biases that aren't numbers are dropped.
        await bench.profilesTypeVerbatim(#"{"5": 1, "word": 2, "7": 1.5, "9": "high"}"#, into: bench.editors()[1])
        #expect(box.settings.openai?.logitBias == [5: 1, 7: 1.5])
        await bench.click(Self.reset, index: bench.all(Self.reset).count - 1)
        #expect(box.settings.openai?.logitBias.isEmpty == true)

        await choose(bench, "Response format", "Inherit")
        #expect(box.settings.openai?.responseFormat == nil)
        #expect(bench.field("Schema name") == nil)
        await choose(bench, "Parallel tool calls", "Inherit")
        await choose(bench, "Service tier", "Inherit")
        #expect(box.settings.openai?.parallelToolCalls == nil && box.settings.openai?.serviceTier == nil)
    }

    @Test
    func aStoredBiasIsShownAsSortedJSONAndInheritedExtrasAreNamed() async throws {
        let inherited = PsmithCallSettings(
            openai: PsmithOpenAIExtras(responseFormat: .jsonSchema(name: "x", description: nil, schema: Data(), strict: nil), logitBias: [1: 2, 3: 4]),
            google: PsmithGoogleExtras(safetySettings: PsmithSafetySettings(harassment: .blockMediumAndAbove, hateSpeech: .blockNone,
                                                                            sexuallyExplicit: .blockLowAndAbove, dangerousContent: .blockOnlyHigh),
                                       responseMimeType: "application/json", responseSchema: Data("{}".utf8), candidateCount: 3))
        let box = Box(PsmithCallSettings(openai: PsmithOpenAIExtras(serviceTier: .auto, logitBias: [50256: -100, 7: 2])))
        let bench = await mount(box, driver: "openai-compatible", inherited: inherited, all: false, height: 1_900)
        defer { bench.close() }
        #expect(bench.has("OPENAI EXTRAS"))
        #expect(!bench.has("PROVIDER EXTRAS"), "a provider's own page shows only its extras")
        #expect(segments(bench, "Response format").first == "Inherit (JSON schema)")
        guard await bench.waitFor("no bias editor", { bench.editors().count == 1 }) else { return }
        #expect(bench.editors()[0].string == "{\n  \"7\" : 2,\n  \"50256\" : -100\n}")

        let google = await mount(Box(), driver: "google", inherited: inherited, all: false, height: 1_900)
        defer { google.close() }
        #expect(google.has("GOOGLE EXTRAS"))
        #expect(segments(google, "Harassment").first == "Inherit (Med+)")
        #expect(segments(google, "Hate speech").first == "Inherit (None)")
        #expect(segments(google, "Sexually explicit").first == "Inherit (Low+)")
        #expect(segments(google, "Dangerous content").first == "Inherit (High)")
        #expect(google.field("Inherits application/json") != nil, "the inherited MIME type is the placeholder")
        #expect(google.has("3 (Inherited)"))

        let anthropic = await mount(Box(), driver: "anthropic", all: false, height: 1_200)
        defer { anthropic.close() }
        #expect(anthropic.has("ANTHROPIC EXTRAS"))
    }

    @Test
    func googleExtrasWriteThroughAndClear() async throws {
        let box = Box()
        let bench = await mount(box, driver: "google", height: 2_000)
        defer { bench.close() }
        await choose(bench, "Harassment", "Med+")
        await choose(bench, "Hate speech", "None")
        await choose(bench, "Sexually explicit", "Low+")
        await choose(bench, "Dangerous content", "High")
        let safety = box.settings.google?.safetySettings
        #expect(safety?.harassment == .blockMediumAndAbove)
        #expect(safety?.hateSpeech == .blockNone)
        #expect(safety?.sexuallyExplicit == .blockLowAndAbove)
        #expect(safety?.dangerousContent == .blockOnlyHigh)

        await bench.fill("(unset)", "application/json")
        #expect(box.settings.google?.responseMimeType == "application/json")
        guard await bench.waitFor("no schema editor", { bench.editors().count == 1 }) else { return }
        await bench.profilesTypeVerbatim(#"{"type":"array"}"#, into: bench.editors()[0])
        #expect(box.settings.google?.responseSchema == Data(#"{"type":"array"}"#.utf8))
        // Steppers: max tokens, top K, candidate count.
        await step(bench, 2, times: 2)
        #expect(box.settings.google?.candidateCount == 3)
        bench.snapshot("google-set")

        // Resets, top to bottom: MIME type, schema, candidate count.
        try #require(bench.all(Self.reset).count == 3)
        await bench.click(Self.reset, index: 2)
        #expect(box.settings.google?.candidateCount == nil)
        await bench.click(Self.reset, index: 1)
        #expect(box.settings.google?.responseSchema == nil)
        await bench.click(Self.reset, index: 0)
        #expect(box.settings.google?.responseMimeType == nil)
        for row in ["Harassment", "Hate speech", "Sexually explicit", "Dangerous content"] { await choose(bench, row, "Inherit") }
        #expect(box.settings.google == nil, "the last cleared field takes the group with it")
    }
}
