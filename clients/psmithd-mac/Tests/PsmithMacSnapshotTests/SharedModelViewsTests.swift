import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// PsmithUI's model, probe, theme and version views, hosted on their own:
/// what each shows for a state and what a click hands back.
///
/// `ModelMetaStrip` is a button that opens a popover, so nothing here
/// clicks it; rows are clicked at their trailing edge, clear of it.
@Suite(.serialized)
@MainActor
struct SharedModelViewsTests {
    private static func model(
        _ provider: String, _ id: String, _ name: String, context: Int32? = nil, output: Double? = nil, cutoff: String? = nil,
        caps: PsmithModelCapabilities? = nil
    ) -> PsmithUserModel {
        PsmithUserModel(
            providerID: provider, modelID: id, displayName: name, contextWindow: context, maxOutputTokens: nil,
            pricing: output.map { PsmithModelPricing(inputPerMillion: $0 / 5, outputPerMillion: $0, cacheReadPerMillion: 0.3, cacheWritePerMillion: 3.75) },
            knowledgeCutoff: cutoff, modalities: ["text"], capabilities: caps, favorite: false)
    }

    private static let all = PsmithModelCapabilities(streaming: true, thinking: true, toolUse: true, vision: true, promptCaching: true)
    private static let plain = PsmithModelCapabilities(streaming: true, thinking: false, toolUse: false, vision: false, promptCaching: false)

    private static let models: [PsmithUserModel] = [
        model("p-b", "gpt-5", "GPT-5", context: 400_000, output: 10, caps: plain),
        model("p-a", "claude-sonnet", "Claude Sonnet", context: 200_000, output: 15, cutoff: "2025-03", caps: all),
        model("p-a", "claude-haiku", "Claude Haiku", context: 900, output: 1.25, caps: plain),
        model("p-a", "claude-opus", "Claude Opus", context: 1_000_000, output: 75, caps: all),
        model("p-c", "mystery", "Mystery"),
    ]

    private final class Picks {
        var selected: [String] = []
        var unset = 0
    }

    private func picker(_ picks: Picks, models: [PsmithUserModel] = models, selected: (String, String)? = ("p-a", "claude-sonnet"),
                        unset: Bool = false, required: PsmithModelCapabilities? = nil, notice: String? = nil) -> some View {
        ScrollView {
            ModelPickerList(
                models: models,
                providerLabels: ["p-a": "Anthropic", "p-b": "OpenAI"],
                providerTypes: ["p-a": "anthropic", "p-b": "openai-compatible", "p-c": "openai-compatible"],
                providerPresetIDs: ["p-b": "openai"],
                selectedProviderID: selected?.0, selectedModelID: selected?.1,
                onUnset: unset ? { picks.unset += 1 } : nil,
                unsetDescription: unset ? "Use the parent profile's model." : nil,
                requiredCapabilities: required, notice: notice,
                onSelect: { picks.selected.append("\($0)/\($1)") }
            )
            .padding(16)
        }
        .environment(\.theme, .slate)
        .background(SK.window)
    }

    // MARK: ModelPickerList

    @Test
    func thePickerGroupsModelsByProviderAndAClickPicksOne() async throws {
        let picks = Picks()
        let bench = await Bench.mount(picker(picks), size: CGSize(width: 560, height: 620))
        defer { bench.close() }
        // Providers by label, an unlabelled one by its id; models by name.
        let headers = bench.labels().filter { ["Anthropic", "OpenAI", "p-c"].contains($0) }
        #expect(headers == ["Anthropic", "OpenAI", "p-c"])
        let names = bench.labels().filter { $0.hasPrefix("Claude") || $0 == "GPT-5" || $0 == "Mystery" }
        #expect(names.map { $0.components(separatedBy: ",")[0] }.filter { !$0.isEmpty }.prefix(3).elementsEqual(["Claude Haiku", "Claude Opus", "Claude Sonnet"]),
                "rows out of order: \(names)")

        let opus = try #require(bench.control(containing: "Claude Opus"))
        await bench.settingsClickTrailing(opus)
        let gpt = try #require(bench.control(containing: "GPT-5"))
        await bench.settingsClickTrailing(gpt)
        #expect(picks.selected == ["p-a/claude-opus", "p-b/gpt-5"])
        #expect(picks.unset == 0)
        #expect(!bench.has(containing: "Unset"), "the conversation picker always has a model")
        bench.snapshot("picker")
    }

    @Test
    func unsetRowAndTheNoticeShowWhenTheCallerAsksForThem() async throws {
        let picks = Picks()
        let bench = await Bench.mount(
            picker(picks, selected: nil, unset: true, notice: "Only this profile's provider is offered."),
            size: CGSize(width: 560, height: 700))
        defer { bench.close() }
        #expect(bench.has(containing: "Only this profile's provider is offered."))
        #expect(bench.has(containing: "Use the parent profile's model."))
        let unset = try #require(bench.control(containing: "Unset — inherit"))
        await bench.settingsClickTrailing(unset)
        #expect(picks.unset == 1)
        #expect(picks.selected.isEmpty)
        bench.snapshot("picker-unset")
    }

    @Test
    func aModelMissingWhatTheProfileNeedsIsListedButCannotBePicked() async throws {
        let picks = Picks()
        let needs = PsmithModelCapabilities(streaming: false, thinking: false, toolUse: true, vision: true, promptCaching: false)
        let bench = await Bench.mount(picker(picks, required: needs), size: CGSize(width: 560, height: 620))
        defer { bench.close() }
        #expect(bench.labels().filter { $0.contains("Needs: tool_use, vision") }.count == 3, "Haiku, GPT-5 and the one with no capabilities at all")
        let haiku = try #require(bench.control(containing: "Claude Haiku"))
        #expect(!Bench.isEnabled(haiku))
        await bench.settingsClickTrailing(haiku)
        #expect(picks.selected.isEmpty, "a model the profile can't drive was picked")
        let opus = try #require(bench.control(containing: "Claude Opus"))
        #expect(Bench.isEnabled(opus))
        await bench.settingsClickTrailing(opus)
        #expect(picks.selected == ["p-a/claude-opus"])
        bench.snapshot("picker-needs")
    }

    @Test
    func withNoModelsThePickerSaysWhereToAddSome() async throws {
        let bench = await Bench.mount(picker(Picks(), models: []), size: CGSize(width: 560, height: 300))
        defer { bench.close() }
        #expect(bench.has(containing: "No models available"))
        #expect(bench.has(containing: "Configure a provider in Settings to enable models."))
    }

    // MARK: ModelMetaStrip

    @Test
    func thePriceBucketFollowsTheOutputPrice() {
        func bucket(_ output: Double?) -> String? {
            costBucket(PsmithModelPricing(inputPerMillion: 1, outputPerMillion: output, cacheReadPerMillion: nil, cacheWritePerMillion: nil))
        }
        #expect(costBucket(nil) == nil)
        #expect(bucket(nil) == nil)
        #expect(bucket(0) == nil, "free is not cheap, it is unknown")
        #expect(bucket(2.99) == "$")
        #expect(bucket(3) == "$$")
        #expect(bucket(14.99) == "$$")
        #expect(bucket(15) == "$$$")
        #expect(bucket(50) == "$$$$")
    }

    @Test
    func aModelsSnapshotCarriesWhatItsRowKnows() {
        let enabled = Self.models[1].metaSnapshot(providerLabel: "Anthropic")
        #expect(enabled.displayName == "Claude Sonnet" && enabled.modelID == "claude-sonnet" && enabled.providerLabel == "Anthropic")
        #expect(enabled.contextWindow == 200_000 && enabled.knowledgeCutoff == "2025-03" && enabled.modalities == ["text"])
        #expect(enabled.pricing?.outputPerMillion == 15 && enabled.capabilities == Self.all)

        let listed = PsmithDiscoveredModel(
            modelID: "claude-new", displayName: "Claude New", contextWindow: 300_000,
            pricing: PsmithModelPricing(inputPerMillion: 3, outputPerMillion: 15, cacheReadPerMillion: nil, cacheWritePerMillion: nil),
            capabilities: PsmithModelCapabilities(streaming: true, thinking: false, toolUse: false, vision: true, promptCaching: false),
            alreadyEnabled: false
        ).metaSnapshot(providerLabel: nil)
        #expect(listed.displayName == "Claude New" && listed.providerLabel == nil)
        #expect(listed.contextWindow == 300_000 && listed.pricing?.inputPerMillion == 3)
        #expect(listed.capabilities?.vision == true)
        // A listing row is only what's needed to decide whether to turn it on.
        #expect(listed.maxOutputTokens == nil && listed.knowledgeCutoff == nil && listed.modalities.isEmpty)
    }

    @Test
    func theStripShowsOnlyTheChipsItHasFactsFor() async throws {
        let bare = ModelMetaSnapshot(displayName: "Bare", modelID: "bare", providerLabel: nil, contextWindow: nil, maxOutputTokens: nil,
                                     pricing: nil, knowledgeCutoff: "", modalities: [], capabilities: nil)
        let view = VStack(alignment: .leading, spacing: 12) {
            ModelMetaStrip(snapshot: Self.models[1].metaSnapshot(providerLabel: "Anthropic"))
            ModelMetaStrip(snapshot: Self.models[2].metaSnapshot(providerLabel: "Anthropic"))
            ModelMetaStrip(snapshot: bare)
        }
        .padding(16)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .background(SK.window)
        let bench = await Bench.mount(view, size: CGSize(width: 420, height: 140))
        defer { bench.close() }
        let chips = bench.labels()
        #expect(chips.contains { $0.contains("200K") } && chips.contains { $0.contains("2025-03") } && chips.contains { $0.contains("$$$") })
        #expect(chips.contains { $0.contains("900") })
        #expect(!chips.contains { $0.contains("Bare") }, "a strip with no facts has nothing to say")
        bench.snapshot("strips")
    }

    // MARK: CapabilityProbeView

    private final class Probes { var applied: [Bool] = [] }

    private func probe(_ status: CapabilityProbeStatus, _ probes: Probes) -> some View {
        CapabilityProbeView(status: status) { probes.applied.append($0) }
            .padding(16)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .environment(\.theme, .slate)
            .background(SK.window)
    }

    @Test
    func theProbeExplainsItselfUntilItIsRun() async throws {
        let probes = Probes()
        let bench = await Bench.mount(probe(.idle, probes), size: CGSize(width: 420, height: 140))
        defer { bench.close() }
        #expect(bench.has(containing: "Runs a handful of tiny requests"))
        // A borderless button is AppKit's own and tracks the mouse in a
        // loop of its own, so it is pressed the way VoiceOver presses it.
        await bench.press("Probe")
        #expect(probes.applied == [false], "the first run only looks")
        #expect(!bench.has("Apply"))
    }

    @Test
    func whileProbingTheButtonWaitsAndAFailureShowsItsMessage() async throws {
        let probes = Probes()
        let busy = await Bench.mount(probe(.probing, probes), size: CGSize(width: 420, height: 140))
        #expect(busy.has("Probing…"))
        #expect(!busy.isEnabled("Probe"))
        await busy.press("Probe")
        #expect(probes.applied.isEmpty, "a second probe started on top of the first")
        busy.close()

        let failed = await Bench.mount(probe(.failure("The provider timed out."), probes), size: CGSize(width: 420, height: 140))
        defer { failed.close() }
        #expect(failed.has(containing: "The provider timed out."))
        #expect(failed.isEnabled("Probe"))
    }

    @Test
    func resultsListEachOutcomeAndApplyTurnsOnWhatWasFound() async throws {
        let probes = Probes()
        let found = PsmithCapabilityProbe(
            results: [
                PsmithCapabilityProbeResult(capability: "vision", outcome: .supported, detail: "Described the test image.", latencyMs: 812),
                PsmithCapabilityProbeResult(capability: "tool_use", outcome: .unsupported, detail: "The provider rejected tools.", latencyMs: 95),
                PsmithCapabilityProbeResult(capability: "thinking", outcome: .inconclusive, detail: "", latencyMs: 0),
                PsmithCapabilityProbeResult(capability: "prompt_caching", outcome: .skipped, detail: "Not offered by this driver.", latencyMs: 0),
            ],
            capabilities: Self.plain, enabled: ["vision"], contradicted: ["tool_use"])
        let bench = await Bench.mount(probe(.done(found), probes), size: CGSize(width: 420, height: 320))
        defer { bench.close() }
        for text in ["Vision", "Described the test image.", "812ms", "Tool Use", "95ms", "Thinking", "Prompt Caching", "Not offered by this driver."] {
            #expect(bench.has(containing: text), "missing “\(text)”")
        }
        #expect(!bench.has(containing: "0ms"), "a probe that didn't run has no time to show")
        #expect(bench.has(containing: "Would enable: vision"))
        #expect(bench.has(containing: "This model refused: tool_use. Left switched on"))
        await bench.press("Apply")
        await bench.press("Probe")
        #expect(probes.applied == [true, false])
        bench.snapshot("probe-results")

        let nothing = PsmithCapabilityProbe(results: found.results, capabilities: Self.all, enabled: [], contradicted: [])
        let none = await Bench.mount(probe(.done(nothing), probes), size: CGSize(width: 420, height: 320))
        defer { none.close() }
        #expect(none.has("Nothing new to enable."))
        #expect(!none.has("Apply"))
        #expect(!none.has(containing: "This model refused"))
    }

    // MARK: ThemeCard

    @Test
    func aThemeCardShowsItsPaletteAndAClickChoosesIt() async throws {
        final class Chosen { var ids: [String] = [] }
        let chosen = Chosen()
        let view = HStack(alignment: .top, spacing: 12) {
            ThemeCard(theme: .sage, isSelected: true) { chosen.ids.append("sage") }
            ThemeCard(theme: .clay, isSelected: false) { chosen.ids.append("clay") }
        }
        .padding(16)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .background(SK.window)
        let bench = await Bench.mount(view, size: CGSize(width: 620, height: 260))
        defer { bench.close() }
        #expect(bench.has(containing: Theme.sage.name) && bench.has(containing: Theme.clay.name))
        #expect(bench.has(containing: Theme.sage.blurb))
        for swatch in ["accent", "bubble", "highlight", "chrome"] {
            #expect(bench.has(containing: swatch), "no \(swatch) swatch")
        }
        await bench.click(try #require(bench.control(containing: Theme.clay.name)))
        await bench.click(try #require(bench.control(containing: Theme.sage.name)))
        #expect(chosen.ids == ["clay", "sage"])
        bench.snapshot("theme-cards")
    }

    // MARK: VersionFooter

    @Test
    func theFooterNamesTheAppBuildAndTheServersVersion() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        SettingsAuthFixtures.serve(backend, version: "9f3c2ab")
        let app = AppModel(host: backend.url, tokenStore: InMemoryTokenStore(), authState: AuthState())
        let size = CGSize(width: 420, height: 60)
        let bench = await Bench.mount(VersionFooter(auth: app.client.auth), size: size)
        await bench.waitForLabel("Psmith \(BuildInfo.commit) · Server 9f3c2ab")
        bench.close()

        backend.clear("AuthService/Probe")
        let dev = await Bench.mount(VersionFooter(auth: app.client.auth), size: size)
        await dev.waitForLabel("Psmith \(BuildInfo.commit) · Server dev")
        dev.close()

        backend.fail("AuthService/Probe", code: "unavailable", "connection refused")
        let down = await Bench.mount(VersionFooter(auth: app.client.auth), size: size)
        await down.waitForLabel("Psmith \(BuildInfo.commit) · Server unreachable")
        down.close()
    }

    // MARK: ProviderLogo

    @Test
    func aProvidersMarkComesFromItsDriverAndPreset() {
        #expect(ProviderLogo.slug(type: "anthropic", presetID: nil) == "anthropic")
        #expect(ProviderLogo.slug(type: "google", presetID: "ignored") == "google")
        #expect(ProviderLogo.slug(type: "openai-compatible", presetID: "groq") == "groq")
        #expect(ProviderLogo.slug(type: "openai-compatible", presetID: "chatgpt") == "openai", "ChatGPT wears OpenAI's mark")
        #expect(ProviderLogo.slug(type: "openai-compatible", presetID: nil) == nil)
        #expect(ProviderLogo.slug(type: "harness", presetID: "groq") == nil)
        #expect(ProviderLogo.slug(type: nil, presetID: nil) == nil)

        #expect(ProviderLogo.hasMark("anthropic"))
        #expect(!ProviderLogo.hasMark("no-such-provider"))
        #expect(!ProviderLogo.hasMark(""))
        #expect(!ProviderLogo.hasMark(nil))
    }

    @Test
    func theMenuCopyOfAMarkIsSixteenPointsAndKeptForNextTime() throws {
        let mark = try #require(ProviderLogo.menuNSImage("anthropic"))
        #expect(mark.size == NSSize(width: 16, height: 16))
        #expect(mark.isTemplate, "a one-color mark takes the menu's text color")
        #expect(ProviderLogo.menuNSImage("anthropic") === mark)
        #expect(ProviderLogo.menuImage("anthropic") != nil)
        #expect(ProviderLogo.menuNSImage("no-such-provider") == nil)
        #expect(ProviderLogo.menuImage(nil) == nil)
    }

    @Test
    func aKnownMarkIsDrawnAndAnUnknownOneFallsBackToTheGlobe() async throws {
        let view = HStack(spacing: 16) {
            ProviderLogo(slug: "anthropic", size: 32)
            ProviderLogo(slug: "openai")
            ProviderLogo(slug: "no-such-provider", size: 32)
            ProviderLogo(slug: nil)
        }
        .foregroundStyle(.white)
        .padding(16)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .background(SK.window)
        let bench = await Bench.mount(view, size: CGSize(width: 220, height: 64))
        defer { bench.close() }
        #expect(bench.labels().filter { $0 == "Globe" }.count == 2, "the two without a mark: \(bench.labels())")
        bench.snapshot("logos")
    }
}
