import Foundation
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit

/// The part of psmithd the Profiles, Plugins and Servers panes talk to,
/// kept in memory on a `FakeBackend`: profiles, each profile's plugin
/// rows, the plugin registry, shared plugin settings, MCP servers, and the
/// providers and models the profile forms read. A save changes what the
/// next load returns, as the real server's would.
final class ProfilesSettingsFake: @unchecked Sendable {
    let backend: FakeBackend
    let profiles: Locked<[Psmith_V1_Profile]>
    let plugins: Locked<[String: [Psmith_V1_ProfilePlugin]]>
    let settings: Locked<[String: Data]>
    let servers: Locked<[Psmith_V1_MCPServer]>

    static let stamp = Date(timeIntervalSince1970: 1_750_000_000)

    /// Names this fake's own on-device cache (see `BenchWorld(profiles:)`).
    let cacheAccount = UUID()

    init(profiles: [Psmith_V1_Profile] = ProfilesSettingsFake.family(),
         pluginTypes: [Psmith_V1_PluginType] = ProfilesSettingsFake.registry(),
         plugins: [String: [Psmith_V1_ProfilePlugin]] = [:],
         settings: [String: Data] = [:],
         servers: [Psmith_V1_MCPServer] = [],
         providers: [Psmith_V1_UserModelProvider] = ProfilesSettingsFake.providers(),
         models: [Psmith_V1_UserModel] = ProfilesSettingsFake.models()) throws {
        backend = try FakeBackend()
        ProfilesCacheFolders.shared.claim(cacheAccount)
        self.profiles = Locked(profiles)
        self.plugins = Locked(plugins)
        self.settings = Locked(settings)
        self.servers = Locked(servers)
        serveProfiles()
        servePlugins(pluginTypes)
        serveServers()

        var providerList = Psmith_V1_ListUserModelProvidersResponse()
        providerList.providers = providers
        backend.stub("ModelProvidersService/ListUserModelProviders", providerList)
        backend.on("ModelProvidersService/ListUserModels") { (req: Psmith_V1_ListUserModelsRequest) in
            var out = Psmith_V1_ListUserModelsResponse()
            out.models = models.filter { $0.userModelProviderID == req.userModelProviderID }
            return out
        }
    }

    func stop() { backend.stop() }

    // MARK: Handlers

    private func serveProfiles() {
        let profiles = self.profiles
        backend.on("ProfilesService/ListProfiles") { (_: Psmith_V1_ListProfilesRequest) in
            var out = Psmith_V1_ListProfilesResponse()
            out.profiles = profiles.value
            return out
        }
        backend.on("ProfilesService/CreateProfile") { (req: Psmith_V1_CreateProfileRequest) in
            var p = Psmith_V1_Profile()
            p.id = "profile-new-\(profiles.value.count + 1)"
            p.name = req.name
            p.description_p = req.description_p
            p.parentOnly = req.parentOnly
            if req.hasParentProfileID { p.parentProfileID = req.parentProfileID }
            if req.hasSystemMessage { p.systemMessage = req.systemMessage }
            if req.hasDefaultUserMessage { p.defaultUserMessage = req.defaultUserMessage }
            if req.hasWelcomeMessage { p.welcomeMessage = req.welcomeMessage }
            if req.hasDefaultSettings { p.defaultSettings = req.defaultSettings }
            p.createdAt = Google_Protobuf_Timestamp(date: Self.stamp)
            p.updatedAt = Google_Protobuf_Timestamp(date: Self.stamp)
            profiles.value.append(p)
            var out = Psmith_V1_CreateProfileResponse()
            out.profile = p
            return out
        }
        backend.on("ProfilesService/UpdateProfile") { (req: Psmith_V1_UpdateProfileRequest) in
            var all = profiles.value
            guard let i = all.firstIndex(where: { $0.id == req.id }) else { throw FakeBackend.Failure("not_found", "no such profile") }
            all[i] = Self.apply(req, to: all[i])
            profiles.value = all
            var out = Psmith_V1_UpdateProfileResponse()
            out.profile = all[i]
            return out
        }
        backend.on("ProfilesService/DeleteProfile") { (req: Psmith_V1_DeleteProfileRequest) in
            profiles.value.removeAll { $0.id == req.id }
            return Psmith_V1_DeleteProfileResponse()
        }
        backend.on("ProfilesService/SetDefaultProfile") { (req: Psmith_V1_SetDefaultProfileRequest) in
            profiles.value = profiles.value.map { p in
                var p = p
                p.isDefault = p.id == req.profileID
                return p
            }
            return Psmith_V1_SetDefaultProfileResponse()
        }
    }

    nonisolated static func apply(_ req: Psmith_V1_UpdateProfileRequest, to profile: Psmith_V1_Profile) -> Psmith_V1_Profile {
        var p = profile
        if req.hasName { p.name = req.name }
        if req.hasDescription_p { p.description_p = req.description_p }
        if req.hasParentOnly { p.parentOnly = req.parentOnly }
        if req.hasFavorite { p.favorite = req.favorite }
        if req.hasParentProfileID { p.parentProfileID = req.parentProfileID }
        if req.hasSystemMessage { p.systemMessage = req.systemMessage }
        if req.hasDefaultUserMessage { p.defaultUserMessage = req.defaultUserMessage }
        if req.hasWelcomeMessage { p.welcomeMessage = req.welcomeMessage }
        if req.hasDefaultSettings { p.defaultSettings = req.defaultSettings }
        if req.hasCompressionMode { p.compressionMode = req.compressionMode }
        if req.hasCompressionProviderID { p.compressionProviderID = req.compressionProviderID }
        if req.hasCompressionModelID { p.compressionModelID = req.compressionModelID }
        if req.hasCompressionGuide { p.compressionGuide = req.compressionGuide }
        if req.hasTitleProviderID { p.titleProviderID = req.titleProviderID }
        if req.hasTitleModelID { p.titleModelID = req.titleModelID }
        if req.hasTitleGuide { p.titleGuide = req.titleGuide }
        if req.hasTitleProviderKind { p.titleProviderKind = req.titleProviderKind }
        for field in req.clearFields_p {
            switch field {
            case "system_message": p.clearSystemMessage()
            case "default_user_message": p.clearDefaultUserMessage()
            case "welcome_message": p.clearWelcomeMessage()
            case "default_settings": p.clearDefaultSettings()
            case "parent_profile_id": p.clearParentProfileID()
            case "compression_mode": p.clearCompressionMode()
            case "compression_provider_id": p.clearCompressionProviderID()
            case "compression_model_id": p.clearCompressionModelID()
            case "compression_guide": p.clearCompressionGuide()
            case "title_provider_id": p.clearTitleProviderID()
            case "title_model_id": p.clearTitleModelID()
            case "title_guide": p.clearTitleGuide()
            case "title_provider_kind": p.clearTitleProviderKind()
            default: break
            }
        }
        return p
    }

    private func servePlugins(_ types: [Psmith_V1_PluginType]) {
        let plugins = self.plugins
        let settings = self.settings
        var registry = Psmith_V1_ListPluginTypesResponse()
        registry.pluginTypes = types
        backend.stub("ProfilesService/ListPluginTypes", registry)
        backend.on("ProfilesService/GetProfilePlugins") { (req: Psmith_V1_GetProfilePluginsRequest) in
            var out = Psmith_V1_GetProfilePluginsResponse()
            out.plugins = plugins.value[req.profileID] ?? []
            return out
        }
        backend.on("ProfilesService/SetProfilePlugins") { (req: Psmith_V1_SetProfilePluginsRequest) in
            plugins.value[req.profileID] = req.plugins
            var out = Psmith_V1_SetProfilePluginsResponse()
            out.plugins = req.plugins
            return out
        }
        backend.on("ProfilesService/ListUserPluginSettings") { (_: Psmith_V1_ListUserPluginSettingsRequest) in
            var out = Psmith_V1_ListUserPluginSettingsResponse()
            out.settings = settings.value.sorted { $0.key < $1.key }.map { name, config in
                var s = Psmith_V1_UserPluginSettings()
                s.pluginName = name
                s.config = config
                return s
            }
            return out
        }
        backend.on("ProfilesService/UpsertUserPluginSettings") { (req: Psmith_V1_UpsertUserPluginSettingsRequest) in
            settings.value[req.pluginName] = req.config
            var out = Psmith_V1_UpsertUserPluginSettingsResponse()
            out.settings.pluginName = req.pluginName
            out.settings.config = req.config
            return out
        }
    }

    private func serveServers() {
        let servers = self.servers
        backend.on("ProfilesService/ListMCPServers") { (_: Psmith_V1_ListMCPServersRequest) in
            var out = Psmith_V1_ListMCPServersResponse()
            out.servers = servers.value
            return out
        }
        backend.on("ProfilesService/UpsertMCPServer") { (req: Psmith_V1_UpsertMCPServerRequest) in
            var all = servers.value
            var s = all.first { $0.id == req.id } ?? Psmith_V1_MCPServer()
            if s.id.isEmpty { s.id = "mcp-new-\(all.count + 1)" }
            s.name = req.name
            s.transport = req.transport
            s.command = req.command
            s.args = req.args
            s.url = req.url
            s.toolPrefix = req.toolPrefix
            // An absent secret keeps what is stored; an empty one clears it.
            if req.hasEnv { s.hasEnv_p = !req.env.isEmpty }
            if req.hasHeaders { s.hasHeaders_p = !req.headers.isEmpty }
            if let i = all.firstIndex(where: { $0.id == s.id }) { all[i] = s } else { all.append(s) }
            servers.value = all
            var out = Psmith_V1_UpsertMCPServerResponse()
            out.server = s
            return out
        }
        backend.on("ProfilesService/DeleteMCPServer") { (req: Psmith_V1_DeleteMCPServerRequest) in
            servers.value.removeAll { $0.id == req.id }
            return Psmith_V1_DeleteMCPServerResponse()
        }
    }

    // MARK: What was sent

    var updates: [Psmith_V1_UpdateProfileRequest] { backend.requests("ProfilesService/UpdateProfile") }
    var creates: [Psmith_V1_CreateProfileRequest] { backend.requests("ProfilesService/CreateProfile") }
    var pluginSaves: [Psmith_V1_SetProfilePluginsRequest] { backend.requests("ProfilesService/SetProfilePlugins") }
    var settingSaves: [Psmith_V1_UpsertUserPluginSettingsRequest] { backend.requests("ProfilesService/UpsertUserPluginSettings") }
    var serverSaves: [Psmith_V1_UpsertMCPServerRequest] { backend.requests("ProfilesService/UpsertMCPServer") }

    nonisolated static func json(_ data: Data) -> [String: Any] {
        (try? JSONSerialization.jsonObject(with: data) as? [String: Any]) ?? [:]
    }

    // MARK: Fixtures

    nonisolated static func profile(_ id: String, _ name: String, description: String = "", parent: String? = nil,
                                    parentOnly: Bool = false, favorite: Bool = false, isDefault: Bool = false,
                                    system: String? = nil, model: (provider: String, id: String)? = nil) -> Psmith_V1_Profile {
        var p = Psmith_V1_Profile()
        p.id = id
        p.name = name
        p.description_p = description
        if let parent { p.parentProfileID = parent }
        p.parentOnly = parentOnly
        p.favorite = favorite
        p.isDefault = isDefault
        if let system { p.systemMessage = system }
        if let model {
            p.defaultSettings.defaultProviderID = model.provider
            p.defaultSettings.defaultModelID = model.id
        }
        p.createdAt = Google_Protobuf_Timestamp(date: stamp)
        p.updatedAt = Google_Protobuf_Timestamp(date: stamp)
        return p
    }

    /// A template, the default profile under it, a child of that one, and
    /// a standalone favorite.
    nonisolated static func family() -> [Psmith_V1_Profile] {
        [
            profile("p-shared", "Shared Defaults", description: "House rules every profile starts from.", parentOnly: true,
                    system: "Be brief.", model: ("prov-anthropic", "claude-opus")),
            profile("p-coding", "Coding", description: "Reviews and refactors.", parent: "p-shared", isDefault: true),
            profile("p-review", "Code Review", description: "Reads a diff line by line.", parent: "p-coding"),
            profile("p-writing", "Writing", description: "Long-form drafts.", favorite: true,
                    system: "Write plainly.", model: ("prov-openai", "gpt-large")),
        ]
    }

    nonisolated static func provider(_ id: String, _ type: String, _ label: String, temperature: Double? = nil) -> Psmith_V1_UserModelProvider {
        var p = Psmith_V1_UserModelProvider()
        p.id = id
        p.type = type
        p.label = label
        if let temperature { p.defaultSettings.temperature = temperature }
        return p
    }

    nonisolated static func providers() -> [Psmith_V1_UserModelProvider] {
        [provider("prov-anthropic", "anthropic", "Anthropic", temperature: 0.5), provider("prov-openai", "openai", "OpenAI")]
    }

    nonisolated static func model(_ provider: String, _ id: String, _ name: String, context: Int32 = 200_000,
                                  input: Double = 15, output: Double = 75, thinking: Bool = true, vision: Bool = true,
                                  tools: Bool = true, images: Bool = false) -> Psmith_V1_UserModel {
        var m = Psmith_V1_UserModel()
        m.userModelProviderID = provider
        m.modelID = id
        m.displayName = name
        m.contextWindow = context
        m.pricing.inputPerMillionTokens = input
        m.pricing.outputPerMillionTokens = output
        m.capabilities.streaming = true
        m.capabilities.thinking = thinking
        m.capabilities.vision = vision
        m.capabilities.toolUse = tools
        m.capabilities.generatesImages = images
        return m
    }

    nonisolated static func models() -> [Psmith_V1_UserModel] {
        [
            model("prov-anthropic", "claude-opus", "Claude Opus"),
            model("prov-anthropic", "claude-haiku", "Claude Haiku", input: 1, output: 5, thinking: false),
            model("prov-openai", "gpt-large", "GPT Large", context: 1_000_000, input: 2.5, output: 10),
            model("prov-openai", "gpt-image", "GPT Image", context: 32_000, input: 5, output: 40, thinking: false, tools: false, images: true),
        ]
    }

    nonisolated static func field(_ name: String, _ display: String, _ type: Psmith_V1_ConfigField.TypeEnum, description: String = "",
                                  defaultJSON: String = "", required: Bool = false, global: Bool = false, category: String = "",
                                  options: [(String, String)] = [], items: [Psmith_V1_ConfigField] = [],
                                  merge: Psmith_V1_ConfigField.Merge = .replace,
                                  filter: Psmith_V1_ModelPickerFilter? = nil) -> Psmith_V1_ConfigField {
        var f = Psmith_V1_ConfigField()
        f.name = name
        f.display = display
        f.type = type
        f.description_p = description
        f.defaultJson = defaultJSON
        f.required = required
        f.global = global
        f.category = category
        f.merge = merge
        f.options = options.map { value, label in
            var o = Psmith_V1_ConfigOption()
            o.value = value
            o.label = label
            return o
        }
        f.itemFields = items
        if let filter { f.modelPickerFilter = filter }
        return f
    }

    nonisolated static func pluginType(_ name: String, _ display: String, description: String = "",
                                       fields: [Psmith_V1_ConfigField] = []) -> Psmith_V1_PluginType {
        var t = Psmith_V1_PluginType()
        t.name = name
        t.displayName = display
        t.description_p = description
        t.configFields = fields
        t.capabilities.configurable = !fields.isEmpty
        return t
    }

    /// Four plugins that between them use every kind of field: one with a
    /// required shared key and a required per-profile field, one with
    /// per-profile settings only, one with a list, one with nothing to set.
    nonisolated static func registry() -> [Psmith_V1_PluginType] {
        var toolFilter = Psmith_V1_ModelPickerFilter()
        toolFilter.requiresToolUse = true
        return [
            pluginType("brave_search", "Brave Search", description: "Web search through the Brave API.", fields: [
                field("api_key", "API key", .text, description: "From the Brave dashboard.", required: true, global: true),
                field("region", "Region", .text, description: "Two-letter market.", defaultJSON: "\"us\"", global: true),
                field("safe", "Safe search", .boolean, defaultJSON: "true", global: true, category: "Filtering"),
                field("max_results", "Max results", .number, description: "Per query.", defaultJSON: "5", global: true, category: "Filtering"),
                field("focus", "Focus", .text, description: "What this profile searches for.", required: true),
            ]),
            pluginType("lettered_choices", "Lettered Choices", description: "Offers replies as lettered options.", fields: [
                field("keep_last_n", "Keep last N", .number, description: "Turns whose choices stay.", defaultJSON: "1"),
                field("instruction", "Instruction", .textarea, description: "Replaces the built-in wording.", merge: .appendString),
                field("freeform", "Allow freeform", .boolean, defaultJSON: "true"),
                field("judge", "Judge model", .modelPicker, description: "Picks the options.", filter: toolFilter),
            ]),
            pluginType("text_injector", "Text Injector", description: "Adds fixed text to the prompt.", fields: [
                field("snippets", "Snippets", .list, items: [
                    field("id", "", .autoID),
                    field("title", "Title", .text),
                    field("body", "Body", .textarea),
                    field("pinned", "Pinned", .boolean),
                ]),
            ]),
            pluginType("clock", "Clock", description: "Tells the model the time."),
        ]
    }

    nonisolated static func attached(_ name: String, _ ordinal: Int32, config: String = "{}", disabled: Bool = false) -> Psmith_V1_ProfilePlugin {
        var p = Psmith_V1_ProfilePlugin()
        p.pluginName = name
        p.ordinal = ordinal
        p.config = Data(config.utf8)
        p.disabled = disabled
        return p
    }

    nonisolated static func server(_ id: String, _ name: String, transport: String = "http", url: String = "", command: String = "",
                                   args: String = "", prefix: String = "", hasHeaders: Bool = false, hasEnv: Bool = false) -> Psmith_V1_MCPServer {
        var s = Psmith_V1_MCPServer()
        s.id = id
        s.name = name
        s.transport = transport
        s.url = url
        s.command = command
        s.args = args
        s.toolPrefix = prefix
        s.hasHeaders_p = hasHeaders
        s.hasEnv_p = hasEnv
        return s
    }
}

/// The account-scoped cache folders these tests make under Application
/// Support. One is removed when the next fake starts, by which time the
/// app model that had it open is gone, and the last when the process exits.
final class ProfilesCacheFolders: @unchecked Sendable {
    static let shared = ProfilesCacheFolders()
    private let lock = NSLock()
    private var claimed: [UUID] = []
    private var hooked = false

    func claim(_ id: UUID) {
        lock.lock()
        let stale = claimed
        claimed = [id]
        let hook = !hooked
        hooked = true
        lock.unlock()
        stale.forEach(Self.remove)
        if hook { atexit { ProfilesCacheFolders.shared.removeAll() } }
    }

    func removeAll() {
        lock.lock()
        let all = claimed
        claimed = []
        lock.unlock()
        all.forEach(Self.remove)
    }

    private static func remove(_ id: UUID) {
        guard let support = try? PsmithStorage.supportRoot() else { return }
        try? FileManager.default.removeItem(at: support.appendingPathComponent("Psmith/Accounts/\(id.uuidString)", isDirectory: true))
    }
}

extension BenchWorld {
    /// On a fake server, with an on-device cache of its own.
    /// `BenchWorld(backend:)` opens the default cache file, which every
    /// test in the process and every run shares: the providers, models and
    /// profiles one test loads are what another test's stub models read
    /// back. These panes load all three, so they keep theirs apart.
    @MainActor
    init(profiles fake: ProfilesSettingsFake) {
        app = AppModel(host: fake.backend.url, tokenStore: InMemoryTokenStore(), authState: AuthState(), accountID: fake.cacheAccount)
        convos = ConversationsModel(client: app.client)
        accounts = AccountManager()
    }
}
