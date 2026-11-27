import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import SnapshotHarness

/// The Models pane's sign-in boards: adding ChatGPT and OpenRouter, the
/// wait for the browser, a refused sign-in, and a ChatGPT provider's
/// Connection tab signed in, signed out and about to disconnect.
@MainActor
struct ProviderSignInSnapshots {
    private let size: [(label: String, size: CGSize)] = [("window", CGSize(width: 1052, height: 712))]

    static let chatGPT = PsmithProviderTemplate(
        catalogProviderID: "chatgpt", name: "ChatGPT", driverType: "openai-compatible",
        apiBase: "https://api.openai.com/v1", presetID: "chatgpt", logoSlug: "openai",
        signIn: "chatgpt", signInOnly: true)

    static let openRouter = PsmithProviderTemplate(
        catalogProviderID: "openrouter", name: "OpenRouter", driverType: "openai-compatible",
        apiBase: "https://openrouter.ai/api/v1", envKey: "OPENROUTER_API_KEY", presetID: "openrouter",
        logoSlug: "openrouter", signIn: "openrouter")

    static var templates: [PsmithProviderTemplate] {
        SnapshotFixtures.providerTemplates().filter { $0.id != "openrouter" } + [chatGPT, openRouter]
    }

    static func planProvider(needsSignIn: Bool) -> PsmithUserModelProvider {
        PsmithUserModelProvider(
            id: "provider-chatgpt", type: "openai-compatible", label: "ChatGPT",
            createdAt: SnapshotFixtures.referenceDate, updatedAt: SnapshotFixtures.referenceDate,
            baseURL: "https://api.openai.com/v1", presetID: "chatgpt",
            signIn: PsmithProviderSignIn(kind: "chatgpt", accountEmail: "pat@example.com", needsSignIn: needsSignIn))
    }

    private func adding(_ template: PsmithProviderTemplate) -> ProvidersViewModel {
        let providers = SnapshotStubs.makeProvidersModel(templates: Self.templates)
        providers.startAddingWithPreset(template)
        return providers
    }

    private func plan(needsSignIn: Bool) -> ProvidersViewModel {
        SnapshotStubs.makeProvidersModel(
            providers: SnapshotFixtures.providers() + [Self.planProvider(needsSignIn: needsSignIn)],
            enabledModels: [], selectedID: "provider-chatgpt", templates: Self.templates)
    }

    private func settings(
        _ providers: ProvidersViewModel,
        tab: SettingsProviderTab = .models,
        signIn: ProviderSignInDisplay? = nil
    ) -> some View {
        let env = SnapshotEnvironment.standard(navMode: .settings)
        env.navigator.settingsCategory = .models
        env.navigator.settingsProviderTab = tab
        return PsmithMacEnvironment(
            app: env.app, convos: env.convos,
            navigator: env.navigator, windowState: env.windowState
        ) {
            SettingsView(
                providersModel: providers,
                profilesModel: SnapshotStubs.makeProfilesModel(),
                mcpServersModel: SnapshotStubs.makeMCPServersModel()
            )
            .environment(\.providerSignInPreview, signIn)
        }
    }

    private let authorize = URL(string: "http://127.0.0.1:1/chatgpt/authorize")!

    /// Board ModelsAddChatGPT: no key form, the limits, Cancel alone.
    @Test
    func addChatGPT() {
        assertViewSnapshots(settings(adding(Self.chatGPT)), sizes: size)
    }

    /// Board ModelsAddOpenRouter: the sign-in card over the key form.
    @Test
    func addOpenRouter() {
        assertViewSnapshots(settings(adding(Self.openRouter)), sizes: size)
    }

    /// Board ModelsSignInWaiting: the waiting row in the button's place.
    @Test
    func addChatGPTWaiting() {
        let signIn = ProviderSignInDisplay(state: .waiting(authorizeURL: authorize), kind: .chatGPT)
        assertViewSnapshots(settings(adding(Self.chatGPT), signIn: signIn), sizes: size)
    }

    /// Board ModelsSignInWaiting, lower half: the refusal in the waiting
    /// row's place.
    @Test
    func addChatGPTFailed() {
        let signIn = ProviderSignInDisplay(
            state: .failed("ChatGPT signed you in but didn't grant plan usage. This account or plan may not be eligible."),
            kind: .chatGPT)
        assertViewSnapshots(settings(adding(Self.chatGPT), signIn: signIn), sizes: size)
    }

    /// Another tile's sign-in is not this tile's: OpenRouter keeps its button.
    @Test
    func addOpenRouterWhileChatGPTWaits() {
        let signIn = ProviderSignInDisplay(state: .waiting(authorizeURL: authorize), kind: .chatGPT)
        assertViewSnapshots(settings(adding(Self.openRouter), signIn: signIn), sizes: size)
    }

    /// Board ModelsChatGPT, with the Sign-in group on Connection.
    @Test
    func planConnectionSignedIn() {
        assertViewSnapshots(settings(plan(needsSignIn: false), tab: .connection), sizes: size)
    }

    /// Board ModelsChatGPTSignedOut: the notice, the header state, the
    /// orange list dot.
    @Test
    func planConnectionSignedOut() {
        assertViewSnapshots(settings(plan(needsSignIn: true), tab: .connection), sizes: size)
    }

    /// The notice shows on the Models tab too.
    @Test
    func planModelsSignedOut() {
        assertViewSnapshots(settings(plan(needsSignIn: true), tab: .models), sizes: size)
    }

    /// Signing in again from the provider's page: the waiting row takes
    /// the notice's place.
    @Test
    func planSignInAgainWaiting() {
        let signIn = ProviderSignInDisplay(state: .waiting(authorizeURL: authorize), kind: .chatGPT, providerID: "provider-chatgpt")
        assertViewSnapshots(settings(plan(needsSignIn: true), tab: .connection, signIn: signIn), sizes: size)
    }

    /// Board ModelsChatGPTSignedOut: Disconnect confirms in the buttons' row.
    /// The press is a real one, through the accessibility tree.
    @Test
    func planDisconnectConfirm() {
        MacE2E.enableAccessibility()
        var pressed = false
        assertViewSnapshots(settings(plan(needsSignIn: true), tab: .connection), sizes: size, afterLayout: {
            pressed = Self.press("Disconnect")
        })
        #expect(pressed, "no Disconnect button to press")
    }

    /// Presses the control named `label` in the snapshot's offscreen window.
    private static func press(_ label: String) -> Bool {
        guard let root = NSApp.windows.last(where: { $0.styleMask == [.borderless] && $0.frame.origin.x == -10_000 })?.contentView else { return false }
        var seen = Set<ObjectIdentifier>()
        func find(_ node: NSObject, _ depth: Int) -> NSObject? {
            guard depth < 90, seen.insert(ObjectIdentifier(node)).inserted else { return nil }
            if MacE2E.name(node) == label, MacE2E.role(node) == "AXButton" { return node }
            for child in MacE2E.children(node) {
                if let hit = find(child, depth + 1) { return hit }
            }
            return nil
        }
        guard let button = find(root, 0) else { return false }
        _ = button.perform(NSSelectorFromString("accessibilityPerformPress"))
        return true
    }
}
