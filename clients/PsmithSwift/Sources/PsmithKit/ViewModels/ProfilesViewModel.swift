import Foundation
import Observation

public enum ProfilesDetailMode: Equatable, Sendable {
    case viewing
    case adding
    case editing
    /// Reviewing a bundle before committing it. The detail pane shows what
    /// will be created and what did not resolve, so the decision happens in
    /// place rather than in a modal over the list.
    case importing
}

/// Drives the Profiles settings category. Reusable across macOS / iOS.
@Observable
@MainActor
public final class ProfilesViewModel {
    private let client: PsmithClient

    public var profiles: [PsmithProfile] = []
    /// Cursor for the next page; nil = fully loaded. Paging state is
    /// reset by load() and advanced by loadMore().
    public private(set) var nextPageToken: String?
    public private(set) var isLoadingMore = false
    /// Page size for load()/loadMore(). Var so tests can shrink it;
    /// 100 matches the server cap, so installations under 100 profiles
    /// behave exactly as the old return-everything path did.
    public var pageSize: Int32 = 100
    public var hasMore: Bool { nextPageToken != nil }
    public var selectedID: String?
    public var isLoading = false
    public var isDeleting = false
    public var error: String?

    public var detailMode: ProfilesDetailMode = .viewing
    public var showDeleteConfirm = false

    /// Active tab of the profile edit form (Mac splits the long form
    /// into tabs). Lives on the VM, not view @State, for the same
    /// reason detailMode does: master-detail hosts and snapshot tests
    /// drive the form through the model. Deliberately never auto-reset
    /// — the last tab persists across edit sessions, like the
    /// providers detail tabs.
    public var profileFormTab: ProfileFormTab = .general

    public enum ProfileFormTab: String, Sendable, Hashable, CaseIterable {
        case general, model, plugins, automation
    }

    /// All enabled models across all providers, for the "default model" picker
    /// inside profile forms. Loaded lazily.
    public var availableModels: [PsmithUserModel] = []
    public var providerLabels: [String: String] = [:]
    /// Provider driver type keyed by provider ID — used by the profile form
    /// to pick the right CallSettings extension block (anthropic / openai /
    /// google) based on the profile's default model.
    public var providerTypes: [String: String] = [:]
    /// The preset each openai-compatible provider is drawn as
    /// (`PsmithUserModelProvider.markPresetID`), keyed by provider ID.
    /// Feeds `ProviderLogo.slug(type:presetID:)`. No entry for native
    /// drivers and custom endpoints nobody recognises.
    public var providerPresetIDs: [String: String] = [:]
    /// Provider-level default CallSettings keyed by provider ID —
    /// bottom layer of the resolution chain. Feeds the profile
    /// editor's inherit-preview so it matches send-time resolution.
    public var providerDefaultSettings: [String: PsmithCallSettings] = [:]

    /// Server's compiled-in plugin registry. Loaded lazily by
    /// `loadPluginTypes()`. Sorted by display name.
    public var pluginTypes: [PsmithPluginType] = []

    /// Per-profile plugin pipeline keyed by profile id. Populated by
    /// `loadPlugins(forProfileID:)` and replaced by `savePlugins(...)`.
    public var profilePlugins: [String: [PsmithProfilePlugin]] = [:]

    public init(client: PsmithClient) { self.client = client }

    public func load() async {
        isLoading = true
        defer { isLoading = false }
        do {
            let page = try await client.profiles.listPage(pageSize: pageSize)
            profiles = page.items
            nextPageToken = page.nextPageToken
            error = nil
            if selectedID == nil, let first = profiles.first {
                selectedID = first.id
            }
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    /// Appends the next page. No-op while a page is in flight or when
    /// the list is fully loaded, so scroll-trigger callers can fire it
    /// unconditionally from onAppear.
    public func loadMore() async {
        guard let token = nextPageToken, !isLoadingMore else { return }
        isLoadingMore = true
        defer { isLoadingMore = false }
        do {
            let page = try await client.profiles.listPage(pageSize: pageSize, pageToken: token)
            let known = Set(profiles.map(\.id))
            profiles.append(contentsOf: page.items.filter { !known.contains($0.id) })
            nextPageToken = page.nextPageToken
            error = nil
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    /// Profiles fetched by id because they sit past the loaded pages:
    /// a profile opened from a conversation, or the parent of one that
    /// was. Kept apart from `profiles` so the list still pages in order.
    public private(set) var fetched: [String: PsmithProfile] = [:]

    /// The profile with this id, from the loaded pages or a fetch.
    public func profile(id: String?) -> PsmithProfile? {
        guard let id else { return nil }
        return profiles.first { $0.id == id } ?? fetched[id]
    }

    /// Every profile this model has seen: the loaded pages, then the
    /// fetched ones. Parent-chain walks use it.
    public var known: [PsmithProfile] {
        let paged = Set(profiles.map(\.id))
        return profiles + fetched.values.filter { !paged.contains($0.id) }.sorted { $0.name < $1.name }
    }

    /// Finds a profile that may not be on a loaded page, and its parent
    /// chain with it, so pages that walk parents see the whole chain.
    /// nil when the server says it's gone; other failures throw, so a
    /// dropped connection never reads as a deleted profile. A parent that
    /// fails to load ends the walk quietly. The walk stops at 16 hops.
    @discardableResult
    public func fetch(id: String) async throws -> PsmithProfile? {
        var next: String? = id
        var first: PsmithProfile?
        for _ in 0..<16 {
            guard let want = next, !want.isEmpty else { break }
            let p: PsmithProfile
            if let have = profile(id: want) {
                p = have
            } else {
                do {
                    p = try await client.profiles.get(id: want).0
                } catch {
                    if first == nil, !PsmithError.isNotFound(error) { throw error }
                    break
                }
                fetched[p.id] = p
            }
            if first == nil { first = p }
            next = p.parentProfileID
        }
        return first
    }

    public func select(_ id: String) {
        selectedID = id
        detailMode = .viewing
    }

    public func selected() -> PsmithProfile? {
        guard let id = selectedID else { return nil }
        return profiles.first { $0.id == id }
    }

    public func loadAvailableModels() async {
        // Always re-fetch — providers/models can be added or removed
        // between visits to a picker. The previous early-return on
        // non-empty cache caused stale state when a provider's models
        // were enabled after the first load.
        do {
            let providers = try await client.modelProviders.list()
            let labels = Dictionary(uniqueKeysWithValues: providers.map { ($0.id, $0.label) })
            let types  = Dictionary(uniqueKeysWithValues: providers.map { ($0.id, $0.type) })
            let models = try await withThrowingTaskGroup(of: [PsmithUserModel].self) { group in
                for p in providers {
                    group.addTask { try await self.client.modelProviders.listModels(providerID: p.id) }
                }
                var all: [PsmithUserModel] = []
                for try await batch in group { all.append(contentsOf: batch) }
                return all.sorted { $0.displayName < $1.displayName }
            }
            providerLabels = labels
            providerTypes = types
            providerPresetIDs = Dictionary(uniqueKeysWithValues:
                providers.compactMap { p in p.markPresetID.map { (p.id, $0) } }
            )
            providerDefaultSettings = Dictionary(uniqueKeysWithValues:
                providers.compactMap { p in p.defaultSettings.map { (p.id, $0) } }
            )
            availableModels = models
        } catch {
            // Non-fatal — picker just stays at whatever was loaded last.
        }
    }

    /// Optimistic local toggle of a user model's `favorite` flag — UI updates
    /// instantly, rolls back on error. Mirrors `toggleFavorite(_:)` for profiles.
    /// Server is the source of truth.
    public func toggleModelFavorite(providerID: String, modelID: String) async {
        guard let idx = availableModels.firstIndex(where: { $0.providerID == providerID && $0.modelID == modelID }) else { return }
        let original = availableModels[idx]
        let newValue = !original.favorite
        availableModels[idx] = PsmithUserModel(
            providerID: original.providerID,
            modelID: original.modelID,
            displayName: original.displayName,
            contextWindow: original.contextWindow,
            maxOutputTokens: original.maxOutputTokens,
            pricing: original.pricing,
            knowledgeCutoff: original.knowledgeCutoff,
            modalities: original.modalities,
            capabilities: original.capabilities,
            favorite: newValue,
            defaultSettings: original.defaultSettings,
            constraints: original.constraints,
            metadataSource: original.metadataSource,
            costWarningUSD: original.costWarningUSD
        )
        do {
            _ = try await client.modelProviders.toggleModelFavorite(providerID: providerID, modelID: modelID, favorite: newValue)
        } catch {
            availableModels[idx] = original
            self.error = PsmithError.display(error)
        }
    }

    public func create(_ patch: PsmithProfilePatch) async throws -> PsmithProfile {
        let p = try await client.profiles.create(patch)
        profiles.append(p)
        profiles.sort { $0.name < $1.name }
        return p
    }

    public func update(id: String, patch: PsmithProfilePatch, clearFields: [String] = []) async throws -> PsmithProfile {
        let updated = try await client.profiles.update(id: id, patch: patch, clearFields: clearFields)
        if let idx = profiles.firstIndex(where: { $0.id == id }) {
            profiles[idx] = updated
        }
        if fetched[id] != nil { fetched[id] = updated }
        profiles.sort { $0.name < $1.name }
        return updated
    }

    /// Concise display name walking the parent chain, slash-separated:
    /// `"Profile Name / Parent Name / Grandparent Name"`. Cycle-safe (caps
    /// at 8 hops). Returns just the profile name if no parents.
    public func conciseName(for profile: PsmithProfile) -> String {
        var parts: [String] = [profile.name]
        var current = profile.parentProfileID
        var seen: Set<String> = [profile.id]
        var depth = 0
        while let pid = current, !seen.contains(pid), depth < 8 {
            seen.insert(pid)
            depth += 1
            guard let p = profiles.first(where: { $0.id == pid }) else { break }
            parts.append(p.name)
            current = p.parentProfileID
        }
        return parts.joined(separator: " / ")
    }

    /// Just the parent-chain portion (no leading profile name). Empty when
    /// the profile is standalone. Used by ProfileCard's secondary line.
    public func parentChainName(for profile: PsmithProfile) -> String {
        var parts: [String] = []
        var current = profile.parentProfileID
        var seen: Set<String> = [profile.id]
        var depth = 0
        while let pid = current, !seen.contains(pid), depth < 8 {
            seen.insert(pid)
            depth += 1
            guard let p = profiles.first(where: { $0.id == pid }) else { break }
            parts.append(p.name)
            current = p.parentProfileID
        }
        return parts.joined(separator: " / ")
    }

    /// Sorted view of profiles for pickers: favorites first, then alpha by name.
    public var sortedForPicker: [PsmithProfile] {
        profiles.sorted { lhs, rhs in
            if lhs.favorite != rhs.favorite { return lhs.favorite }
            return lhs.name.localizedCaseInsensitiveCompare(rhs.name) == .orderedAscending
        }
    }

    /// Sets (or clears, with nil) the account's default profile, then
    /// reloads so every row's isDefault reflects the server's answer —
    /// the swap clears one row and sets another, and reconstructing
    /// both locally buys little over the one cheap list call.
    public func setDefault(_ id: String?) async {
        do {
            try await client.profiles.setDefault(profileID: id)
            await load()
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    /// The account's default profile, when one is set and loaded.
    public var defaultProfile: PsmithProfile? {
        profiles.first(where: { $0.isDefault })
    }

    /// Optimistic local toggle of `favorite` so the UI updates instantly;
    /// rolls back on error. Server is the source of truth.
    public func toggleFavorite(_ id: String) async {
        guard let idx = profiles.firstIndex(where: { $0.id == id }) else { return }
        let original = profiles[idx]
        let newValue = !original.favorite
        // Copy-and-flip, not a field-by-field rebuild: the rebuild
        // missed welcomeMessage and requiredModelCapabilities, and the
        // next edit-and-save of that profile cleared its welcome.
        var flipped = original
        flipped.favorite = newValue
        profiles[idx] = flipped
        do {
            var patch = PsmithProfilePatch()
            patch.favorite = newValue
            let updated = try await client.profiles.update(id: id, patch: patch)
            if let i = profiles.firstIndex(where: { $0.id == id }) {
                profiles[i] = updated
            }
        } catch {
            profiles[idx] = original
            self.error = PsmithError.display(error)
        }
    }

    /// True if any other profile lists this one as its parent.
    public func hasChildren(_ id: String) -> Bool {
        profiles.contains { $0.parentProfileID == id }
    }

    // MARK: - Plugins

    /// Loads the server's plugin registry. Sorts the result by display name.
    /// Errors land in `error` (the existing form error surface).
    public func loadPluginTypes() async {
        do {
            let types = try await client.profiles.listPluginTypes()
            pluginTypes = types.sorted { lhs, rhs in
                lhs.displayName.localizedCaseInsensitiveCompare(rhs.displayName) == .orderedAscending
            }
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    /// Per-user, per-plugin global config blobs. Populated by
    /// `loadUserPluginSettings()`; `globalSettings(for:)` returns the
    /// blob (or nil) for one plugin. Replaces and is replaced by
    /// `upsertUserPluginSettings(...)`.
    public var userPluginSettings: [String: PsmithUserPluginSettings] = [:]

    /// Currently-selected plugin name on the Plugin Settings surface;
    /// drives the middle column's highlight + the detail column's form
    /// binding. Nil → empty state.
    public var selectedPluginID: String?

    /// True once `userPluginSettings` reflects the server. Until then
    /// an absent entry means "unknown", not "unconfigured", and an
    /// editor must not seed defaults from it: the next save would
    /// overwrite the real stored config with them.
    public private(set) var userPluginSettingsLoaded = false

    public func loadUserPluginSettings() async {
        do {
            let rows = try await client.profiles.listUserPluginSettings()
            var map: [String: PsmithUserPluginSettings] = [:]
            for row in rows { map[row.pluginName] = row }
            userPluginSettings = map
            userPluginSettingsLoaded = true
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    public func upsertUserPluginSettings(pluginName: String, config: Data) async throws {
        let updated = try await client.profiles.upsertUserPluginSettings(pluginName: pluginName, config: config)
        userPluginSettings[pluginName] = updated
    }

    /// Returns the stored global config for a plugin (or `{}` when the
    /// user hasn't configured it yet).
    public func globalSettings(for pluginName: String) -> PsmithUserPluginSettings {
        userPluginSettings[pluginName] ?? PsmithUserPluginSettings(pluginName: pluginName, config: Data())
    }

    /// Loads the plugin pipeline for one profile and stashes it under
    /// `profilePlugins[id]`.
    public func loadPlugins(forProfileID id: String) async {
        do {
            profilePlugins[id] = try await client.profiles.getProfilePlugins(profileID: id)
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    /// Atomic replace. On success the stored slice for `id` is replaced by
    /// the server-canonical list (with persisted ordinals).
    public func savePlugins(forProfileID id: String, plugins: [PsmithProfilePlugin]) async throws {
        let updated = try await client.profiles.setProfilePlugins(profileID: id, plugins: plugins)
        profilePlugins[id] = updated
    }

    // MARK: - Sharing

    /// Set while an export or import RPC is in flight.
    public var isSharing = false
    /// Result of the most recent export, held so the UI can offer a save or a
    /// copy and show what was withheld.
    public var pendingExport: PsmithProfileExport?
    /// Dry-run result, shown for confirmation before anything is written.
    public var pendingImport: PsmithImportResult?
    /// The bundle behind `pendingImport`, kept so confirming does not require
    /// the user to pick the file again.
    public var pendingImportPayload: Data?
    /// Warnings from a completed import, surfaced until dismissed. An import
    /// succeeds even when things did not resolve, so these are the only place
    /// the user learns what still needs configuring.
    public var importWarnings: [PsmithImportWarning] = []

    public func exportProfile(id: String, preserveChain: Bool = false) async {
        isSharing = true
        defer { isSharing = false }
        do {
            pendingExport = try await client.profiles.exportProfile(id: id, preserveChain: preserveChain)
            error = nil
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    /// Step one of import: resolve against this account and report, without
    /// writing. Lets the user see "missing MCP server" before committing
    /// rather than discovering it afterwards.
    public func previewImport(payload: Data) async {
        isSharing = true
        defer { isSharing = false }
        do {
            pendingImport = try await client.profiles.importProfile(payload: payload, dryRun: true)
            pendingImportPayload = payload
            detailMode = .importing
            error = nil
        } catch {
            pendingImport = nil
            pendingImportPayload = nil
            self.error = PsmithError.display(error)
        }
    }

    /// Step two: actually create the profiles previewed above.
    public func confirmImport() async {
        guard let payload = pendingImportPayload else { return }
        isSharing = true
        defer { isSharing = false }
        do {
            let result = try await client.profiles.importProfile(payload: payload)
            importWarnings = result.warnings
            pendingImport = nil
            pendingImportPayload = nil
            detailMode = .viewing
            error = nil
            await load()
            if let first = result.profiles.first {
                selectedID = first.id
            }
        } catch {
            self.error = PsmithError.display(error)
        }
    }

    public func cancelImport() {
        pendingImport = nil
        pendingImportPayload = nil
        detailMode = .viewing
    }

    public func deleteSelected() async {
        guard let id = selectedID else { return }
        isDeleting = true
        defer { isDeleting = false }
        do {
            try await client.profiles.delete(id: id)
            profiles.removeAll { $0.id == id }
            fetched[id] = nil
            selectedID = profiles.first?.id
            detailMode = .viewing
        } catch {
            self.error = PsmithError.display(error)
        }
    }
}
