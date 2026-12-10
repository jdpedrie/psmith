import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// What a psmithd holds for the Models pane, kept behind a `FakeBackend`:
/// providers, each one's models, what each provider's own listing offers,
/// and the templates. Its handlers change it the way the server would, so
/// a click's request and the screen's next state both come from here.
final class ModelsFakeServer: @unchecked Sendable {
    struct State {
        var providers: [Psmith_V1_UserModelProvider] = []
        /// Models that are on, by provider.
        var on: [String: [Psmith_V1_UserModel]] = [:]
        /// Hand-added models that are off, by provider.
        var off: [String: [Psmith_V1_UserModel]] = [:]
        var listed: [String: [Psmith_V1_DiscoveredModel]] = [:]
        var templates: [Psmith_V1_ProviderTemplate] = []
    }

    let backend: FakeBackend
    private let state: Locked<State>

    var providers: [Psmith_V1_UserModelProvider] { state.value.providers }
    func on(_ providerID: String) -> [Psmith_V1_UserModel] { state.value.on[providerID] ?? [] }
    func off(_ providerID: String) -> [Psmith_V1_UserModel] { state.value.off[providerID] ?? [] }
    func edit(_ change: (inout State) -> Void) {
        var s = state.value
        change(&s)
        state.value = s
    }

    init(_ initial: State) throws {
        backend = try FakeBackend()
        state = Locked(initial)
        let state = state

        backend.on("ModelProvidersService/ListUserModelProviders") { (_: Psmith_V1_ListUserModelProvidersRequest) in
            var out = Psmith_V1_ListUserModelProvidersResponse()
            out.providers = state.value.providers
            return out
        }
        backend.on("ModelProvidersService/ListProviderTemplates") { (_: Psmith_V1_ListProviderTemplatesRequest) in
            var out = Psmith_V1_ListProviderTemplatesResponse()
            out.templates = state.value.templates
            return out
        }
        backend.on("ModelProvidersService/GetUserModelProvider") { (req: Psmith_V1_GetUserModelProviderRequest) in
            let s = state.value
            guard let p = s.providers.first(where: { $0.id == req.id }) else { throw FakeBackend.Failure("not_found", "no such provider") }
            var out = Psmith_V1_GetUserModelProviderResponse()
            out.provider = p
            out.enabledModels = s.on[req.id] ?? []
            out.disabledModels = s.off[req.id] ?? []
            return out
        }
        backend.on("ModelProvidersService/DiscoverModels") { (req: Psmith_V1_DiscoverModelsRequest) in
            var out = Psmith_V1_DiscoverModelsResponse()
            out.models = state.value.listed[req.userModelProviderID] ?? []
            return out
        }
        backend.on("ModelProvidersService/EnableModels") { (req: Psmith_V1_EnableModelsRequest) in
            var s = state.value
            let pid = req.userModelProviderID
            var out = Psmith_V1_EnableModelsResponse()
            for id in req.modelIds {
                var m: Psmith_V1_UserModel
                if let kept = s.off[pid]?.first(where: { $0.modelID == id }) {
                    m = kept
                    s.off[pid]?.removeAll { $0.modelID == id }
                } else if let d = s.listed[pid]?.first(where: { $0.modelID == id }) {
                    m = ModelsFixtures.model(pid, id, d.displayName)
                    if d.hasContextWindow { m.contextWindow = d.contextWindow }
                    if d.hasPricing { m.pricing = d.pricing }
                    if d.hasCapabilities { m.capabilities = d.capabilities }
                } else {
                    throw FakeBackend.Failure("not_found", "no model \(id)")
                }
                s.on[pid, default: []].append(m)
                out.enabled.append(m)
            }
            state.value = s
            return out
        }
        backend.on("ModelProvidersService/DisableModels") { (req: Psmith_V1_DisableModelsRequest) in
            var s = state.value
            let pid = req.userModelProviderID
            for id in req.modelIds {
                if let m = s.on[pid]?.first(where: { $0.modelID == id }), m.metadataSource == .manual, !req.deleteManual {
                    s.off[pid, default: []].append(m)
                }
                s.on[pid]?.removeAll { $0.modelID == id }
                if req.deleteManual { s.off[pid]?.removeAll { $0.modelID == id } }
            }
            state.value = s
            return Psmith_V1_DisableModelsResponse()
        }
        backend.on("ModelProvidersService/ToggleUserModelFavorite") { (req: Psmith_V1_ToggleUserModelFavoriteRequest) in
            var s = state.value
            guard let i = s.on[req.userModelProviderID]?.firstIndex(where: { $0.modelID == req.modelID }) else {
                throw FakeBackend.Failure("not_found", "no model")
            }
            s.on[req.userModelProviderID]![i].favorite = req.favorite
            state.value = s
            var out = Psmith_V1_ToggleUserModelFavoriteResponse()
            out.model = s.on[req.userModelProviderID]![i]
            return out
        }
        backend.on("ModelProvidersService/UpdateUserModel") { (req: Psmith_V1_UpdateUserModelRequest) in
            var s = state.value
            guard let i = s.on[req.userModelProviderID]?.firstIndex(where: { $0.modelID == req.modelID }) else {
                throw FakeBackend.Failure("not_found", "no model")
            }
            var m = s.on[req.userModelProviderID]![i]
            if req.hasDisplayName { m.displayName = req.displayName }
            if req.hasContextWindow { m.contextWindow = req.contextWindow }
            if req.clearContextWindow_p { m.clearContextWindow() }
            if req.hasMaxOutputTokens { m.maxOutputTokens = req.maxOutputTokens }
            if req.clearMaxOutputTokens_p { m.clearMaxOutputTokens() }
            if req.hasPricing { m.pricing = req.pricing }
            if req.updateModalities { m.modalities = req.modalities }
            if req.hasCapabilities { m.capabilities = req.capabilities }
            if req.hasKnowledgeCutoff { m.knowledgeCutoff = req.knowledgeCutoff }
            if req.clearKnowledgeCutoff_p { m.clearKnowledgeCutoff() }
            if req.hasDefaultSettings { m.defaultSettings = req.defaultSettings }
            if req.hasCostWarningUsd { m.costWarningUsd = req.costWarningUsd }
            if req.clearCostWarningUsd_p { m.clearCostWarningUsd() }
            s.on[req.userModelProviderID]![i] = m
            state.value = s
            var out = Psmith_V1_UpdateUserModelResponse()
            out.userModel = m
            return out
        }
        backend.on("ModelProvidersService/UpdateUserModelProvider") { (req: Psmith_V1_UpdateUserModelProviderRequest) in
            var s = state.value
            guard let i = s.providers.firstIndex(where: { $0.id == req.id }) else { throw FakeBackend.Failure("not_found", "no such provider") }
            if req.hasLabel { s.providers[i].label = req.label }
            if req.hasConfig, let sent = try? JSONSerialization.jsonObject(with: req.config) as? [String: String] {
                var config = ((try? JSONSerialization.jsonObject(with: s.providers[i].config)) as? [String: String]) ?? [:]
                for (k, v) in sent where k != "api_key" { config[k] = v }
                s.providers[i].config = (try? JSONSerialization.data(withJSONObject: config)) ?? Data()
            }
            if req.hasDefaultSettings { s.providers[i].defaultSettings = req.defaultSettings }
            state.value = s
            var out = Psmith_V1_UpdateUserModelProviderResponse()
            out.provider = s.providers[i]
            return out
        }
        backend.on("ModelProvidersService/CreateUserModelProvider") { (req: Psmith_V1_CreateUserModelProviderRequest) in
            var s = state.value
            var p = Psmith_V1_UserModelProvider()
            p.id = "p-new-\(s.providers.count + 1)"
            p.type = req.type
            p.label = req.label
            var config = ((try? JSONSerialization.jsonObject(with: req.config)) as? [String: String]) ?? [:]
            config["api_key"] = nil
            p.config = (try? JSONSerialization.data(withJSONObject: config)) ?? Data()
            s.providers.append(p)
            state.value = s
            var out = Psmith_V1_CreateUserModelProviderResponse()
            out.provider = p
            return out
        }
        backend.on("ModelProvidersService/DeleteUserModelProvider") { (req: Psmith_V1_DeleteUserModelProviderRequest) in
            var s = state.value
            s.providers.removeAll { $0.id == req.id }
            state.value = s
            return Psmith_V1_DeleteUserModelProviderResponse()
        }
        backend.on("ModelProvidersService/AddManualModel") { (req: Psmith_V1_AddManualModelRequest) in
            var s = state.value
            var m = ModelsFixtures.model(req.userModelProviderID, req.modelID, req.displayName, manual: true)
            if req.hasContextWindow { m.contextWindow = req.contextWindow }
            if req.hasMaxOutputTokens { m.maxOutputTokens = req.maxOutputTokens }
            if req.hasPricing { m.pricing = req.pricing }
            m.modalities = req.modalities
            if req.hasCapabilities { m.capabilities = req.capabilities }
            if req.hasKnowledgeCutoff { m.knowledgeCutoff = req.knowledgeCutoff }
            s.on[req.userModelProviderID, default: []].append(m)
            state.value = s
            var out = Psmith_V1_AddManualModelResponse()
            out.userModel = m
            return out
        }
    }

    func stop() { backend.stop() }
}

/// Rows for `ModelsFakeServer`, as the generated messages.
enum ModelsFixtures {
    nonisolated static func provider(
        _ id: String, _ type: String, _ label: String, config: [String: String] = [:],
        signIn: (kind: String, email: String, needsSignIn: Bool)? = nil
    ) -> Psmith_V1_UserModelProvider {
        var p = Psmith_V1_UserModelProvider()
        p.id = id
        p.type = type
        p.label = label
        if !config.isEmpty { p.config = (try? JSONSerialization.data(withJSONObject: config)) ?? Data() }
        if let signIn {
            p.signIn.kind = signIn.kind
            p.signIn.accountEmail = signIn.email
            p.signIn.needsSignIn = signIn.needsSignIn
        }
        return p
    }

    nonisolated static func pricing(_ input: Double?, _ output: Double?, read: Double? = nil, write: Double? = nil, tiered: Bool = false) -> Psmith_V1_ModelPricing {
        var p = Psmith_V1_ModelPricing()
        if let input { p.inputPerMillionTokens = input }
        if let output { p.outputPerMillionTokens = output }
        if let read { p.cacheReadPerMillionTokens = read }
        if let write { p.cacheWritePerMillionTokens = write }
        if tiered {
            var t = Psmith_V1_PricingTier()
            t.thresholdTokens = 200_000
            t.inputPerMillionTokens = (input ?? 0) * 2
            p.tiers = [t]
        }
        return p
    }

    nonisolated static func caps(thinking: Bool = false, tools: Bool = false, vision: Bool = false, caching: Bool = false, images: Bool = false) -> Psmith_V1_ModelCapabilities {
        var c = Psmith_V1_ModelCapabilities()
        c.streaming = true
        c.thinking = thinking
        c.toolUse = tools
        c.vision = vision
        c.promptCaching = caching
        c.generatesImages = images
        return c
    }

    nonisolated static func model(
        _ providerID: String, _ id: String, _ name: String, context: Int32? = nil, maxOutput: Int32? = nil,
        pricing: Psmith_V1_ModelPricing? = nil, cutoff: String? = nil, modalities: [String] = ["text"],
        caps: Psmith_V1_ModelCapabilities? = nil, favorite: Bool = false, manual: Bool = false, costWarning: Double? = nil
    ) -> Psmith_V1_UserModel {
        var m = Psmith_V1_UserModel()
        m.userModelProviderID = providerID
        m.modelID = id
        m.displayName = name
        if let context { m.contextWindow = context }
        if let maxOutput { m.maxOutputTokens = maxOutput }
        if let pricing { m.pricing = pricing }
        if let cutoff { m.knowledgeCutoff = cutoff }
        m.modalities = modalities
        if let caps { m.capabilities = caps }
        m.favorite = favorite
        m.metadataSource = manual ? .manual : .catalog
        if let costWarning { m.costWarningUsd = costWarning }
        return m
    }

    nonisolated static func listed(_ id: String, _ name: String, context: Int32? = nil, pricing: Psmith_V1_ModelPricing? = nil,
                                   caps: Psmith_V1_ModelCapabilities? = nil) -> Psmith_V1_DiscoveredModel {
        var d = Psmith_V1_DiscoveredModel()
        d.modelID = id
        d.displayName = name
        if let context { d.contextWindow = context }
        if let pricing { d.pricing = pricing }
        if let caps { d.capabilities = caps }
        return d
    }

    nonisolated static func template(
        _ id: String, _ name: String, driver: String, base: String? = nil, env: String? = nil, preset: String? = nil,
        signIn: String? = nil, signInOnly: Bool = false
    ) -> Psmith_V1_ProviderTemplate {
        var t = Psmith_V1_ProviderTemplate()
        t.catalogProviderID = id
        t.name = name
        t.driverType = driver
        if let base { t.apiBase = base }
        if let env { t.envKey = env }
        if let preset { t.presetID = preset }
        t.logoSlug = id == "chatgpt" ? "openai" : id
        if let signIn { t.signIn = signIn }
        t.signInOnly = signInOnly
        return t
    }

    static let anthropicID = "p-anthropic"
    static let localID = "p-local"

    /// Anthropic with two models on and three more listed, a local
    /// OpenAI-compatible server with one hand-added model, and the
    /// templates the add page offers.
    nonisolated static func standard() -> ModelsFakeServer.State {
        var s = ModelsFakeServer.State()
        s.providers = [
            provider(anthropicID, "anthropic", "Anthropic"),
            provider(localID, "openai-compatible", "Local", config: ["base_url": "http://localhost:11434/v1"]),
        ]
        s.on[anthropicID] = [
            model(anthropicID, "claude-opus-4-7", "Claude Opus 4.7", context: 1_000_000, maxOutput: 64_000,
                  pricing: pricing(15, 75, read: 1.5, write: 18.75, tiered: true), cutoff: "2025-08-01",
                  modalities: ["text", "image", "pdf"], caps: caps(thinking: true, tools: true, vision: true, caching: true), favorite: true),
            model(anthropicID, "claude-haiku-4-5", "Claude Haiku 4.5", context: 200_000, maxOutput: 8_192,
                  pricing: pricing(0.25, 1.25), modalities: ["text"], caps: caps(tools: true)),
        ]
        s.listed[anthropicID] = [
            listed("claude-opus-4-7", "Claude Opus 4.7", context: 1_000_000),
            listed("claude-haiku-4-5", "Claude Haiku 4.5", context: 200_000),
            listed("claude-sonnet-4-5", "Claude Sonnet 4.5", context: 200_000, pricing: pricing(3, 15), caps: caps(thinking: true, vision: true)),
            listed("claude-instant", "Claude Instant", context: 900),
            listed("claude-draw", "Claude Draw", caps: caps(images: true)),
        ]
        s.on[localID] = [model(localID, "llama-fine", "Llama Fine-tune", context: 32_000, manual: true)]
        s.templates = [
            template("anthropic", "Anthropic", driver: "anthropic", env: "ANTHROPIC_API_KEY"),
            template("openai", "OpenAI", driver: "openai-compatible", base: "https://api.openai.com/v1", env: "OPENAI_API_KEY", preset: "openai"),
            template("openrouter", "OpenRouter", driver: "openai-compatible", base: "https://openrouter.ai/api/v1",
                     env: "OPENROUTER_API_KEY", preset: "openrouter", signIn: "openrouter"),
            template("chatgpt", "ChatGPT", driver: "openai-compatible", base: "https://api.openai.com/v1", preset: "chatgpt",
                     signIn: "chatgpt", signInOnly: true),
        ]
        return s
    }
}

extension Bench {
    /// The switches named `label`, in tree order: a segmented control's
    /// "On" segment shares the name and is not one of them.
    func modelsSwitches(_ label: String = "On") -> [NSObject] {
        all(label).filter { MacE2E.role($0) == "AXCheckBox" }
    }

    /// The first switch after the element whose name starts with `anchor`:
    /// one model row's among the table's.
    func modelsSwitch(after anchor: String, label: String = "On") -> NSObject? {
        let every = elements()
        guard let i = every.firstIndex(where: { MacE2E.name($0).hasPrefix(anchor) }) else { return nil }
        return every[(i + 1)...].first { MacE2E.name($0) == label && MacE2E.role($0) == "AXCheckBox" }
    }
}
