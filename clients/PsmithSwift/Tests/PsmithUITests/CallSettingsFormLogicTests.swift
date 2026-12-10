import Foundation
import SwiftUI
import Testing
@testable import PsmithKit
@testable import PsmithUI

/// CallSettingsForm's logic, called on a form value that is never
/// rendered: the bindings that write through to the settings, the
/// constraint-aware temperature rules, and the labels.
@Suite("CallSettingsForm logic")
@MainActor
struct CallSettingsFormLogicTests {

    func form(
        _ box: Box<PsmithCallSettings>,
        inherited: PsmithCallSettings? = nil,
        driver: String = "anthropic",
        constraints: PsmithModelConstraints? = nil
    ) -> CallSettingsForm {
        CallSettingsForm(
            settings: box.binding, inheritedSettings: inherited, driverType: driver,
            modelCapabilities: nil, modelConstraints: constraints)
    }

    // MARK: - Extras tab

    @Test("the extras tab opens on the driver's provider")
    func extrasTabForDriver() {
        #expect(CallSettingsForm.ProviderExtrasTab(driverType: "openai-compatible") == .openai)
        #expect(CallSettingsForm.ProviderExtrasTab(driverType: "google") == .google)
        #expect(CallSettingsForm.ProviderExtrasTab(driverType: "anthropic") == .anthropic)
        #expect(CallSettingsForm.ProviderExtrasTab(driverType: "something-new") == .anthropic)
        #expect(CallSettingsForm.ProviderExtrasTab.allCases.map(\.id) == ["Anthropic", "OpenAI", "Google"])
    }

    // MARK: - Temperature

    @Test("temperature range follows the driver when the model publishes no constraint")
    func temperatureRangeByDriver() {
        let box = Box(PsmithCallSettings())
        #expect(form(box, driver: "anthropic").temperatureRange == 0...1)
        #expect(form(box, driver: "google").temperatureRange == 0...2)
        #expect(form(box, driver: "openai-compatible").temperatureRange == 0...2)
        #expect(!form(box).temperatureLocked)
    }

    @Test("a published constraint narrows the range; a lock collapses it")
    func temperatureRangeConstrained() {
        let box = Box(PsmithCallSettings())
        func range(_ r: PsmithRange, driver: String = "anthropic") -> ClosedRange<Double> {
            form(box, driver: driver, constraints: PsmithModelConstraints(temperature: r)).temperatureRange
        }
        #expect(range(PsmithRange(min: 0.2, max: 0.8)) == 0.2...0.8)
        #expect(range(PsmithRange(min: 0.5)) == 0.5...1)
        #expect(range(PsmithRange(min: 0.5), driver: "google") == 0.5...2)
        #expect(range(PsmithRange(max: 1.5), driver: "google") == 0...1.5)
        #expect(range(PsmithRange(lockedAt: 1)) == 1...1)
        // An inverted constraint is ignored instead of trapping on a bad range.
        #expect(range(PsmithRange(min: 2, max: 1)) == 0...1)
        #expect(range(PsmithRange(min: 3), driver: "google") == 0...2)

        let locked = form(box, constraints: PsmithModelConstraints(temperature: PsmithRange(lockedAt: 1)))
        #expect(locked.temperatureLocked)
        #expect(!form(box, constraints: PsmithModelConstraints(temperature: PsmithRange(min: 0))).temperatureLocked)
        #expect(!form(box, constraints: PsmithModelConstraints()).temperatureLocked)
    }

    @Test("the temperature description states the rule in force")
    func temperatureDescription() {
        let box = Box(PsmithCallSettings())
        #expect(form(box, driver: "anthropic").temperatureDescription
            == "Sampling temperature. Anthropic clamps to [0, 1].")
        #expect(form(box, driver: "google").temperatureDescription
            == "Sampling temperature. Range [0, 2]; higher = more creative.")
        #expect(form(box, driver: "openai-compatible").temperatureDescription
            == "Sampling temperature. Range [0, 2]; higher = more creative.")
        #expect(form(box, driver: "other").temperatureDescription == "Sampling temperature.")

        func described(_ r: PsmithRange) -> String {
            form(box, driver: "google", constraints: PsmithModelConstraints(temperature: r)).temperatureDescription
        }
        #expect(described(PsmithRange(lockedAt: 1))
            == "This model locks temperature at 1.00. The slider is disabled.")
        #expect(described(PsmithRange(min: 0.25, max: 1.5)) == "Sampling temperature. This model accepts [0.25, 1.50].")
        #expect(described(PsmithRange(max: 1)) == "Sampling temperature. This model accepts [0, 1.00].")
        #expect(described(PsmithRange(min: 0.5)) == "Sampling temperature. This model accepts [0.50, ∞].")
        // A constraint with nothing in it falls through to the driver's text.
        #expect(described(PsmithRange()) == "Sampling temperature. Range [0, 2]; higher = more creative.")
    }

    // MARK: - Bindings collapse empty sub-messages

    @Test("thinking effort writes through and clearing it removes the thinking block")
    func thinkingEffortBinding() {
        let box = Box(PsmithCallSettings())
        let b = form(box).thinkingEffortBinding
        #expect(b.wrappedValue == nil)
        b.wrappedValue = .high
        #expect(box.value.thinking == PsmithThinkingSettings(effort: .high))
        #expect(form(box).thinkingEffortBinding.wrappedValue == .high)
        b.wrappedValue = nil
        #expect(box.value.thinking == nil)
        #expect(box.value.isEmpty)
    }

    @Test("anthropic cache bindings keep the other field and collapse when both clear")
    func anthropicBindings() {
        let box = Box(PsmithCallSettings())
        let f = form(box)
        #expect(!f.cacheTTLDisabled)
        f.cacheEnabledBinding.wrappedValue = false
        #expect(box.value.anthropic == PsmithAnthropicExtras(cacheEnabled: false))
        #expect(form(box).cacheTTLDisabled)

        f.cacheTTLBinding.wrappedValue = .oneHour
        #expect(box.value.anthropic == PsmithAnthropicExtras(cacheEnabled: false, cacheTTL: .oneHour))
        #expect(f.cacheEnabledBinding.wrappedValue == false)
        #expect(f.cacheTTLBinding.wrappedValue == .oneHour)

        f.cacheEnabledBinding.wrappedValue = nil
        #expect(box.value.anthropic == PsmithAnthropicExtras(cacheTTL: .oneHour))
        #expect(!form(box).cacheTTLDisabled)
        f.cacheEnabledBinding.wrappedValue = true
        #expect(!form(box).cacheTTLDisabled)
        f.cacheEnabledBinding.wrappedValue = nil
        f.cacheTTLBinding.wrappedValue = nil
        #expect(box.value.anthropic == nil)
    }

    @Test("openai bindings write one field and collapse the block when it empties")
    func openaiBindings() {
        let box = Box(PsmithCallSettings())
        let f = form(box, driver: "openai-compatible")
        let seed: Binding<Int32?> = f.openaiBinding(\.seed)
        #expect(seed.wrappedValue == nil)
        seed.wrappedValue = 42
        #expect(box.value.openai == PsmithOpenAIExtras(seed: 42))
        #expect(seed.wrappedValue == 42)

        f.serviceTierBinding.wrappedValue = .priority
        #expect(box.value.openai == PsmithOpenAIExtras(seed: 42, serviceTier: .priority))
        #expect(f.serviceTierBinding.wrappedValue == .priority)

        f.serviceTierBinding.wrappedValue = nil
        #expect(box.value.openai == PsmithOpenAIExtras(seed: 42))
        seed.wrappedValue = nil
        #expect(box.value.openai == nil)

        f.serviceTierBinding.wrappedValue = .auto
        f.serviceTierBinding.wrappedValue = nil
        #expect(box.value.openai == nil)
    }

    @Test("response format kind: each choice, and switching to schema keeps an existing schema")
    func responseFormatKind() {
        let box = Box(PsmithCallSettings())
        let f = form(box, driver: "openai-compatible")
        let kind = f.responseFormatKindBinding
        #expect(kind.wrappedValue == .inherit)

        kind.wrappedValue = .text
        #expect(box.value.openai?.responseFormat == .text)
        #expect(kind.wrappedValue == .text)
        kind.wrappedValue = .jsonObject
        #expect(box.value.openai?.responseFormat == .jsonObject)
        #expect(kind.wrappedValue == .jsonObject)

        kind.wrappedValue = .jsonSchema
        #expect(box.value.openai?.responseFormat
            == .jsonSchema(name: "", description: nil, schema: Data(), strict: nil))
        #expect(kind.wrappedValue == .jsonSchema)

        let filled = PsmithResponseFormat.jsonSchema(
            name: "answer", description: "d", schema: Data("{}".utf8), strict: true)
        f.updateOpenAIResponseFormat(filled)
        #expect(box.value.openai?.responseFormat == filled)
        kind.wrappedValue = .jsonSchema
        #expect(box.value.openai?.responseFormat == filled)

        kind.wrappedValue = .inherit
        #expect(box.value.openai == nil)
    }

    @Test("logit bias: JSON in, token map out, and back as sorted pretty JSON")
    func logitBias() {
        let box = Box(PsmithCallSettings())
        let f = form(box, driver: "openai-compatible")
        #expect(f.logitBiasJSONString == "")

        #expect(f.parseLogitBiasJSON(#" {"50256": -100, "11": 2.5, "7": 3} "#) == [50256: -100, 11: 2.5, 7: 3])
        // Keys that aren't token ids and values that aren't numbers are dropped.
        #expect(f.parseLogitBiasJSON(#"{"abc": 1, "12": "high", "13": 1}"#) == [13: 1])
        #expect(f.parseLogitBiasJSON("") == [:])
        #expect(f.parseLogitBiasJSON("   ") == [:])
        #expect(f.parseLogitBiasJSON("not json") == [:])
        #expect(f.parseLogitBiasJSON("[1,2]") == [:])

        box.value.openai = PsmithOpenAIExtras(logitBias: [50256: -100, 11: 2.5])
        let text = form(box).logitBiasJSONString
        #expect(text == "{\n  \"11\" : 2.5,\n  \"50256\" : -100\n}")
        #expect(f.parseLogitBiasJSON(text) == [50256: -100, 11: 2.5])
    }

    @Test("top-level optional bool binding reads and writes the setting")
    func optBoolBinding() {
        let box = Box(PsmithCallSettings())
        let b = form(box).optBoolBinding(\.explicitCache)
        #expect(b.wrappedValue == nil)
        b.wrappedValue = true
        #expect(box.value.explicitCache == true)
        b.wrappedValue = nil
        #expect(box.value.explicitCache == nil)
    }

    @Test("google bindings: scalar, string (blank clears) and safety, collapsing as they empty")
    func googleBindings() {
        let box = Box(PsmithCallSettings())
        let f = form(box, driver: "google")

        let count: Binding<Int32?> = f.googleBinding(\.candidateCount)
        #expect(count.wrappedValue == nil)
        count.wrappedValue = 2
        #expect(box.value.google == PsmithGoogleExtras(candidateCount: 2))

        let mime = f.googleStringBinding(\.responseMimeType)
        #expect(mime.wrappedValue == "")
        mime.wrappedValue = "application/json"
        #expect(box.value.google?.responseMimeType == "application/json")
        #expect(mime.wrappedValue == "application/json")
        mime.wrappedValue = ""
        #expect(box.value.google == PsmithGoogleExtras(candidateCount: 2))

        let harassment = f.googleSafetyBinding(\.harassment)
        #expect(harassment.wrappedValue == nil)
        harassment.wrappedValue = .blockOnlyHigh
        #expect(box.value.google?.safetySettings == PsmithSafetySettings(harassment: .blockOnlyHigh))
        #expect(harassment.wrappedValue == .blockOnlyHigh)
        f.googleSafetyBinding(\.hateSpeech).wrappedValue = .blockNone
        harassment.wrappedValue = nil
        #expect(box.value.google?.safetySettings == PsmithSafetySettings(hateSpeech: .blockNone))
        f.googleSafetyBinding(\.hateSpeech).wrappedValue = nil
        #expect(box.value.google == PsmithGoogleExtras(candidateCount: 2))

        f.updateGoogle(\.candidateCount, nil)
        #expect(box.value.google == nil)
        #expect(box.value.isEmpty)
    }

    // MARK: - Labels

    @Test("labels for the pickers and the inherit previews")
    func labels() {
        let f = form(Box(PsmithCallSettings()))
        #expect(f.cacheTTLShort(.fiveMinutes) == "5 min")
        #expect(f.cacheTTLShort(.oneHour) == "1 hour")
        #expect(f.serviceTierLabel(.auto) == "Auto")
        #expect(f.serviceTierLabel(.standard) == "Standard")
        #expect(f.serviceTierLabel(.priority) == "Priority")
        #expect(f.responseFormatLabel(.text) == "Text")
        #expect(f.responseFormatLabel(.jsonObject) == "JSON object")
        #expect(f.responseFormatLabel(.jsonSchema(name: "n", description: nil, schema: Data(), strict: nil)) == "JSON schema")
        #expect(f.harmLabel(.blockNone) == "None")
        #expect(f.harmLabel(.blockLowAndAbove) == "Low+")
        #expect(f.harmLabel(.blockMediumAndAbove) == "Med+")
        #expect(f.harmLabel(.blockOnlyHigh) == "High")

        #expect(f.inheritPickerLabel(PsmithHarmThreshold?.none, f.harmLabel) == "Inherit")
        #expect(f.inheritPickerLabel(PsmithHarmThreshold.blockOnlyHigh, f.harmLabel) == "Inherit (High)")
        #expect(f.inheritPickerLabel(PsmithThinkingEffort.xhigh) { $0.label } == "Inherit (Extra high)")

        #expect(f.boolToggleLabel(value: true, inherited: false) == "Enabled")
        #expect(f.boolToggleLabel(value: false, inherited: true) == "Disabled")
        #expect(f.boolToggleLabel(value: nil, inherited: true) == "Enabled (Inherited)")
        #expect(f.boolToggleLabel(value: nil, inherited: false) == "Disabled (Inherited)")
        #expect(f.boolToggleLabel(value: nil, inherited: nil) == "Inherit")

        #expect(f.inheritedListSummary(nil) == "(none)")
        #expect(f.inheritedListSummary([]) == "(none)")
        #expect(f.inheritedListSummary(["a", "b"]) == "(2)")
    }

    @Test("the JSON editor's validity check")
    func jsonValidity() {
        #expect(JSONTextEditor.isValidJSON(#"{"a": 1}"#))
        #expect(JSONTextEditor.isValidJSON("  [1, 2]\n"))
        #expect(!JSONTextEditor.isValidJSON(""))
        #expect(!JSONTextEditor.isValidJSON("   "))
        #expect(!JSONTextEditor.isValidJSON("{a: 1}"))
        #expect(!JSONTextEditor.isValidJSON(#"{"a": "#))
    }
}
