import Foundation
import SwiftUI
import Testing
@testable import PsmithKit
@testable import PsmithUI

/// Logic that lives beside the composite views: grouping, labels,
/// summaries and parsers. Each view value here is built and asked, never
/// rendered.
@Suite("Composite view logic")
@MainActor
struct CompositeLogicTests {

    // MARK: - ModelPickerList

    func picker(
        _ models: [PsmithUserModel], labels: [String: String] = [:], types: [String: String] = [:],
        presets: [String: String] = [:], required: PsmithModelCapabilities? = nil
    ) -> ModelPickerList {
        ModelPickerList(
            models: models, providerLabels: labels, providerTypes: types, providerPresetIDs: presets,
            selectedProviderID: nil, selectedModelID: nil, requiredCapabilities: required, onSelect: { _, _ in })
    }

    @Test("models group by provider, providers sort by label, models by display name")
    func pickerGrouping() {
        let list = picker(
            [
                testModel("p-z", "z2", name: "Zed Two"),
                testModel("p-a", "b", name: "Beta"),
                testModel("p-z", "z1", name: "Alpha Zed"),
                testModel("p-a", "a", name: "Alpha"),
                testModel("p-unlabelled", "u", name: "U"),
            ],
            labels: ["p-z": "Anthropic", "p-a": "OpenRouter"],
            types: ["p-z": "anthropic", "p-a": "openai-compatible", "p-unlabelled": "mystery"],
            presets: ["p-a": "openrouter"]
        )
        let groups = list.grouped
        // "Anthropic" < "OpenRouter" < "p-unlabelled" (falls back to its id).
        #expect(groups.map(\.providerID) == ["p-z", "p-a", "p-unlabelled"])
        #expect(groups.map(\.label) == ["Anthropic", "OpenRouter", "p-unlabelled"])
        #expect(groups.map { $0.models.map(\.displayName) } == [["Alpha Zed", "Zed Two"], ["Alpha", "Beta"], ["U"]])
        #expect(groups.map(\.logoSlug) == ["anthropic", "openrouter", nil])
        #expect(picker([]).grouped.isEmpty)
    }

    @Test("a model lacking a required capability reports which; no requirement means none missing")
    func pickerMissingCapabilities() {
        let weak = testModel("p", "weak", capabilities: caps(streaming: true))
        let strong = testModel("p", "strong", capabilities: caps(streaming: true, toolUse: true, vision: true))
        let unknown = testModel("p", "unknown")
        let needs = picker([], required: caps(toolUse: true, vision: true))
        #expect(needs.missingCapabilities(for: weak) == ["tool_use", "vision"])
        #expect(needs.missingCapabilities(for: strong).isEmpty)
        #expect(needs.missingCapabilities(for: unknown) == ["tool_use", "vision"])
        #expect(picker([], required: nil).missingCapabilities(for: weak).isEmpty)
        #expect(picker([], required: .empty).missingCapabilities(for: unknown).isEmpty)
    }

    /// Every preset id `server/providers/openai/presets.go` registers.
    static let serverPresetIDs = ["openai", "chatgpt", "xai", "deepseek", "groq", "openrouter", "mistral",
                                  "together", "cerebras", "qwen", "ollama", "perplexity"]

    @Test("provider logo slug: every driver type and preset resolves to a bundled mark")
    func logoSlug() {
        #expect(ProviderLogo.slug(type: "anthropic", presetID: "ignored") == "anthropic")
        #expect(ProviderLogo.slug(type: "claude-code-subprocess", presetID: nil) == "anthropic")
        #expect(ProviderLogo.slug(type: "google", presetID: nil) == "google")
        #expect(ProviderLogo.slug(type: "codex-app-server", presetID: "x") == "openai")
        #expect(ProviderLogo.slug(type: "openai-compatible", presetID: "groq") == "groq")
        #expect(ProviderLogo.slug(type: "openai-compatible", presetID: "chatgpt") == "openai")
        #expect(ProviderLogo.slug(type: "openai-compatible", presetID: "qwen") == "qwen-color")
        #expect(ProviderLogo.slug(type: "openai-compatible", presetID: nil) == nil)
        #expect(ProviderLogo.slug(type: "something-new", presetID: "groq") == nil)
        #expect(ProviderLogo.slug(type: nil, presetID: "x") == nil)

        for type in ["anthropic", "claude-code-subprocess", "google", "codex-app-server"] {
            #expect(ProviderLogo.hasMark(ProviderLogo.slug(type: type, presetID: nil)), "\(type)")
        }
        for preset in Self.serverPresetIDs {
            #expect(ProviderLogo.hasMark(ProviderLogo.slug(type: "openai-compatible", presetID: preset)), "\(preset)")
        }
    }

    @Test("a configured provider's mark: preset, then endpoint, then catalog id; none for a custom endpoint")
    func logoSlugForProvider() {
        func provider(_ type: String, preset: String? = nil, catalog: String? = nil, base: String? = nil) -> PsmithUserModelProvider {
            PsmithUserModelProvider(id: "p", type: type, label: "P", createdAt: .distantPast, updatedAt: .distantPast,
                                    baseURL: base, presetID: preset, catalogProviderID: catalog)
        }
        #expect(ProviderLogo.slug(for: provider("anthropic")) == "anthropic")
        #expect(ProviderLogo.slug(for: provider("openai-compatible", preset: "qwen")) == "qwen-color")
        #expect(ProviderLogo.slug(for: provider("openai-compatible", base: "https://api.openai.com/v1")) == "openai")
        #expect(ProviderLogo.slug(for: provider("openai-compatible", catalog: "groq", base: "https://proxy.example.com")) == "groq")
        #expect(ProviderLogo.slug(for: provider("openai-compatible", base: "https://llm.example.com/v1")) == nil)
        #expect(ProviderLogo.slug(for: provider("openai-compatible")) == nil)
    }

    @Test("marks exist, and a missing or empty slug has none")
    func hasMark() {
        #expect(ProviderLogo.hasMark("anthropic"))
        #expect(!ProviderLogo.hasMark("no-such-provider-logo"))
        #expect(!ProviderLogo.hasMark(nil))
        #expect(!ProviderLogo.hasMark(""))
    }

    #if canImport(AppKit)
    @Test("menu images are 16pt squares, cached, and nil for an unknown slug")
    func menuImage() throws {
        let img = try #require(ProviderLogo.menuNSImage("anthropic"))
        #expect(img.size == NSSize(width: 16, height: 16))
        #expect(img.isTemplate)
        #expect(ProviderLogo.menuNSImage("anthropic") === img)
        #expect(ProviderLogo.menuNSImage("no-such-provider-logo") == nil)
        #expect(ProviderLogo.menuNSImage(nil) == nil)
        #expect(ProviderLogo.menuImage("anthropic") != nil)
        #expect(ProviderLogo.menuImage(nil) == nil)
    }
    #endif

    // MARK: - ModelMetaStrip

    func strip(context: Int32? = nil, pricing: PsmithModelPricing? = nil) -> ModelMetaStrip {
        ModelMetaStrip(snapshot: testModel("p", "m", contextWindow: context, pricing: pricing).metaSnapshot(providerLabel: "P"))
    }

    @Test("context window label rounds down to K and M")
    func contextLabel() {
        let s = strip()
        #expect(s.ctxLabel(999) == "999")
        #expect(s.ctxLabel(1_000) == "1K")
        #expect(s.ctxLabel(128_000) == "128K")
        #expect(s.ctxLabel(200_500) == "200K")
        #expect(s.ctxLabel(1_000_000) == "1M")
        #expect(s.ctxLabel(2_500_000) == "2M")
    }

    @Test("price formatting widens precision as the price shrinks")
    func priceFormat() {
        let s = strip()
        #expect(s.formatPrice(150) == "$150")
        #expect(s.formatPrice(100) == "$100")
        #expect(s.formatPrice(15) == "$15.00")
        #expect(s.formatPrice(1) == "$1.00")
        #expect(s.formatPrice(0.25) == "$0.250")
        #expect(s.formatPrice(0.075) == "$0.075")
    }

    @Test("pricing tooltip lists only the rates that are set and positive")
    func pricingTooltip() {
        #expect(strip().pricingTooltip == "")
        let full = PsmithModelPricing(
            inputPerMillion: 3, outputPerMillion: 15, cacheReadPerMillion: 0.3, cacheWritePerMillion: 3.75)
        #expect(strip(pricing: full).pricingTooltip == """
            Input: $3.00/M tokens
            Output: $15.00/M tokens
            Cache read: $0.300/M tokens
            Cache write: $3.75/M tokens
            """)
        let partial = PsmithModelPricing(
            inputPerMillion: 0, outputPerMillion: 120, cacheReadPerMillion: nil, cacheWritePerMillion: 0)
        #expect(strip(pricing: partial).pricingTooltip == "Output: $120/M tokens")
    }

    @Test("cost bucket follows output price", arguments: [
        (nil, nil), (0.0, nil), (0.6, "$"), (2.99, "$"), (3.0, "$$"), (14.99, "$$"),
        (15.0, "$$$"), (49.0, "$$$"), (50.0, "$$$$"), (600.0, "$$$$"),
    ] as [(Double?, String?)])
    func costBuckets(output: Double?, bucket: String?) {
        let pricing = PsmithModelPricing(
            inputPerMillion: 1, outputPerMillion: output, cacheReadPerMillion: nil, cacheWritePerMillion: nil)
        #expect(costBucket(pricing) == bucket)
    }

    @Test("no pricing at all has no bucket; snapshots carry what each source knows")
    func snapshots() {
        #expect(costBucket(nil) == nil)
        let pricing = PsmithModelPricing(
            inputPerMillion: 1, outputPerMillion: 2, cacheReadPerMillion: nil, cacheWritePerMillion: nil)
        let user = PsmithUserModel(
            providerID: "p", modelID: "m", displayName: "Model", contextWindow: 1000, maxOutputTokens: 200,
            pricing: pricing, knowledgeCutoff: "2025-01", modalities: ["text", "image"],
            capabilities: caps(vision: true), favorite: false
        ).metaSnapshot(providerLabel: "Prov")
        #expect(user.displayName == "Model" && user.modelID == "m" && user.providerLabel == "Prov")
        #expect(user.contextWindow == 1000 && user.maxOutputTokens == 200)
        #expect(user.knowledgeCutoff == "2025-01" && user.modalities == ["text", "image"])
        #expect(user.pricing == pricing && user.capabilities == caps(vision: true))

        let discovered = PsmithDiscoveredModel(
            modelID: "d", displayName: "Disc", contextWindow: 8000, pricing: pricing, capabilities: caps(thinking: true)
        ).metaSnapshot(providerLabel: nil)
        #expect(discovered.displayName == "Disc" && discovered.providerLabel == nil)
        #expect(discovered.contextWindow == 8000 && discovered.maxOutputTokens == nil)
        #expect(discovered.knowledgeCutoff == nil && discovered.modalities.isEmpty)
        #expect(discovered.capabilities == caps(thinking: true))
    }

    // MARK: - Tool call disclosure

    @Test("settled tool label: used or failed, with seconds to one decimal")
    func toolDoneLabel() {
        #expect(doneLabel(name: "search", durationSec: 1.234, hasError: false) == "Used search (1.2s)")
        #expect(doneLabel(name: "search", durationSec: 0, hasError: true) == "search failed (0.0s)")
        #expect(formatSeconds(-3) == "0.0s")
        #expect(formatSeconds(61.25) == "61.2s")
    }

    @Test("tool JSON prints sorted and indented; anything else shows as it is")
    func toolPrettyJSON() {
        #expect(prettyJSON(Data()) == "(empty)")
        #expect(prettyJSON(Data(#"{"b":1,"a":[true]}"#.utf8)) == "{\n  \"a\" : [\n    true\n  ],\n  \"b\" : 1\n}")
        #expect(prettyJSON(Data("plain words".utf8)) == "plain words")
        #expect(prettyJSON(Data([0xFF, 0xFE, 0xFD])) == "(unreadable: 3 bytes)")
    }

    @Test("a live tool call shows placeholders until input and output arrive")
    func liveToolText() {
        let start = Date(timeIntervalSince1970: 100)
        var call = LiveToolCall(id: "c", name: "search", startedAt: start)
        #expect(ToolCallLivePill(call: call).liveInputText == "(streaming…)")
        #expect(ToolCallLivePill(call: call).liveOutputText == "(streaming…)")

        call.input = #"{"q":"swift"}"#
        #expect(ToolCallLivePill(call: call).liveInputText == "{\n  \"q\" : \"swift\"\n}")
        call.input = #"{"q":"sw"#
        #expect(ToolCallLivePill(call: call).liveInputText == #"{"q":"sw"#)

        call.argsCompletedAt = start.addingTimeInterval(1)
        call.resultArrivedAt = start.addingTimeInterval(2)
        #expect(ToolCallLivePill(call: call).liveOutputText == "(empty)")
        call.output = Data(#"{"hits":2}"#.utf8)
        #expect(ToolCallLivePill(call: call).liveOutputText == "{\n  \"hits\" : 2\n}")
    }

    // MARK: - Thinking disclosure

    @Test("settled thinking label and expandability")
    func thinkingLabels() {
        let empty = ThinkingDisclosure(phase: .settled(durationSec: nil), renderedText: "", isExpanded: .constant(false))
        #expect(!empty.isExpandable)
        #expect(empty.settledLabel(nil) == "Thought")
        #expect(empty.settledLabel(0) == "Thought")
        #expect(empty.settledLabel(-2) == "Thought")
        #expect(empty.settledLabel(12.34) == "Thought for 12.3s")
        #expect(empty.formatSeconds(-1) == "0.0s")
        let full = ThinkingDisclosure(phase: .settled(durationSec: 1), renderedText: "because", isExpanded: .constant(true))
        #expect(full.isExpandable)
        #expect(ThinkingDisclosure.Phase.settled(durationSec: 1) != .settled(durationSec: nil))
    }

    // MARK: - Compression summary card

    func card(_ message: PsmithMessage, configure: (ConversationViewModel) -> Void = { _ in }) -> CompressionSummaryCard {
        let client = PsmithClient(
            host: URL(string: "http://127.0.0.1:1")!, tokenStore: InMemoryTokenStore(), authState: AuthState())
        let conv = PsmithConversation(
            id: "conv", profileID: "p", title: nil, activeContextID: "ctx", ownerUserID: "u",
            createdAt: Date(), updatedAt: Date())
        let vm = ConversationViewModel(
            conversation: conv, client: client,
            hub: StreamHub(subscriber: client.streams, defaults: UserDefaults(suiteName: UUID().uuidString)!),
            onTerminal: {})
        configure(vm)
        return CompressionSummaryCard(message: message, model: vm)
    }

    func summary(
        usage: PsmithMessageUsage? = nil, providerID: String? = nil, modelID: String? = nil,
        editedAt: Date? = nil, errorText: String? = nil
    ) -> PsmithMessage {
        PsmithMessage(
            id: "msg-1", contextID: "ctx", role: .compressionSummary, content: "summary",
            providerID: providerID, modelID: modelID, usage: usage, editedAt: editedAt, errorText: errorText)
    }

    @Test("usage line: tokens with cached and written counts, then cost; nil with nothing to show")
    func compressionUsageLine() {
        #expect(card(summary()).usageSummaryLine == nil)
        #expect(card(summary(usage: PsmithMessageUsage())).usageSummaryLine == nil)

        let full = PsmithMessageUsage(
            inputTokens: 12_000, outputTokens: 800, cacheReadTokens: 9_000, cacheWriteTokens: 500, totalCostUsd: 0.01234)
        let n = { (v: Int32) in v.formatted() }
        #expect(card(summary(usage: full)).usageSummaryLine
            == "in: \(n(12_000)) (\(n(9_000)) cached) · cw: \(n(500)) · out: \(n(800)) · $0.0123")

        let plain = PsmithMessageUsage(inputTokens: 10, outputTokens: 5, cacheReadTokens: 0, cacheWriteTokens: 0)
        #expect(card(summary(usage: plain)).usageSummaryLine == "in: 10 · out: 5")
        #expect(card(summary(usage: PsmithMessageUsage(totalCostUsd: 2))).usageSummaryLine == "$2.0000")
    }

    @Test("model label falls back from provider+display name to the raw model id")
    func compressionModelLabel() {
        let models = [testModel("prov", "m-1", name: "Model One"), testModel("other", "m-2", name: "Model Two")]
        func label(providerID: String?, modelID: String?, labels: [String: String] = ["prov": "Provider"]) -> String? {
            card(summary(providerID: providerID, modelID: modelID)) {
                $0.providerLabels = labels
                $0.availableModels = models
            }.compressionModelLabel
        }
        #expect(label(providerID: "prov", modelID: "m-1") == "Provider Model One")
        #expect(label(providerID: "prov", modelID: "unlisted") == "Provider unlisted")
        #expect(label(providerID: "other", modelID: "m-2") == "Model Two")
        #expect(label(providerID: nil, modelID: "m-2") == "Model Two")
        // The model exists under a different provider than the message names.
        #expect(label(providerID: "prov", modelID: "m-2") == "Provider m-2")
        #expect(label(providerID: "ghost", modelID: "ghost-model") == "ghost-model")
        #expect(label(providerID: "prov", modelID: nil) == nil)
        #expect(label(providerID: "prov", modelID: "") == nil)
    }

    @Test("markdown cache key changes when the summary is edited; errored follows errorText")
    func compressionCacheKeyAndError() {
        #expect(card(summary()).markdownCacheKey == "msg-1:0.0")
        #expect(card(summary(editedAt: Date(timeIntervalSince1970: 1234.5))).markdownCacheKey == "msg-1:1234.5")
        #expect(!card(summary()).isErrored)
        #expect(card(summary(errorText: "boom")).isErrored)
        #expect(CompressionSummaryCard.summaryPreviewLimit == 1_500)
    }

    // MARK: - Elicit sheet

    static let schema = Data("""
        {"type":"object",
         "properties":{
           "api_key":{"type":"string","format":"password","description":"Your key"},
           "region":{"type":"string"},
           "retries":{"type":"integer"},
           "ratio":{"type":"number"},
           "remember_me":{"type":"boolean"},
           "odd":{"type":"array"},
           "untyped":{}
         },
         "required":["api_key","retries","remember_me","not_a_property"]}
        """.utf8)

    @Test("schema parses to sorted fields with kinds, labels and placeholders")
    func elicitSchema() {
        let schema = ElicitSheet.parseSchema(Self.schema)
        #expect(schema.fields.map(\.name) == ["api_key", "odd", "ratio", "region", "remember_me", "retries", "untyped"])
        #expect(schema.fields.map(\.kind) == [.password, .string, .integer, .string, .boolean, .integer, .string])
        #expect(schema.fields.map(\.displayLabel)
            == ["Api Key", "Odd", "Ratio", "Region", "Remember Me", "Retries", "Untyped"])
        #expect(schema.fields[0].description == "Your key")
        #expect(schema.fields[0].placeholder == "Your key")
        #expect(schema.fields[3].description == nil && schema.fields[3].placeholder == "")
        #expect(schema.required == ["api_key", "retries", "remember_me", "not_a_property"])

        let empty = ElicitSheet.parseSchema(Data("not json".utf8))
        #expect(empty.fields.isEmpty && empty.required.isEmpty)
        let bare = ElicitSheet.parseSchema(Data("{}".utf8))
        #expect(bare.fields.isEmpty && bare.required.isEmpty)
    }

    @Test("required text and number fields must be non-blank; booleans and unknown names don't block")
    func elicitRequired() {
        let schema = ElicitSheet.parseSchema(Self.schema)
        #expect(!ElicitSheet.requiredsFilled(schema: schema, fields: [:]))
        #expect(!ElicitSheet.requiredsFilled(schema: schema, fields: ["api_key": "k"]))
        #expect(!ElicitSheet.requiredsFilled(schema: schema, fields: ["api_key": "   ", "retries": "3"]))
        #expect(ElicitSheet.requiredsFilled(schema: schema, fields: ["api_key": "k", "retries": "3"]))
        #expect(ElicitSheet.requiredsFilled(schema: ElicitSheet.parseSchema(Data("{}".utf8)), fields: [:]))
    }

    @Test("accept content types every field: strings as typed, integers parsed (0 when not), booleans default false")
    func elicitAcceptContent() throws {
        let schema = ElicitSheet.parseSchema(Self.schema)
        let data = try #require(ElicitSheet.acceptContent(
            schema: schema,
            fields: ["api_key": "sk-1", "retries": "3", "ratio": "x", "region": "eu"],
            bools: ["remember_me": true]))
        #expect(String(decoding: data, as: UTF8.self)
            == #"{"api_key":"sk-1","odd":"","ratio":0,"region":"eu","remember_me":true,"retries":3,"untyped":""}"#)

        let blank = try #require(ElicitSheet.acceptContent(schema: schema, fields: [:], bools: [:]))
        let obj = try #require(try JSONSerialization.jsonObject(with: blank) as? [String: Any])
        #expect(obj["api_key"] as? String == "")
        #expect(obj["retries"] as? Int == 0)
        #expect(obj["remember_me"] as? Bool == false)
    }

    // MARK: - Rows

    @Test("context row title, and dates without the time of day")
    func contextRow() {
        let when = Date(timeIntervalSince1970: 1_767_323_045)
        func row(_ title: String?) -> ContextRow {
            ContextRow(
                context: PsmithContext(id: "c", conversationID: "v", createdAt: when, title: title),
                number: 1, parentLabel: nil, isActive: false, onActivate: {})
        }
        #expect(row("Planning").title == "Planning")
        #expect(row("").title == "Untitled")
        #expect(row(nil).title == "Untitled")
        #expect(row(nil).shortDate(when) == when.formatted(.dateTime.month(.abbreviated).day().year(.twoDigits)))
        #expect(!row(nil).shortDate(when).contains(":"))
        #expect(row(nil).formatted(when) == when.formatted(date: .abbreviated, time: .shortened))
    }

    func conversation(title: String?, profileID: String = "child") -> PsmithConversation {
        PsmithConversation(
            id: "c", profileID: profileID, title: title, activeContextID: "x", ownerUserID: "u",
            createdAt: Date(), updatedAt: Date())
    }

    @Test("conversation row shows Untitled for a missing or empty title")
    func conversationRowTitle() {
        #expect(ConversationRow(conversation: conversation(title: "Trip")).displayTitle == "Trip")
        #expect(ConversationRow(conversation: conversation(title: "")).displayTitle == "Untitled")
        #expect(ConversationRow(conversation: conversation(title: nil)).displayTitle == "Untitled")
    }

    @Test("profile chain name lists ancestors nearest first and survives cycles and missing parents")
    func profileChain() {
        let grand = PsmithProfile(id: "grand", name: "Grand")
        let parent = PsmithProfile(id: "parent", name: "Parent", parentProfileID: "grand")
        let child = PsmithProfile(id: "child", name: "Child", parentProfileID: "parent")
        let conv = conversation(title: nil)
        #expect(profileChainName(for: conv, profiles: [child, parent, grand]) == "Child (Parent, Grand)")
        #expect(profileChainName(for: conv, profiles: [child, parent]) == "Child (Parent)")
        #expect(profileChainName(for: conv, profiles: [child]) == "Child")
        #expect(profileChainName(for: conv, profiles: [parent, grand]) == nil)
        #expect(profileChainName(for: conversation(title: nil, profileID: "grand"), profiles: [grand]) == "Grand")

        let a = PsmithProfile(id: "child", name: "A", parentProfileID: "b")
        let b = PsmithProfile(id: "b", name: "B", parentProfileID: "child")
        #expect(profileChainName(for: conv, profiles: [a, b]) == "A (B)")

        // Ten deep: the walk stops after eight ancestors.
        var chain = [PsmithProfile(id: "child", name: "P0", parentProfileID: "p1")]
        for i in 1...10 { chain.append(PsmithProfile(id: "p\(i)", name: "P\(i)", parentProfileID: "p\(i + 1)")) }
        #expect(profileChainName(for: conv, profiles: chain) == "P0 (P1, P2, P3, P4, P5, P6, P7, P8)")
    }

    @Test("profile picker hides templates and the excluded profile, and filters on name or description")
    func profilePickable() {
        let profiles = [
            PsmithProfile(id: "1", name: "Writer", description: "Long-form prose"),
            PsmithProfile(id: "2", name: "Coder", description: "Reviews code"),
            PsmithProfile(id: "3", name: "Base", description: "Template", parentOnly: true),
        ]
        func ids(parentOnly: Bool = false, exclude: String? = nil, filter: String = "") -> [String] {
            ProfilePickerRow.pickable(profiles, allowParentOnly: parentOnly, excludeID: exclude, filterText: filter).map(\.id)
        }
        #expect(ids() == ["1", "2"])
        #expect(ids(parentOnly: true) == ["1", "2", "3"])
        #expect(ids(parentOnly: true, exclude: "2") == ["1", "3"])
        #expect(ids(filter: "WRIT") == ["1"])
        #expect(ids(filter: "code") == ["2"])
        #expect(ids(filter: "template") == [])
        #expect(ids(parentOnly: true, filter: "template") == ["3"])
        #expect(ids(filter: "zzz") == [])
    }

    @Test("import warnings sort by what needs fixing first, then by message; icons and tint follow the kind")
    func importWarnings() {
        func w(_ kind: PsmithImportWarning.Kind, _ message: String) -> PsmithImportWarning {
            PsmithImportWarning(kind: kind, message: message, subject: message)
        }
        let review = ProfileImportReview(warnings: [
            w(.renamed, "renamed"), w(.unspecified, "other"), w(.pluginUnknown, "plugin"),
            w(.providerMissing, "provider b"), w(.mcpServerMissing, "mcp"), w(.providerMissing, "provider a"),
        ])
        #expect(review.ordered.map(\.message) == ["provider a", "provider b", "mcp", "plugin", "renamed", "other"])
        #expect([.providerMissing, .mcpServerMissing, .pluginUnknown, .renamed, .unspecified].map(review.severity)
            == [0, 1, 2, 3, 4])

        #expect(WarningRow(warning: w(.providerMissing, "")).icon == "cpu")
        #expect(WarningRow(warning: w(.mcpServerMissing, "")).icon == "server.rack")
        #expect(WarningRow(warning: w(.pluginUnknown, "")).icon == "puzzlepiece.extension")
        #expect(WarningRow(warning: w(.renamed, "")).icon == "textformat.abc")
        #expect(WarningRow(warning: w(.unspecified, "")).icon == "exclamationmark.triangle")
        #expect(WarningRow(warning: w(.renamed, "")).tint == .secondary)
        #expect(WarningRow(warning: w(.providerMissing, "")).tint == .orange)
    }

    @Test("onboarding credentials: label and key always, base URL for openai-compatible")
    func onboardingCredentials() {
        func valid(_ label: String, _ key: String, _ url: String, _ driver: String?) -> Bool {
            OnboardingView.credentialsValid(label: label, apiKey: key, baseURL: url, driverType: driver)
        }
        #expect(valid("Anthropic", "sk-1", "", "anthropic"))
        #expect(valid("Anything", "sk-1", "", nil))
        #expect(!valid("  ", "sk-1", "", "anthropic"))
        #expect(!valid("Anthropic", "  ", "", "anthropic"))
        #expect(!valid("Local", "sk-1", "  ", "openai-compatible"))
        #expect(valid("Local", "sk-1", "http://localhost:1234/v1", "openai-compatible"))
    }

    @Test("capability probe icons")
    func probeIcons() {
        let view = CapabilityProbeView(status: .idle, onProbe: { _ in })
        #expect(view.icon(.supported) == "checkmark.circle.fill")
        #expect(view.icon(.unsupported) == "slash.circle")
        #expect(view.icon(.inconclusive) == "questionmark.circle")
        #expect(view.icon(.skipped) == "minus.circle")
    }

    // MARK: - Welcome reveal and flow layout

    @Test("welcome reveal tokens are a word plus its trailing whitespace, and rejoin to the source")
    func welcomeTokens() {
        #expect(WelcomeReveal.tokenize("Hello  world\nagain ") == ["Hello  ", "world\n", "again "])
        #expect(WelcomeReveal.tokenize("  lead") == ["  ", "lead"])
        #expect(WelcomeReveal.tokenize("one") == ["one"])
        #expect(WelcomeReveal.tokenize("") == [])
        #expect(WelcomeReveal.tokenize("   ") == ["   "])
        let source = "# Hi\n\n- a list\n- of *things*\t\tand more"
        #expect(WelcomeReveal.tokenize(source).joined() == source)
    }

    @Test("flow layout wraps when the next item would pass the width; a row is as tall as its tallest item")
    func flowRows() {
        let sizes = [CGSize(width: 40, height: 10), CGSize(width: 40, height: 20), CGSize(width: 40, height: 12)]
        let rows = FlowHStack.rows(sizes: sizes, maxWidth: 90, spacing: 8)
        #expect(rows.map { $0.entries.map(\.index) } == [[0, 1], [2]])
        #expect(rows.map(\.width) == [88, 40])
        #expect(rows.map(\.height) == [20, 12])

        // Exactly fits: 40 + 8 + 40 + 8 + 40 = 136.
        #expect(FlowHStack.rows(sizes: sizes, maxWidth: 136, spacing: 8).count == 1)
        #expect(FlowHStack.rows(sizes: sizes, maxWidth: 135, spacing: 8).count == 2)
        #expect(FlowHStack.rows(sizes: sizes, maxWidth: .infinity, spacing: 8).map(\.width) == [136])

        // An item wider than the line still gets its own row.
        let wide = FlowHStack.rows(sizes: [CGSize(width: 500, height: 5), CGSize(width: 10, height: 5)], maxWidth: 100, spacing: 8)
        #expect(wide.map { $0.entries.map(\.index) } == [[0], [1]])
        #expect(FlowHStack.rows(sizes: [], maxWidth: 100, spacing: 8).isEmpty)
        #expect(FlowHStack().spacing == 8 && FlowHStack().lineSpacing == 4)
    }
}

extension ElicitSheet.SchemaField.Kind: Equatable {}
