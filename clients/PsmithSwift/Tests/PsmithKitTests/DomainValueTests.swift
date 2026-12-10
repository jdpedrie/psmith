import Foundation
import Testing
@testable import PsmithKit

/// Pure tests for domain values: capability shortfalls, ranges, config
/// field requirements, sidebar grouping, the token-count cache, and the
/// proto mappings no repository test happens to read back.
@Suite("Domain values", .serialized)
struct DomainValueTests {

    // MARK: - Capabilities, ranges, constraints

    @Test("capability shortfall lists what the model lacks, in a fixed order, by wire name")
    func capabilityShortfall() {
        let none = PsmithModelCapabilities(
            streaming: false, thinking: false, toolUse: false, vision: false, promptCaching: false, generatesImages: false)
        let all = PsmithModelCapabilities(
            streaming: true, thinking: true, toolUse: true, vision: true, promptCaching: true, generatesImages: true)
        #expect(none.isEmpty)
        #expect(!all.isEmpty)
        #expect(all.shortfall(against: none)
            == ["streaming", "thinking", "tool_use", "vision", "prompt_caching", "generates_images"])
        #expect(all.shortfall(against: all).isEmpty)
        #expect(none.shortfall(against: none).isEmpty)

        let needs = PsmithModelCapabilities(
            streaming: false, thinking: false, toolUse: true, vision: true, promptCaching: false, generatesImages: false)
        let has = PsmithModelCapabilities(
            streaming: true, thinking: false, toolUse: true, vision: false, promptCaching: false, generatesImages: false)
        #expect(!needs.isEmpty)
        #expect(needs.shortfall(against: has) == ["vision"])
        for only in [\PsmithModelCapabilities.streaming, \.thinking, \.toolUse, \.vision, \.promptCaching, \.generatesImages] {
            #expect(all[keyPath: only])
        }
    }

    @Test("a range clamps to its bounds, and a lock wins over both")
    func rangeClamp() {
        let bounded = PsmithRange(min: 0.2, max: 1.5)
        #expect(bounded.clamp(0) == 0.2)
        #expect(bounded.clamp(2) == 1.5)
        #expect(bounded.clamp(1) == 1)
        #expect(PsmithRange(min: 0.5).clamp(-3) == 0.5)
        #expect(PsmithRange(min: 0.5).clamp(99) == 99)
        #expect(PsmithRange(max: 1).clamp(99) == 1)
        #expect(PsmithRange().clamp(42) == 42)
        #expect(PsmithRange(min: 0, max: 2, lockedAt: 1).clamp(0.3) == 1)

        var p = Psmith_V1_Range()
        p.min = 0.1
        p.lockedAt = 1
        let mapped = PsmithRange(from: p)
        #expect(mapped.min == 0.1 && mapped.max == nil && mapped.lockedAt == 1)
    }

    @Test("model constraints report unsupported setting paths")
    func constraints() {
        let c = PsmithModelConstraints(temperature: PsmithRange(lockedAt: 1), unsupported: ["openai.response_format"])
        #expect(c.isUnsupported("openai.response_format"))
        #expect(!c.isUnsupported("openai.seed"))
        #expect(!PsmithModelConstraints().isUnsupported("anything"))

        var p = Psmith_V1_ModelConstraints()
        p.unsupported = ["top_k"]
        let bare = PsmithModelConstraints(from: p)
        #expect(bare.temperature == nil)
        #expect(bare.unsupported == ["top_k"])
        p.temperature.max = 2
        #expect(PsmithModelConstraints(from: p).temperature?.max == 2)
    }

    @Test("probe result names read as prose")
    func probeDisplayName() {
        let r = PsmithCapabilityProbeResult(capability: "tool_use", outcome: .supported, detail: "ok", latencyMs: 12)
        #expect(r.displayName == "Tool Use")
        #expect(r.id == "tool_use")
        #expect(PsmithCapabilityProbeResult(capability: "vision", outcome: .supported, detail: "", latencyMs: 0).displayName == "Vision")
        let probe = PsmithCapabilityProbe(
            results: [r], capabilities: .init(streaming: true, thinking: false, toolUse: true, vision: false, promptCaching: false, generatesImages: false),
            enabled: ["tool_use"], contradicted: [])
        #expect(probe.results.count == 1 && probe.enabled == ["tool_use"] && probe.contradicted.isEmpty)
    }

    @Test("a provider with no preset id is recognised by its endpoint, then its catalog id")
    func markPreset() throws {
        let infer = PsmithProviderMark.inferredPresetID
        let bases: [(String, String)] = [
            ("https://api.openai.com/v1", "openai"), ("https://API.OpenAI.com/v1/", "openai"),
            ("https://api.x.ai/v1", "xai"), ("https://api.deepseek.com/v1", "deepseek"),
            ("https://api.groq.com/openai/v1", "groq"), ("https://openrouter.ai/api/v1", "openrouter"),
            ("https://api.mistral.ai/v1", "mistral"), ("https://api.together.ai/v1", "together"),
            ("https://api.together.xyz/v1", "together"), ("https://api.cerebras.ai/v1", "cerebras"),
            ("https://dashscope-intl.aliyuncs.com/compatible-mode/v1", "qwen"),
            ("http://localhost:11434/v1", "ollama"), ("http://nas.local:11434/v1", "ollama"),
            ("https://api.perplexity.ai", "perplexity"),
        ]
        for (base, want) in bases {
            #expect(infer(nil, base) == want, "\(base)")
        }
        for id in ["openai", "xai", "deepseek", "groq", "openrouter", "mistral", "together", "cerebras", "qwen", "ollama", "perplexity"] {
            #expect(infer(id, nil) == id)
        }
        #expect(infer("togetherai", nil) == "together")
        #expect(infer("alibaba", nil) == "qwen")
        #expect(infer("chatgpt", nil) == nil)
        #expect(infer("nobody", nil) == nil)
        #expect(infer(nil, nil) == nil)
        #expect(infer(nil, "https://llm.example.com/v1") == nil)
        #expect(infer(nil, "not a url") == nil)
        #expect(infer("openai", "https://openrouter.ai/api/v1") == "openrouter")
        #expect(infer("openai", "https://llm.example.com/v1") == "openai")

        var p = Psmith_V1_UserModelProvider()
        p.id = "p1"
        p.type = "openai-compatible"
        p.config = Data(#"{"base_url":"https://api.openai.com/v1","catalog_provider_id":"openai"}"#.utf8)
        let legacy = PsmithUserModelProvider(from: p)
        #expect(legacy.presetID == nil && legacy.catalogProviderID == "openai")
        #expect(legacy.markPresetID == "openai")

        p.config = Data(#"{"preset_id":"groq","base_url":"https://api.openai.com/v1"}"#.utf8)
        #expect(PsmithUserModelProvider(from: p).markPresetID == "groq")

        p.type = "anthropic"
        p.config = Data(#"{"base_url":"https://api.openai.com/v1"}"#.utf8)
        #expect(PsmithUserModelProvider(from: p).markPresetID == nil)

        let cached = try JSONDecoder().decode(PsmithUserModelProvider.self, from: JSONEncoder().encode(legacy))
        #expect(cached == legacy)
    }

    @Test("provider type and template map from the proto; sign-in kind parses or is nil")
    func providerProtos() {
        var t = Psmith_V1_ProviderType()
        t.name = "anthropic"
        t.displayName = "Anthropic"
        t.stateful = true
        let type = PsmithProviderType(from: t)
        #expect(type.id == "anthropic" && type.displayName == "Anthropic" && type.stateful)

        let plain = PsmithProviderTemplate(catalogProviderID: "groq", name: "Groq", driverType: "openai-compatible")
        #expect(plain.id == "groq")
        #expect(plain.signInKind == nil)
        #expect(!plain.signInOnly && plain.apiBase == nil)
        let odd = PsmithProviderTemplate(catalogProviderID: "x", name: "X", driverType: "d", signIn: "smoke-signals")
        #expect(odd.signInKind == nil)

        let result = PsmithProviderTestResult(ok: false, errorMessage: "401", modelCount: 0, latencyMs: 31)
        #expect(!result.ok && result.errorMessage == "401" && result.latencyMs == 31)
        let model = PsmithModelTestResult(ok: true, errorMessage: "", latencyMs: 5, inputTokens: 3, outputTokens: 1, sampleText: "OK")
        #expect(model.ok && model.sampleText == "OK" && model.inputTokens == 3 && model.outputTokens == 1)
        let found = PsmithDiscoveredModel(modelID: "m", displayName: "M", contextWindow: 8000, alreadyEnabled: true)
        #expect(found.id == "m" && found.contextWindow == 8000 && found.alreadyEnabled && found.pricing == nil)
    }

    // MARK: - Plugin config fields

    func field(_ type: PsmithConfigFieldType, required: Bool = true, global: Bool = false) -> PsmithConfigField {
        PsmithConfigField(
            name: "f", display: "F", description: "", type: type, defaultJSON: "", options: [],
            required: required, global: global)
    }

    @Test("a field that isn't required is never unsatisfied")
    func optionalFieldsAlwaysSatisfied() {
        for type in [PsmithConfigFieldType.text, .textarea, .select, .number, .boolean, .list, .modelPicker, .profilePicker, .autoID] {
            #expect(!field(type, required: false).isUnsatisfied(by: nil))
        }
    }

    @Test("required text-like fields need a non-blank string", arguments: [
        PsmithConfigFieldType.text, .textarea, .select, .profilePicker,
    ])
    func requiredText(type: PsmithConfigFieldType) {
        let f = field(type)
        #expect(f.isUnsatisfied(by: nil))
        #expect(f.isUnsatisfied(by: ""))
        #expect(f.isUnsatisfied(by: "   "))
        #expect(f.isUnsatisfied(by: 12))
        #expect(!f.isUnsatisfied(by: "value"))
    }

    @Test("required number and boolean fields need any value; false and zero count")
    func requiredNumberAndBoolean() {
        #expect(field(.number).isUnsatisfied(by: nil))
        #expect(!field(.number).isUnsatisfied(by: 0))
        #expect(field(.boolean).isUnsatisfied(by: nil))
        #expect(!field(.boolean).isUnsatisfied(by: false))
    }

    @Test("a required list needs a row; an auto id is never missing; a model picker needs both halves")
    func requiredListAutoIDModelPicker() {
        #expect(field(.list).isUnsatisfied(by: nil))
        #expect(field(.list).isUnsatisfied(by: [Any]()))
        #expect(field(.list).isUnsatisfied(by: "not a list"))
        #expect(!field(.list).isUnsatisfied(by: [["a": 1]]))

        #expect(!field(.autoID).isUnsatisfied(by: nil))

        let picker = field(.modelPicker)
        #expect(picker.isUnsatisfied(by: nil))
        #expect(picker.isUnsatisfied(by: ["provider_id": "p"]))
        #expect(picker.isUnsatisfied(by: ["provider_id": "p", "model_id": ""]))
        #expect(picker.isUnsatisfied(by: ["provider_id": "", "model_id": "m"]))
        #expect(picker.isUnsatisfied(by: "p/m"))
        #expect(!picker.isUnsatisfied(by: ["provider_id": "p", "model_id": "m"]))
    }

    @Test("plugin identities and the settings blob mapping")
    func pluginIdentities() {
        #expect(PsmithProfilePlugin(pluginName: "choices", ordinal: 2, config: Data(), disabled: false).id == "2-choices")
        #expect(PsmithConversationPlugin(pluginName: "choices", ordinal: 3, config: Data()).id == "3-choices")
        #expect(PsmithResolvedPipelineEntry(pluginName: "p", ordinal: 1, config: Data(), source: .profile).id == "1-p")

        var p = Psmith_V1_UserPluginSettings()
        p.pluginName = "imagegen"
        p.config = Data(#"{"k":1}"#.utf8)
        let settings = PsmithUserPluginSettings(from: p)
        #expect(settings.id == "imagegen")
        #expect(settings.config == Data(#"{"k":1}"#.utf8))

        let panel = PsmithPluginPanel(title: "Packs")
        #expect(panel.title == "Packs" && panel.sfSymbol.isEmpty && panel.subtitle.isEmpty)
    }

    // MARK: - MCP servers

    @Test("MCP server summary by transport, and its pipeline name")
    func mcpServer() {
        let stdio = PsmithMCPServer(id: "s1", name: "Files", transport: "stdio", command: "npx files")
        #expect(stdio.summary == "stdio · npx files")
        #expect(stdio.pluginRefName == "mcp:s1")
        #expect(!stdio.hasEnv && !stdio.hasHeaders)
        #expect(PsmithMCPServer(id: "s2", name: "Web", transport: "http", url: "https://mcp.example.test").summary
            == "http · https://mcp.example.test")
        #expect(PsmithMCPServer(id: "s3", name: "Built in", transport: "inproc").summary == "in-process")

        var p = Psmith_V1_MCPServer()
        p.id = "s4"
        p.name = "Mapped"
        p.transport = "http"
        p.url = "https://x.test"
        p.args = "--flag"
        p.toolPrefix = "x_"
        p.hasEnv_p = true
        p.hasHeaders_p = true
        let mapped = PsmithMCPServer(from: p)
        #expect(mapped.id == "s4" && mapped.name == "Mapped" && mapped.url == "https://x.test")
        #expect(mapped.args == "--flag" && mapped.toolPrefix == "x_" && mapped.hasEnv && mapped.hasHeaders)
    }

    // MARK: - Messages

    func message(finish: String? = nil, thinking: String? = nil, reasoningTokens: Int32? = nil) -> PsmithMessage {
        let usage = reasoningTokens.map { PsmithMessageUsage(inputTokens: 1, outputTokens: 1, reasoningTokens: $0) }
        return PsmithMessage(
            id: UUID().uuidString, contextID: "c", parentID: nil, role: .assistant, content: "x",
            usage: usage, thinkingRenderedText: thinking, finishReason: finish)
    }

    @Test("truncated output and user-stopped are read from the finish reason")
    func finishReasons() {
        #expect(message(finish: "max_tokens").isTruncatedOutput)
        #expect(message(finish: "LENGTH").isTruncatedOutput)
        #expect(!message(finish: "stop").isTruncatedOutput)
        #expect(!message().isTruncatedOutput)
        #expect(message(finish: "user_cancelled").wasStoppedByUser)
        #expect(!message(finish: "stop").wasStoppedByUser)
    }

    @Test("a turn had thinking if it has rendered thinking or counted reasoning tokens")
    func hasThinking() {
        #expect(message(thinking: "pondering").hasThinking)
        #expect(message(reasoningTokens: 40).hasThinking)
        #expect(!message(thinking: "").hasThinking)
        #expect(!message(reasoningTokens: 0).hasThinking)
        #expect(!message().hasThinking)
    }

    @Test("tool call and harness binding map from the proto; empty optionals become nil")
    func toolCallAndHarnessProtos() {
        var t = Psmith_V1_ToolCall()
        t.id = "tu"
        t.name = "search"
        t.input = Data("{}".utf8)
        t.output = Data("[]".utf8)
        t.elapsedMs = 7
        t.error = ""
        t.providerOpaque = ""
        var call = PsmithToolCall(from: t)
        #expect(call.id == "tu" && call.name == "search" && call.elapsedMs == 7)
        #expect(call.error == nil && call.providerOpaque == nil)
        t.error = "boom"
        t.providerOpaque = "sig"
        call = PsmithToolCall(from: t)
        #expect(call.error == "boom" && call.providerOpaque == "sig")

        var h = Psmith_V1_HarnessBinding()
        h.providerID = "p"
        h.providerLabel = "Codex"
        h.driverType = "codex-app-server"
        h.systemPromptFrozen = true
        h.acceptsAttachments = true
        let binding = PsmithHarnessBinding(from: h)
        #expect(binding.providerID == "p" && binding.systemPromptFrozen && binding.acceptsAttachments)
        #expect(binding.explanation
            == "Codex holds this conversation's transcript, so it stays on this provider and its system prompt is fixed.")
    }

    @Test("profile defaults are empty until any field is set; compression mode maps to the wire")
    func profileDefaults() {
        #expect(PsmithProfileDefaults().isEmpty)
        #expect(PsmithProfileDefaults(callSettings: PsmithCallSettings()).isEmpty)
        #expect(!PsmithProfileDefaults(defaultProviderID: "p").isEmpty)
        #expect(!PsmithProfileDefaults(defaultModelID: "m").isEmpty)
        #expect(!PsmithProfileDefaults(includeThinkingInHistory: false).isEmpty)
        #expect(!PsmithProfileDefaults(callSettings: PsmithCallSettings(temperature: 0)).isEmpty)

        #expect(PsmithCompressionMode.unspecified.toProto() == .unspecified)
        #expect(PsmithCompressionMode.replace.toProto() == .replace)
        #expect(PsmithCompressionMode.append.toProto() == .append)
        #expect(PsmithConversationOrder.recentlyUsed.proto == .recentlyUsed)
        #expect(PsmithConversationOrder.recentlyCreated.proto == .recentlyCreated)
    }

    @Test("device fact keys map to and from the wire; unknown wire keys are dropped")
    func deviceFactProto() {
        for key in PsmithDeviceFactKey.allCases {
            #expect(PsmithDeviceFactKey(proto: key.proto) == key)
            let fact = PsmithDeviceFact(key: key, value: "v").proto
            #expect(fact.key == key.proto && fact.value == "v")
        }
        #expect(PsmithDeviceFactKey(proto: .unspecified) == nil)
        #expect(PsmithDeviceFactKey(proto: .UNRECOGNIZED(77)) == nil)
    }

    @Test("an export offers its payload as base64; an import warning's id combines its parts")
    func profileSharingValues() {
        let export = PsmithProfileExport(payload: Data("hello".utf8), suggestedFilename: "p.json", notices: ["n"])
        #expect(export.base64 == "aGVsbG8=")
        let w = PsmithImportWarning(kind: .providerMissing, message: "No Groq", subject: "groq")
        #expect(w.id == "providerMissing-groq-No Groq")
        #expect(w != PsmithImportWarning(kind: .renamed, message: "No Groq", subject: "groq"))
    }

    // MARK: - Sidebar sections

    static var utc: Calendar {
        var c = Calendar(identifier: .gregorian)
        c.timeZone = TimeZone(identifier: "UTC")!
        return c
    }

    static func day(_ y: Int, _ m: Int, _ d: Int, hour: Int = 12) -> Date {
        utc.date(from: DateComponents(year: y, month: m, day: d, hour: hour))!
    }

    func conv(_ id: String, created: Date, active: Date? = nil, pinned: Date? = nil) -> PsmithConversation {
        PsmithConversation(
            id: id, profileID: "p", title: id, activeContextID: "ctx", ownerUserID: "u",
            createdAt: created, updatedAt: created, lastActivityAt: active, pinnedAt: pinned)
    }

    @Test("conversations group into pinned, today, yesterday, the last week, the last month, then months")
    func sectionsGrouping() {
        let now = Self.day(2026, 6, 15, hour: 9)
        let list = [
            conv("pinned-old", created: Self.day(2025, 1, 1), pinned: Self.day(2026, 6, 1)),
            conv("today-early", created: Self.day(2026, 6, 15, hour: 1)),
            conv("today-late", created: Self.day(2026, 6, 15, hour: 8)),
            conv("yesterday", created: Self.day(2026, 6, 14, hour: 23)),
            conv("two-days", created: Self.day(2026, 6, 13)),
            conv("seven-days", created: Self.day(2026, 6, 8)),
            conv("eight-days", created: Self.day(2026, 6, 7)),
            conv("thirty-days", created: Self.day(2026, 5, 16)),
            conv("april", created: Self.day(2026, 4, 20)),
            conv("april-earlier", created: Self.day(2026, 4, 2)),
            conv("last-year", created: Self.day(2025, 6, 1)),
            conv("pinned-new", created: Self.day(2026, 6, 14), pinned: Self.day(2026, 6, 14)),
            conv("tomorrow", created: Self.day(2026, 6, 16)),
        ]
        let sections = ConversationSections.group(list, by: .recentlyCreated, now: now, calendar: Self.utc)
        let month = Date.FormatStyle().month(.wide).year()
        #expect(sections.map(\.title) == [
            "Pinned", "Today", "Yesterday", "Previous 7 Days", "Previous 30 Days",
            Self.day(2026, 4, 20).formatted(month), Self.day(2025, 6, 1).formatted(month),
        ])
        #expect(sections[0].conversations.map(\.id) == ["pinned-new", "pinned-old"])
        // A clock-skewed future date still lands in Today, newest first.
        #expect(sections[1].conversations.map(\.id) == ["tomorrow", "today-late", "today-early"])
        #expect(sections[2].conversations.map(\.id) == ["yesterday"])
        #expect(sections[3].conversations.map(\.id) == ["two-days", "seven-days"])
        #expect(sections[4].conversations.map(\.id) == ["eight-days", "thirty-days"])
        #expect(sections[5].conversations.map(\.id) == ["april", "april-earlier"])
        #expect(sections[6].conversations.map(\.id) == ["last-year"])
        #expect(sections.map(\.id) == sections.map(\.title))
        #expect(ConversationSections.group([], by: .recentlyUsed, now: now, calendar: Self.utc).isEmpty)
    }

    @Test("grouping follows last activity when sorted by use, creation when sorted by creation")
    func sectionsOrderChoice() {
        let now = Self.day(2026, 6, 15)
        let c = conv("revived", created: Self.day(2026, 1, 10), active: Self.day(2026, 6, 15, hour: 10))
        #expect(ConversationSections.date(of: c, by: .recentlyUsed) == c.lastActivityAt)
        #expect(ConversationSections.date(of: c, by: .recentlyCreated) == c.createdAt)
        #expect(ConversationSections.group([c], by: .recentlyUsed, now: now, calendar: Self.utc).map(\.title) == ["Today"])
        #expect(ConversationSections.group([c], by: .recentlyCreated, now: now, calendar: Self.utc).map(\.title)
            == [Self.day(2026, 1, 10).formatted(Date.FormatStyle().month(.wide).year())])
    }

    @Test("sections compare by title and the ids they hold, in order")
    func sectionEquality() {
        let a = conv("a", created: Self.day(2026, 1, 1))
        let b = conv("b", created: Self.day(2026, 1, 2))
        let renamed = PsmithConversation(
            id: "a", profileID: "p", title: "new title", activeContextID: "ctx", ownerUserID: "u",
            createdAt: a.createdAt, updatedAt: Date())
        #expect(ConversationSections.Section(title: "T", conversations: [a, b])
            == ConversationSections.Section(title: "T", conversations: [renamed, b]))
        #expect(ConversationSections.Section(title: "T", conversations: [a, b])
            != ConversationSections.Section(title: "T", conversations: [b, a]))
        #expect(ConversationSections.Section(title: "T", conversations: [a])
            != ConversationSections.Section(title: "U", conversations: [a]))
    }

    // MARK: - Small stores

    @Test("the token-count cache stores, overwrites, invalidates by context, and evicts the oldest past 128")
    @MainActor
    func tokenCountCache() {
        let ctx = "ctx-\(UUID().uuidString)"
        func key(_ i: Int, context: String = ctx) -> TokenCountCache.Key {
            TokenCountCache.Key(contextID: context, leafID: "leaf-\(i)", providerID: "p", modelID: "m")
        }
        let cache = TokenCountCache.shared
        defer { cache.invalidate(contextID: ctx); cache.invalidate(contextID: ctx + "-other") }

        #expect(cache.lookup(key(0)) == nil)
        cache.store(key(0), tokenCount: 10, contextWindow: 100)
        cache.store(key(0), tokenCount: 11, contextWindow: 100)
        #expect(cache.lookup(key(0))?.tokenCount == 11)
        #expect(cache.lookup(key(0))?.contextWindow == 100)

        cache.store(key(1, context: ctx + "-other"), tokenCount: 5, contextWindow: 50)
        cache.invalidate(contextID: ctx)
        #expect(cache.lookup(key(0)) == nil)
        #expect(cache.lookup(key(1, context: ctx + "-other"))?.tokenCount == 5)

        // 129 fresh keys: the earliest entries in the cache fall out, the
        // newest stay.
        for i in 100..<229 { cache.store(key(i), tokenCount: Int32(i), contextWindow: 1) }
        #expect(cache.lookup(key(1, context: ctx + "-other")) == nil)
        #expect(cache.lookup(key(100)) == nil)
        #expect(cache.lookup(key(101))?.tokenCount == 101)
        #expect(cache.lookup(key(228))?.tokenCount == 228)
    }

    @Test("the cache cap falls back to the default and clamps what it's given")
    func cachePreferences() {
        let key = "psmith.cache.capBytes"
        let previous = UserDefaults.standard.object(forKey: key)
        defer {
            if let previous { UserDefaults.standard.set(previous, forKey: key) } else { UserDefaults.standard.removeObject(forKey: key) }
        }
        UserDefaults.standard.removeObject(forKey: key)
        #expect(CachePreferences.capBytes == CachePreferences.defaultCapBytes)

        CachePreferences.capBytes = 1
        #expect(CachePreferences.capBytes == CachePreferences.minCapBytes)
        CachePreferences.capBytes = Int.max
        #expect(CachePreferences.capBytes == CachePreferences.maxCapBytes)
        CachePreferences.capBytes = 200 * 1024 * 1024
        #expect(CachePreferences.capBytes == 200 * 1024 * 1024)
        #expect(UserDefaults.standard.integer(forKey: key) == 200 * 1024 * 1024)

        // A stored value from an older build outside the range clamps on read.
        UserDefaults.standard.set(7, forKey: key)
        #expect(CachePreferences.capBytes == CachePreferences.minCapBytes)
    }

    @Test("the on-device cache evicts least recently used entries down to a cap, and clears")
    @MainActor
    func cacheEviction() async throws {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-cache-\(UUID().uuidString).sqlite")
        defer { try? FileManager.default.removeItem(at: url) }
        let cache = try PsmithCache(storeURL: url)
        let big = String(repeating: "x", count: 1000)
        for i in 0..<5 {
            try await cache.set(big, kind: "test", id: "k\(i)", capBytes: 1_000_000)
        }
        let full = await cache.totalBytes()
        #expect(full >= 5000)

        // Touch k0 so it is the most recently used, then squeeze.
        #expect(await cache.get(String.self, kind: "test", id: "k0") == big)
        try await cache.evictIfOverCap(full)
        #expect(await cache.totalBytes() == full)
        try await cache.evictIfOverCap(full / 5 * 2 + 10)
        let after = await cache.totalBytes()
        #expect(after <= full / 5 * 2 + 10)
        #expect(after > 0)
        #expect(await cache.get(String.self, kind: "test", id: "k0") == big)
        #expect(await cache.get(String.self, kind: "test", id: "k1") == nil)

        await cache.remove(kind: "test", id: "k0")
        #expect(await cache.get(String.self, kind: "test", id: "k0") == nil)
        try await cache.clear()
        #expect(await cache.totalBytes() == 0)
    }

    @Test("drafts: saved text comes back, blank text and the draft conversation keep nothing")
    func draftStore() {
        let id = "draft-test-\(UUID().uuidString)"
        defer { DraftStore.clear(conversationID: id) }
        #expect(DraftStore.load(conversationID: id) == nil)
        DraftStore.save(conversationID: id, text: "  half a thought ")
        #expect(DraftStore.load(conversationID: id) == "  half a thought ")
        DraftStore.save(conversationID: id, text: "   \n")
        #expect(DraftStore.load(conversationID: id) == nil)

        DraftStore.save(conversationID: "", text: "for a chat that doesn't exist yet")
        #expect(DraftStore.load(conversationID: "") == nil)
    }

    @Test("auth state built from a bool starts signed in or out, never resolving")
    @MainActor
    func authStateBoolInit() {
        let user = PsmithUser(id: "u", username: "jdp", displayName: nil, isAdmin: false)
        let inState = AuthState(isAuthenticated: true, currentUser: user)
        #expect(inState.phase == .signedIn)
        #expect(inState.isAuthenticated)
        #expect(inState.currentUser?.username == "jdp")
        let out = AuthState(isAuthenticated: false)
        #expect(out.phase == .signedOut)
        #expect(!out.isAuthenticated)
        #expect(AuthState().phase == .resolving)
    }
}
