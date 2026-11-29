import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI
import SnapshotHarness

/// The behaviours on the "Proposed 27 Nov" boards, driven with real mouse
/// and key events in an offscreen window: the context meter's states, the
/// cost label coming up by itself when the cache lifetime runs out, the
/// cost warning's controls in General and on a model's page, and the
/// inspector's two links. Part of ParityTests so it shares that suite's
/// rig and its one-window-at-a-time ordering.
extension ParityTests {
    // MARK: Rig

    private func costScene(
        tokens: Int32 = 82_140,
        preferences: PsmithUserPreferences = PsmithUserPreferences(contextWarningTokens: 160_000),
        forecast: CostForecast? = nil,
        streaming: Bool = false,
        setup: (inout BoardProbe.Scene) -> Void = { _ in }
    ) async -> BoardProbe.Scene {
        MacE2E.enableAccessibility()
        var s = BoardProbe.scene(size: CGSize(width: 1280, height: 800))
        s.model = SnapshotStubs.makeConversationViewModel(
            conversation: BoardProbe.conversations[1], client: s.rig.app.client, messages: BoardProbe.thread,
            tokenCount: tokens, streamRunID: streaming ? "r" : nil, streamingText: streaming ? "Working on it." : "")
        setup(&s)
        s.rig.mount(BoardProbe.Window(convos: s.convos, model: s.model)
            .environment(\.preferencesPreview, preferences)
            .environment(\.costForecastPreview, forecast))
        await pump(0.3)
        AppDelegate.configure(s.rig.window)
        await pump(1)
        return s
    }

    private func help(_ e: NSObject) -> String { (MacE2E.ax(e, "accessibilityHelp") as? String) ?? "" }

    /// How many of the window's pixels inside `rect` (from its top-left,
    /// in points) are within a few levels of `hex`.
    private func pixels(_ hex: UInt32, in rect: CGRect, of window: NSWindow) -> Int {
        guard let image = LiveProbe.Rig.render(window) else { return 0 }
        let w = image.width, h = image.height
        var data = [UInt8](repeating: 0, count: w * h * 4)
        guard let ctx = CGContext(data: &data, width: w, height: h, bitsPerComponent: 8, bytesPerRow: w * 4,
                                  space: CGColorSpace(name: CGColorSpace.sRGB)!,
                                  bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return 0 }
        ctx.draw(image, in: CGRect(x: 0, y: 0, width: w, height: h))
        let scale = CGFloat(w) / window.contentView!.bounds.width
        let target = [Int((hex >> 16) & 0xFF), Int((hex >> 8) & 0xFF), Int(hex & 0xFF)]
        var n = 0
        for y in max(0, Int(rect.minY * scale))..<min(h, Int(rect.maxY * scale)) {
            for x in max(0, Int(rect.minX * scale))..<min(w, Int(rect.maxX * scale)) {
                let i = (y * w + x) * 4
                if abs(Int(data[i]) - target[0]) <= 10, abs(Int(data[i + 1]) - target[1]) <= 10, abs(Int(data[i + 2]) - target[2]) <= 10 { n += 1 }
            }
        }
        return n
    }

    private static let orange: UInt32 = 0xF2A65A
    private static let red: UInt32 = 0xF08A80

    private func chip(_ w: NSWindow) -> NSObject? {
        element(w) { $0.hasPrefix("Context ") && !$0.contains("size") }
    }

    private func screenText(_ w: NSWindow) -> String {
        LiveProbe.Rig.render(w).map(MacE2E.recognize)?.lowercased() ?? ""
    }

    private func enter(_ text: String, in field: NSTextField, _ w: NSWindow) async throws {
        w.makeFirstResponder(field)
        await pump(0.1)
        let editor = try #require(field.currentEditor() as? NSTextView)
        editor.selectAll(nil)
        editor.insertText(text, replacementRange: editor.selectedRange())
        await pump(0.2)
        await key(w, 36, "\r")
    }

    // MARK: Context meter

    @Test
    func theContextChipIsNeutralBelowNinetyPercentYellowFromNinetyAndRedFromAHundred() async throws {
        let cases: [(tokens: Int32, name: String, value: String, help: String, some: UInt32?, none: UInt32)] = [
            (64_000, "Context 64k", "40% of your warning level",
             "Context: 64,000 tokens, 40% of your warning level. Click for the context inspector, where you can compress.", nil, Self.orange),
            (143_999, "Context 144k", "89% of your warning level",
             "Context: 143,999 tokens, 89% of your warning level. Click for the context inspector, where you can compress.", nil, Self.orange),
            (144_000, "Context 144k", "90% of your warning level",
             "Context is 144,000 tokens, 90% of your warning level. Click for the context inspector, where you can compress.", Self.orange, Self.red),
            (159_999, "Context 160k", "99% of your warning level",
             "Context is 159,999 tokens, 99% of your warning level. Click for the context inspector, where you can compress.", Self.orange, Self.red),
            (160_000, "Context 160k", "past your warning level",
             "Context is 160,000 tokens, past your warning level. Click for the context inspector, where you can compress.", Self.red, Self.orange),
            (174_000, "Context 174k", "past your warning level",
             "Context is 174,000 tokens, past your warning level. Click for the context inspector, where you can compress.", Self.red, Self.orange),
        ]
        for c in cases {
            let s = await costScene(tokens: c.tokens)
            let w = s.rig.window
            let e = try #require(chip(w), "no context chip at \(c.tokens)")
            #expect(MacE2E.name(e) == c.name)
            #expect(MacE2E.value(e) == c.value, "at \(c.tokens)")
            #expect(help(e) == c.help, "at \(c.tokens)")
            let f = try #require(frame(e, in: w))
            if let some = c.some {
                #expect(pixels(some, in: f, of: w) > 40, "the ring and the number take the state colour at \(c.tokens)")
            } else {
                #expect(pixels(Self.red, in: f, of: w) == 0, "neutral at \(c.tokens)")
            }
            #expect(pixels(c.none, in: f, of: w) == 0, "one state colour at a time, at \(c.tokens)")
            // Nothing about the context's size anywhere in the column.
            let said = labels(w).filter { $0.localizedCaseInsensitiveContains("warning level") || $0.hasPrefix("Context is") }
            #expect(said.isEmpty, "context-size text in the window: \(said)")
            w.orderOut(nil)
        }
    }

    @Test
    func withNoWarningLevelTheChipNamesNoShareAndStaysNeutral() async throws {
        let s = await costScene(tokens: 174_000, preferences: PsmithUserPreferences())
        defer { s.rig.window.orderOut(nil) }
        let w = s.rig.window
        let e = try #require(chip(w))
        #expect(help(e) == "Context: 174,000 tokens. Click for the context inspector, where you can compress.")
        let f = try #require(frame(e, in: w))
        #expect(pixels(Self.red, in: f, of: w) == 0 && pixels(Self.orange, in: f, of: w) == 0)
    }

    @Test
    func aClickOnTheContextChipStillOpensTheInspectorOnContext() async throws {
        let s = await costScene(tokens: 149_000) { $0.rig.navigator.inspectorTab = .plugins }
        defer { s.rig.window.orderOut(nil) }
        #expect(!s.rig.navigator.inspectorShown)
        await click(s.rig.window, labeled: "Context 149k")
        #expect(s.rig.navigator.inspectorShown)
        #expect(s.rig.navigator.inspectorTab == .context)
    }

    // MARK: Cost label

    private static let coldLabel = "Cache expired, about $0.94 to send"

    @Test
    func theCostLabelSitsBesideSendWithTheArithmeticAsItsTooltip() async throws {
        let s = await costScene(forecast: CostSnapshots.forecast())
        defer { s.rig.window.orderOut(nil) }
        let w = s.rig.window
        let label = try #require(element(w) { $0 == Self.coldLabel }, "no cost label. Have: \(labels(w))")
        #expect(help(label) == "150,000 input tokens at $6.25 per million (cache write). Warning level $0.50.")
        // What is drawn is the short wording; the sentence is for VoiceOver.
        let text = screenText(w)
        #expect(text.contains("cache expired") && text.contains("about $0.94"), "drawn: \(text)")
        #expect(!text.contains("to send") || text.contains("return to send"))
        // In the composer's bottom row: left of Send, right of the hint.
        let f = try #require(frame(label, in: w))
        let send = try #require(element(w) { $0 == "Send" }.flatMap { frame($0, in: w) })
        #expect(f.maxX <= send.minX && send.minX - f.maxX < 16, "the label ends just left of Send: \(f) vs \(send)")
        #expect(abs(f.midY - send.midY) < 3, "on the send button's line")
        #expect(pixels(Self.orange, in: f, of: w) > 40, "warning-coloured ink")
    }

    @Test
    func theCostLabelWordsAModelChangeAndAWarmSend() async throws {
        var s = await costScene(forecast: CostSnapshots.forecast(reason: .modelChanged))
        #expect(labels(s.rig.window).contains("Model changed, about $0.94 to send"))
        s.rig.window.orderOut(nil)

        let warm = CostSnapshots.forecast(warm: 0.52, cold: 6.16, expires: .distantFuture, input: 984_800, cached: 980_000)
        s = await costScene(forecast: warm)
        defer { s.rig.window.orderOut(nil) }
        let label = try #require(element(s.rig.window) { $0 == "About $0.52 to send" }, "have: \(labels(s.rig.window))")
        #expect(help(label) == "980,000 cached tokens at $0.50 per million and 4,800 new at $6.25. Warning level $0.50.")
    }

    @Test
    func theCostLabelComesUpByItselfWhenTheCacheExpiresAndTheComposerDoesNotMove() async throws {
        // Warm and cheap for the next two seconds, then cold and dear.
        let f = CostSnapshots.forecast(expires: Date().addingTimeInterval(3.5), input: 150_000, cached: 140_000)
        let s = await costScene(forecast: f)
        defer { s.rig.window.orderOut(nil) }
        let w = s.rig.window
        #expect(element(w) { $0 == Self.coldLabel } == nil, "nothing shows while the cache is warm")
        let composer = try #require(find(ComposerNSTextView.self, in: w).first)
        let before = composer.convert(composer.bounds, to: nil)
        let sendBefore = try #require(element(w) { $0 == "Send" }.flatMap { frame($0, in: w) })
        let hintBefore = try #require(element(w) { $0.hasPrefix("Return to send") }.flatMap { frame($0, in: w) })

        // No input from here on: the view's own wake-up brings the label.
        let deadline = Date().addingTimeInterval(8)
        while element(w, where: { $0 == Self.coldLabel }) == nil, Date() < deadline { await pump(0.2) }
        let label = try #require(element(w) { $0 == Self.coldLabel }, "the label never came up after the expiry")
        #expect(Date() >= f.cacheExpiresAt!, "and not before it")
        #expect(help(label) == "150,000 input tokens at $6.25 per million (cache write). Warning level $0.50.")
        #expect(composer.convert(composer.bounds, to: nil) == before, "the composer kept its place and height")
        #expect(element(w) { $0 == "Send" }.flatMap { frame($0, in: w) } == sendBefore, "Send didn't move")
        #expect(element(w) { $0.hasPrefix("Return to send") }.flatMap { frame($0, in: w) } == hintBefore, "nor the hint")
    }

    @Test
    func noCostLabelShowsUnderTheLevelOrWhileAReplyStreams() async throws {
        var s = await costScene(forecast: CostSnapshots.forecast(expires: .distantFuture, input: 150_000, cached: 140_000))
        #expect(!labels(s.rig.window).contains { $0.contains("to send") && $0.contains("$") }, "under the level: \(labels(s.rig.window))")
        s.rig.window.orderOut(nil)

        s = await costScene(forecast: CostSnapshots.forecast(), streaming: true)
        defer { s.rig.window.orderOut(nil) }
        #expect(s.model.isStreaming)
        #expect(!labels(s.rig.window).contains(Self.coldLabel), "the figure describes a history that is about to change")
    }

    // MARK: General

    @MainActor
    final class CostCalls {
        var modes: [PsmithCostWarningMode] = []
        var shares: [Double] = []
        var fixed: [Double] = []
    }

    /// The group over preferences that take each save, as the server does.
    private struct GeneralGroup: View {
        @State var preferences = PsmithUserPreferences()
        let calls: CostCalls
        var body: some View {
            CostWarningSettingsGroup(
                preferences: preferences,
                setMode: { calls.modes.append($0); preferences.costWarningMode = $0 },
                setShare: { calls.shares.append($0); preferences.costWarningSharePercent = $0 },
                setFixed: { calls.fixed.append($0); preferences.costWarningFixedUSD = $0 })
        }
    }

    @Test
    func theShareFieldSavesOnReturnAndRefusesWhatTheServerWould() async throws {
        let calls = CostCalls()
        let w = await host(GeneralGroup(calls: calls).padding(24), size: CGSize(width: 700, height: 320))
        defer { w.orderOut(nil) }
        #expect(labels(w).contains { $0.hasPrefix("Warns when a message’s input is predicted to cost more than 10% of") && $0.hasSuffix("That is $0.50 on a $5 model.") })
        let field = try #require(find(NSTextField.self, in: w) { $0.isEditable }.first)
        #expect(field.stringValue == "10%")

        for bad in ["0", "-5", "1001", "lots", ""] {
            try await enter(bad, in: field, w)
            #expect(labels(w).contains(CostWarningSettingsGroup.shareError), "“\(bad)” is refused in the row")
            #expect(calls.shares.isEmpty, "and not saved")
        }
        try await enter("25", in: field, w)
        #expect(calls.shares == [25])
        #expect(!labels(w).contains(CostWarningSettingsGroup.shareError), "the message goes once the value is good")
        #expect(field.stringValue == "25%")
        #expect(labels(w).contains { $0.contains("more than 25% of") && $0.hasSuffix("That is $1.25 on a $5 model.") }, "the row says what the new share comes to")

        try await enter("12.5%", in: field, w)
        try await enter("1000", in: field, w)
        #expect(calls.shares == [25, 12.5, 1000], "the top of the range is in it")
        #expect(calls.modes.isEmpty && calls.fixed.isEmpty)
    }

    @Test
    func fixedAmountSwapsTheValueRowToDollarsAndRefusesZero() async throws {
        let calls = CostCalls()
        let w = await host(GeneralGroup(calls: calls).padding(24), size: CGSize(width: 700, height: 320))
        defer { w.orderOut(nil) }
        #expect(labels(w).contains("Share") && !labels(w).contains("Amount"))
        await click(w, labeled: "Fixed amount")
        #expect(calls.modes == [.fixed])
        #expect(labels(w).contains("Warns at the same amount on every model."))
        #expect(labels(w).contains("a message") && !labels(w).contains("of input price"))
        let field = try #require(find(NSTextField.self, in: w) { $0.isEditable }.first)
        #expect(field.stringValue == "$0.50", "the field holds the fixed amount, not the share")

        for bad in ["0", "$0", "-1", "free"] {
            try await enter(bad, in: field, w)
            #expect(labels(w).contains(CostWarningSettingsGroup.amountError), "“\(bad)” is refused in the row")
        }
        #expect(calls.fixed.isEmpty)
        try await enter("$1.25", in: field, w)
        #expect(calls.fixed == [1.25])
        #expect(!labels(w).contains(CostWarningSettingsGroup.amountError))

        await click(w, labeled: "Share of input price")
        #expect(calls.modes == [.fixed, .share])
        #expect(field.stringValue == "10%" || find(NSTextField.self, in: w) { $0.isEditable }.first?.stringValue == "10%")
        #expect(calls.shares.isEmpty)
    }

    // MARK: Model page

    private struct ModelGroup: View {
        @State var custom: Bool
        @State var amount: String
        let global: CostThreshold?
        let onChange: (Bool, String) -> Void
        let showGeneral: () -> Void
        var body: some View {
            ModelCostWarningGroup(custom: $custom, amount: $amount, global: global, sharePercent: 10, showGeneral: showGeneral)
                .onChange(of: custom) { _, _ in onChange(custom, amount) }
                .onChange(of: amount) { _, _ in onChange(custom, amount) }
        }
    }

    @Test
    func aModelSetsItsOwnCostWarningAndUseGlobalClearsIt() async throws {
        var state: (custom: Bool, amount: String) = (false, "")
        var general = 0
        let global = CostThreshold.resolve(preferences: PsmithUserPreferences(), modelOverrideUSD: nil, inputPerMillion: 5)
        let w = await host(ModelGroup(custom: false, amount: "", global: global,
                                      onChange: { state = ($0, $1) }, showGeneral: { general += 1 }).padding(24),
                           size: CGSize(width: 780, height: 240))
        defer { w.orderOut(nil) }
        #expect(labels(w).contains("$0.50 · 10% of input price"), "Use global shows the amount in force: \(labels(w))")
        #expect(labels(w).contains("Inherits from General"))
        #expect(find(NSTextField.self, in: w) { $0.isEditable }.isEmpty, "no field until Custom")

        await click(w, labeled: "Custom")
        #expect(state.custom)
        let field = try #require(find(NSTextField.self, in: w) { $0.isEditable }.first, "Custom opens a dollar field in the row")
        #expect(field.stringValue == "$0.50", "starting from the amount in force")
        #expect(labels(w).contains("Set on this model. Global is $0.50 · 10% of input price."))

        w.makeFirstResponder(field)
        await pump(0.1)
        let editor = try #require(field.currentEditor() as? NSTextView)
        editor.selectAll(nil)
        editor.insertText("0", replacementRange: editor.selectedRange())
        await pump(0.4)
        #expect(labels(w).contains(CostWarningSettingsGroup.amountError), "zero is refused in the row")
        editor.selectAll(nil)
        editor.insertText("$0.05", replacementRange: editor.selectedRange())
        await pump(0.4)
        #expect(state.custom && CostWarningText.amount(state.amount) == 0.05)
        #expect(!labels(w).contains(CostWarningSettingsGroup.amountError))

        await click(w, labeled: "Use global")
        #expect(!state.custom, "Use global goes back")
        #expect(labels(w).contains("$0.50 · 10% of input price"))
        #expect(find(NSTextField.self, in: w) { $0.isEditable }.isEmpty)

        await click(w, labeled: "General")
        #expect(general == 1, "the footnote's link leads to General")
    }

    @Test
    func theModelPagesGlobalFigureFollowsTheModeAndSaysWhenThereIsNone() async throws {
        let fixed = PsmithUserPreferences(costWarningMode: .fixed, costWarningFixedUSD: 0.75)
        #expect(CostWarningText.figure(CostThreshold.resolve(preferences: fixed, modelOverrideUSD: nil, inputPerMillion: 5), sharePercent: 10)
            == "$0.75 · fixed amount")
        #expect(CostWarningText.figure(CostThreshold.resolve(preferences: PsmithUserPreferences(), modelOverrideUSD: nil, inputPerMillion: nil), sharePercent: 10)
            == "None · this model has no input price")
        #expect(CostWarningText.source(.model, sharePercent: 10) == "this model")
        #expect(CostWarningText.percent(12.5) == "12.5" && CostWarningText.percent(10) == "10")
        #expect(CostWarningText.share("1000") == 1000 && CostWarningText.share("1000.01") == nil && CostWarningText.share("0") == nil)
        #expect(CostWarningText.amount("$1,250.50") == 1250.5 && CostWarningText.amount("0") == nil && CostWarningText.amount("nan") == nil)
    }

    // MARK: Inspector

    @Test
    func theInspectorsCostWarningIsReadOnlyAndItsLinksOpenTheModelsPageAndGeneral() async throws {
        var opened = 0
        let s = await costScene(forecast: CostSnapshots.forecast(expires: .distantFuture)) {
            $0.rig.navigator.inspectorShown = true
            $0.rig.navigator.inspectorTab = .settings
            $0.rig.navigator.settingsCategory = .usage
        }
        defer { s.rig.window.orderOut(nil) }
        let w = s.rig.window
        s.rig.navigator.openSettingsWindow = { opened += 1 }
        #expect(labels(w).contains { $0.contains("Cost warning") && $0.contains("$0.50") && $0.contains("10% of input price") },
                "the row shows the level and its source: \(labels(w))")
        #expect(labels(w).contains("Set for the model, not for a conversation."))
        // Nothing to type into in the inspector but the composer.
        #expect(find(NSTextField.self, in: w) { $0.isEditable && $0.convert($0.bounds, to: nil).minX > 900 }.isEmpty)

        await click(w, labeled: "Model settings")
        #expect(opened == 1, "the link opens the Settings window")
        #expect(s.rig.navigator.settingsCategory == .models)
        #expect(s.rig.navigator.pendingModelSelection == Navigator.ModelRoute(providerID: "provider-anthropic", modelID: "claude-opus-4-7"))

        await click(w, labeled: "General settings")
        #expect(opened == 2)
        #expect(s.rig.navigator.settingsCategory == .general)
    }

    @Test
    func settingsOpensOnTheModelsPageTheInspectorAskedFor() async throws {
        MacE2E.enableAccessibility()
        let env = SnapshotEnvironment.standard(navMode: .settings)
        env.navigator.settingsCategory = .general
        let providers = SnapshotStubs.makeProvidersModel()
        // A model of the provider already selected: a stub can't fetch
        // another provider's models. The end-to-end suite crosses providers.
        let target = try #require(providers.enabledModels.last { $0.providerID == providers.selectedID })
        let size = CGSize(width: 1052, height: 720)
        let root = PsmithMacEnvironment(app: env.app, convos: env.convos, navigator: env.navigator, windowState: env.windowState) {
            SettingsView(providersModel: providers, profilesModel: SnapshotStubs.makeProfilesModel(),
                         mcpServersModel: SnapshotStubs.makeMCPServersModel())
        }
        let w = KeyedWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.borderless], backing: .buffered, defer: false)
        w.isReleasedWhenClosed = false
        w.contentView = NSHostingView(rootView: root)
        w.setFrameOrigin(NSPoint(x: -10_000, y: -10_000))
        w.orderFront(nil)
        defer { w.orderOut(nil) }
        await pump(0.6)
        #expect(providers.detailMode == .viewing)

        // With Settings already open, as when its window is behind the main one.
        env.navigator.openModelSettings(providerID: target.providerID, modelID: target.modelID)
        let deadline = Date().addingTimeInterval(20)
        while providers.detailMode != .editingModel(target.modelID), Date() < deadline { await pump(0.2) }
        #expect(env.navigator.settingsCategory == .models)
        #expect(providers.detailMode == .editingModel(target.modelID), "the model's page is open")
        #expect(env.navigator.pendingModelSelection == nil, "the request is taken once")
        await pump(0.5)
        #expect(labels(w).contains("Warn above"), "and it carries the cost warning group: \(labels(w))")
    }
}
