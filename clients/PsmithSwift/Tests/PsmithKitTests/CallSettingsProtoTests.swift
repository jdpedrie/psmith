import Foundation
import Testing
@testable import PsmithKit

/// Pure tests for the CallSettings proto mapping. The server stores
/// what `proto` writes and the settings form shows what `init(from:)`
/// reads, so a field dropped in either direction silently changes a
/// user's settings on the next save.
@Suite("CallSettings proto mapping")
struct CallSettingsProtoTests {

    static func full() -> PsmithCallSettings {
        PsmithCallSettings(
            temperature: 0.7,
            topP: 0.9,
            maxOutputTokens: 2048,
            stopSequences: ["END", "STOP"],
            topK: 40,
            thinking: PsmithThinkingSettings(effort: .high),
            anthropic: PsmithAnthropicExtras(cacheEnabled: false, cacheTTL: .oneHour),
            openai: PsmithOpenAIExtras(
                seed: 7,
                frequencyPenalty: 0.25,
                presencePenalty: -0.5,
                topLogprobs: 3,
                parallelToolCalls: false,
                serviceTier: .priority,
                responseFormat: .jsonSchema(
                    name: "answer", description: "the answer",
                    schema: Data(#"{"type":"object"}"#.utf8), strict: true),
                logitBias: [50256: -100, 11: 2.5]
            ),
            google: PsmithGoogleExtras(
                safetySettings: PsmithSafetySettings(
                    harassment: .blockNone,
                    hateSpeech: .blockLowAndAbove,
                    sexuallyExplicit: .blockMediumAndAbove,
                    dangerousContent: .blockOnlyHigh
                ),
                responseMimeType: "application/json",
                responseSchema: Data(#"{"type":"string"}"#.utf8),
                candidateCount: 2
            ),
            explicitCache: true
        )
    }

    @Test("every field survives a round trip through the proto")
    func fullRoundTrip() {
        let original = Self.full()
        let p = original.proto
        #expect(p.temperature == 0.7)
        #expect(p.topP == 0.9)
        #expect(p.maxOutputTokens == 2048)
        #expect(p.stopSequences == ["END", "STOP"])
        #expect(p.topK == 40)
        #expect(p.explicitCache == true)
        #expect(p.thinking.effort == .high)
        #expect(p.anthropic.cacheEnabled == false)
        #expect(p.anthropic.cacheTtl == .cacheTtl1H)
        #expect(p.openai.seed == 7)
        #expect(p.openai.serviceTier == .priority)
        #expect(p.openai.responseFormat.jsonSchema.name == "answer")
        #expect(p.openai.responseFormat.jsonSchema.strict == true)
        #expect(p.openai.logitBias == [50256: -100, 11: 2.5])
        #expect(p.google.safetySettings.dangerousContent == .blockOnlyHigh)
        #expect(p.google.candidateCount == 2)

        #expect(PsmithCallSettings(from: p) == original)
        #expect(!original.isEmpty)
    }

    @Test("an empty value writes no presence flags and reads back empty")
    func emptyRoundTrip() {
        let empty = PsmithCallSettings()
        #expect(empty.isEmpty)
        let p = empty.proto
        #expect(!p.hasTemperature)
        #expect(!p.hasTopP)
        #expect(!p.hasMaxOutputTokens)
        #expect(!p.hasTopK)
        #expect(!p.hasExplicitCache)
        #expect(!p.hasThinking)
        #expect(!p.hasAnthropic)
        #expect(!p.hasOpenai)
        #expect(!p.hasGoogle)
        #expect(p.stopSequences.isEmpty)
        #expect(PsmithCallSettings(from: p) == empty)
    }

    @Test("empty sub-messages are left off the wire")
    func emptySubMessagesOmitted() {
        let s = PsmithCallSettings(
            thinking: PsmithThinkingSettings(),
            anthropic: PsmithAnthropicExtras(),
            openai: PsmithOpenAIExtras(),
            google: PsmithGoogleExtras(safetySettings: PsmithSafetySettings())
        )
        #expect(s.isEmpty)
        let p = s.proto
        #expect(!p.hasThinking)
        #expect(!p.hasAnthropic)
        #expect(!p.hasOpenai)
        #expect(!p.hasGoogle)
    }

    @Test("isEmpty is false for each field set alone", arguments: [
        PsmithCallSettings(temperature: 0),
        PsmithCallSettings(topP: 0),
        PsmithCallSettings(maxOutputTokens: 0),
        PsmithCallSettings(stopSequences: [""]),
        PsmithCallSettings(topK: 0),
        PsmithCallSettings(thinking: PsmithThinkingSettings(effort: .off)),
        PsmithCallSettings(anthropic: PsmithAnthropicExtras(cacheEnabled: true)),
        PsmithCallSettings(anthropic: PsmithAnthropicExtras(cacheTTL: .fiveMinutes)),
        PsmithCallSettings(openai: PsmithOpenAIExtras(seed: 0)),
        PsmithCallSettings(openai: PsmithOpenAIExtras(frequencyPenalty: 0)),
        PsmithCallSettings(openai: PsmithOpenAIExtras(presencePenalty: 0)),
        PsmithCallSettings(openai: PsmithOpenAIExtras(topLogprobs: 0)),
        PsmithCallSettings(openai: PsmithOpenAIExtras(parallelToolCalls: false)),
        PsmithCallSettings(openai: PsmithOpenAIExtras(serviceTier: .auto)),
        PsmithCallSettings(openai: PsmithOpenAIExtras(responseFormat: .text)),
        PsmithCallSettings(openai: PsmithOpenAIExtras(logitBias: [1: 0])),
        PsmithCallSettings(google: PsmithGoogleExtras(safetySettings: PsmithSafetySettings(harassment: .blockNone))),
        PsmithCallSettings(google: PsmithGoogleExtras(safetySettings: PsmithSafetySettings(hateSpeech: .blockNone))),
        PsmithCallSettings(google: PsmithGoogleExtras(safetySettings: PsmithSafetySettings(sexuallyExplicit: .blockNone))),
        PsmithCallSettings(google: PsmithGoogleExtras(safetySettings: PsmithSafetySettings(dangerousContent: .blockNone))),
        PsmithCallSettings(google: PsmithGoogleExtras(responseMimeType: "")),
        PsmithCallSettings(google: PsmithGoogleExtras(responseSchema: Data())),
        PsmithCallSettings(google: PsmithGoogleExtras(candidateCount: 0)),
        PsmithCallSettings(explicitCache: false),
    ])
    func singleFieldNotEmpty(_ s: PsmithCallSettings) {
        #expect(!s.isEmpty)
        // A zero or false value is still a set value: it must come back
        // set, not collapse into "inherit".
        #expect(PsmithCallSettings(from: s.proto) == s)
    }

    @Test("thinking effort maps both ways and has a label", arguments: PsmithThinkingEffort.allCases)
    func thinkingEffort(_ effort: PsmithThinkingEffort) {
        #expect(PsmithThinkingEffort(from: effort.proto) == effort)
        let expected: [PsmithThinkingEffort: String] = [
            .off: "Off", .low: "Low", .medium: "Medium", .high: "High", .xhigh: "Extra high",
        ]
        #expect(effort.label == expected[effort])
    }

    @Test("unspecified and unrecognized enum values read as unset")
    func unknownEnumsAreNil() {
        #expect(PsmithThinkingEffort(from: .unspecified) == nil)
        #expect(PsmithThinkingEffort(from: .UNRECOGNIZED(99)) == nil)
        #expect(PsmithCacheTTL(from: .unspecified) == nil)
        #expect(PsmithCacheTTL(from: .UNRECOGNIZED(99)) == nil)
        #expect(PsmithServiceTier(from: .unspecified) == nil)
        #expect(PsmithServiceTier(from: .UNRECOGNIZED(99)) == nil)
        #expect(PsmithHarmThreshold(from: .unspecified) == nil)
        #expect(PsmithHarmThreshold(from: .UNRECOGNIZED(99)) == nil)
        #expect(PsmithResponseFormat(from: Psmith_V1_ResponseFormat()) == nil)

        var t = Psmith_V1_ThinkingSettings()
        t.effort = .unspecified
        #expect(PsmithThinkingSettings(from: t).isEmpty)
    }

    @Test("cache TTL, service tier and harm threshold map both ways")
    func smallEnums() {
        for ttl in [PsmithCacheTTL.fiveMinutes, .oneHour] {
            #expect(PsmithCacheTTL(from: ttl.proto) == ttl)
        }
        #expect(PsmithCacheTTL.fiveMinutes.proto == .cacheTtl5M)
        for tier in [PsmithServiceTier.auto, .standard, .priority] {
            #expect(PsmithServiceTier(from: tier.proto) == tier)
        }
        #expect(PsmithServiceTier.standard.proto == .standard)
        for h in [PsmithHarmThreshold.blockNone, .blockLowAndAbove, .blockMediumAndAbove, .blockOnlyHigh] {
            #expect(PsmithHarmThreshold(from: h.proto) == h)
        }
        #expect(PsmithHarmThreshold.blockMediumAndAbove.proto == .blockMediumAndAbove)
    }

    @Test("response format: flags and schema with optional parts absent")
    func responseFormats() {
        #expect(PsmithResponseFormat.text.proto.text == true)
        #expect(PsmithResponseFormat(from: PsmithResponseFormat.text.proto) == .text)
        #expect(PsmithResponseFormat.jsonObject.proto.jsonObject == true)
        #expect(PsmithResponseFormat(from: PsmithResponseFormat.jsonObject.proto) == .jsonObject)

        let bare = PsmithResponseFormat.jsonSchema(
            name: "n", description: nil, schema: Data("{}".utf8), strict: nil)
        let p = bare.proto
        #expect(!p.jsonSchema.hasDescription_p)
        #expect(!p.jsonSchema.hasStrict)
        #expect(PsmithResponseFormat(from: p) == bare)
    }
}
