import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The plugin fragment renderers (PsmithUI/PluginRenderers) and the panel
/// that hosts them, mounted on their own: what each draws from its props,
/// and where a click on an interactive one goes.
@Suite(.serialized)
@MainActor
struct PluginRendererTests {
    /// What a mounted `FragmentView` was told, in order.
    @MainActor
    final class Heard {
        var actions: [FragmentAction] = []
        var plugin: [(plugin: String, action: String, params: [String: String])] = []
    }

    nonisolated static func fragment(_ component: String, _ json: String, plugin: String? = nil) -> PsmithUIFragment {
        PsmithUIFragment(component: component, props: Data(json.utf8), key: "", plugin: plugin)
    }

    private func mount(_ fragments: [PsmithUIFragment], heard: Heard? = nil, routesPlugins: Bool = true,
                       size: CGSize = CGSize(width: 520, height: 420)) async -> Bench {
        let view: FragmentView
        if let heard {
            view = FragmentView(fragments: fragments, onAction: { heard.actions.append($0) },
                                onPluginAction: routesPlugins ? { heard.plugin.append(($0, $1, $2)) } : nil)
        } else {
            view = FragmentView(fragments: fragments)
        }
        return await BenchWorld().mount(view.padding(16).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading), size: size)
    }

    /// A 40×24 PNG in a temporary directory of its own, for the image
    /// renderers: nothing here loads from the network.
    private static func pngFile(_ name: String, color: NSColor) throws -> URL {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 40, pixelsHigh: 24, bitsPerSample: 8, samplesPerPixel: 4,
                                   hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        color.setFill()
        NSRect(x: 0, y: 0, width: 40, height: 24).fill()
        NSGraphicsContext.restoreGraphicsState()
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-renderer-tests", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let url = dir.appendingPathComponent(name)
        try rep.representation(using: .png, properties: [:])!.write(to: url)
        return url
    }

    // MARK: The action grammar

    @Test
    func theActionGrammarParsesItsFourVerbsAndNothingElse() {
        #expect(FragmentActionParser.parse("compose:Tell me more") == .compose("Tell me more"))
        #expect(FragmentActionParser.parse("send:B") == .send("B"))
        #expect(FragmentActionParser.parse("external:https://example.test/a?b=1") == .external(URL(string: "https://example.test/a?b=1")!))
        #expect(FragmentActionParser.parse("plugin:arm") == .plugin(action: "arm", params: [:]))
        #expect(FragmentActionParser.parse("plugin:arm?id=pack-1&mode=once") == .plugin(action: "arm", params: ["id": "pack-1", "mode": "once"]))
        #expect(FragmentActionParser.parse("plugin:arm?flag") == .plugin(action: "arm", params: ["flag": ""]),
                "a key with no value still arrives")
        #expect(FragmentActionParser.parse("plugin:") == nil, "an action needs a name")
        #expect(FragmentActionParser.parse("plugin:?id=1") == nil)
        #expect(FragmentActionParser.parse("external:") == nil, "an empty URL is no URL")
        #expect(FragmentActionParser.parse("nav:somewhere") == nil)
        #expect(FragmentActionParser.parse("no scheme here") == nil)
        // Only the first colon splits: the rest is the value.
        #expect(FragmentActionParser.parse("compose:a: b") == .compose("a: b"))
    }

    // MARK: card_list

    private static let cards = fragment("card_list", """
        {"items":[
          {"title":"Fractions pack","description":"Halves, thirds and quarters, with worked examples.","badges":["maths","new"],"action":"plugin:arm?id=fractions"},
          {"title":"Kentucky Derby results","description":"The official chart.","url":"https://example.test/derby"},
          {"title":"Already armed"}
        ]}
        """, plugin: "context_packs")

    @Test
    func aCardWithAnActionIsAButtonThatReachesThePluginThatDrewIt() async throws {
        let heard = Heard()
        let bench = await mount([Self.cards], heard: heard)
        defer { bench.close() }
        #expect(bench.has(containing: "Fractions pack"))
        #expect(bench.has(containing: "maths"))
        #expect(bench.has(containing: "Halves, thirds and quarters"))
        bench.snapshot("card-list")

        let card = try #require(bench.control(containing: "Fractions pack"))
        await bench.click(card)
        #expect(heard.plugin.count == 1)
        #expect(heard.plugin.first?.plugin == "context_packs")
        #expect(heard.plugin.first?.action == "arm")
        #expect(heard.plugin.first?.params == ["id": "fractions"])
        #expect(heard.actions.isEmpty, "a routed plugin action doesn't also go to the generic handler")

        // The third card has no action: it reads as text, not a control.
        #expect(bench.control(containing: "Already armed") == nil)
        #expect(bench.has(containing: "Already armed"))
    }

    @Test
    func aCardsLinkButtonHandsItsURLToTheHostAndNeverOpensIt() async throws {
        let heard = Heard()
        let bench = await mount([Self.cards], heard: heard)
        defer { bench.close() }
        // The link is the only control on the second card.
        let buttons = bench.elements().filter { MacE2E.role($0) == "AXButton" }
        let card = try #require(bench.control(containing: "Fractions pack"))
        let link = try #require(buttons.first { $0 !== card && !MacE2E.name($0).contains("Fractions") })
        // A borderless button is an AppKit control: a mouse-down on it waits
        // in its own tracking loop for an up from the app's queue, so it is
        // pressed the way VoiceOver presses it.
        await bench.press(link)
        #expect(heard.actions == [.external(URL(string: "https://example.test/derby")!)])
        #expect(heard.plugin.isEmpty)
    }

    @Test
    func aPluginActionWithNoOwnerOrNoRouterFallsToTheGenericHandler() async throws {
        // No plugin named on the fragment.
        let orphan = Self.fragment("card_list", #"{"items":[{"title":"Orphan card","action":"plugin:arm?id=o"}]}"#)
        let heard = Heard()
        var bench = await mount([orphan], heard: heard)
        await bench.click(try #require(bench.control(containing: "Orphan card")))
        #expect(heard.actions == [.plugin(action: "arm", params: ["id": "o"])])
        #expect(heard.plugin.isEmpty)
        bench.close()

        // An owner, but the host gave no plugin router.
        let unrouted = Heard()
        bench = await mount([Self.cards], heard: unrouted, routesPlugins: false)
        await bench.click(try #require(bench.control(containing: "Fractions pack")))
        #expect(unrouted.actions == [.plugin(action: "arm", params: ["id": "fractions"])])
        bench.close()

        // A non-plugin action on an owned fragment still goes to the generic handler.
        let composing = Self.fragment("card_list", #"{"items":[{"title":"Ask about it","action":"compose:Tell me about fractions"}]}"#, plugin: "context_packs")
        let third = Heard()
        bench = await mount([composing], heard: third)
        await bench.click(try #require(bench.control(containing: "Ask about it")))
        #expect(third.actions == [.compose("Tell me about fractions")])
        #expect(third.plugin.isEmpty)
        bench.close()
    }

    @Test
    func malformedCardPropsDrawNothingInsteadOfFailing() async {
        let bench = await mount([Self.fragment("card_list", #"{"items":"not a list"}"#),
                                 Self.fragment("text", #"{"text":"After the broken card list."}"#)])
        defer { bench.close() }
        #expect(bench.has(containing: "After the broken card list."))
        #expect(bench.elements().filter { MacE2E.role($0) == "AXButton" }.isEmpty)
    }

    // MARK: choice_list

    private static let choices = fragment("choice_list", """
        {"items":[
          {"label":"A. Attack the gate","value":"A","action":"send:A"},
          {"label":"B. Wait for nightfall","value":"B","action":"compose:B"},
          {"label":"C. (not available yet)"},
          {"label":"D. Broken action","action":"teleport:D"}
        ]}
        """)

    @Test
    func aChoiceWithAnActionIsAButtonAndTheRestAreText() async throws {
        let heard = Heard()
        let bench = await mount([Self.choices], heard: heard)
        defer { bench.close() }
        await bench.click("A. Attack the gate")
        await bench.click("B. Wait for nightfall")
        #expect(heard.actions == [.send("A"), .compose("B")])
        #expect(bench.control("C. (not available yet)") == nil)
        #expect(bench.has("C. (not available yet)"))
        #expect(bench.control("D. Broken action") == nil, "an action the client can't parse is not offered")
    }

    @Test
    func withNoHandlerEveryChoiceIsDisplayOnly() async {
        let bench = await mount([Self.choices])
        defer { bench.close() }
        #expect(bench.has("A. Attack the gate"))
        #expect(bench.control("A. Attack the gate") == nil)
        #expect(bench.elements().filter { MacE2E.role($0) == "AXButton" }.isEmpty)
    }

    // MARK: key_value

    @Test
    func keyValueReadsBothPropShapesAndFlattensOddValues() async {
        let wrapped = Self.fragment("key_value", #"{"pairs":[{"key":"Location","value":"Brooklyn"},{"key":"Temperature","value":"62°F"}]}"#)
        var bench = await mount([wrapped])
        #expect(bench.has("Location"))
        #expect(bench.has("Brooklyn"))
        #expect(bench.has("62°F"))
        bench.snapshot("key-value-wrapped")
        bench.close()

        let flat = Self.fragment("key_value", #"{"Build":"green","Tests":412,"Owner":null,"Tags":["mac","ios"]}"#)
        bench = await mount([flat])
        #expect(bench.has("green"))
        #expect(bench.has("412"), "a number shows as its digits")
        #expect(bench.has("Owner"), "a null keeps its key")
        #expect(bench.has(#"["mac","ios"]"#), "a nested value shows as JSON, not as nothing")
        bench.close()

        // Neither shape: an empty list, and the transcript carries on.
        bench = await mount([Self.fragment("key_value", "[1,2,3]"), Self.fragment("key_value", "not json"),
                             Self.fragment("text", #"{"text":"Still here."}"#)])
        #expect(bench.has(containing: "Still here."))
        bench.close()
    }

    // MARK: error, raw_json, unknown, text

    @Test
    func theErrorCalloutShowsItsMessageAndCodeAndFallsBackWhenPropsAreBroken() async {
        var bench = await mount([Self.fragment("error", #"{"message":"Brave Search rate limit exceeded.","code":"429"}"#)])
        #expect(bench.has("Brave Search rate limit exceeded."))
        #expect(bench.has("429"))
        bench.snapshot("error")
        bench.close()

        bench = await mount([Self.fragment("error", #"{"message":"No code here.","code":""}"#)])
        #expect(bench.has("No code here."))
        bench.close()

        bench = await mount([Self.fragment("error", #"{"oops":true}"#)])
        #expect(bench.has("Plugin reported an error."))
        bench.close()
    }

    @Test
    func rawJSONIsPrettyPrintedAndAnUnknownComponentSaysItsName() async {
        var bench = await mount([Self.fragment("raw_json", #"{"a":1}"#)])
        #expect(bench.has("{\n  \"a\" : 1\n}"))
        bench.close()

        // Not JSON at all: shown as it came.
        bench = await mount([Self.fragment("raw_json", "plain words")])
        #expect(bench.has("plain words"))
        bench.close()

        bench = await mount([Self.fragment("sparkline", #"{"points":[1,2,3]}"#)])
        #expect(bench.has("Unknown component: sparkline"))
        #expect(bench.has(containing: "\"points\""))
        bench.snapshot("unknown-component")
        bench.close()
    }

    @Test
    func aTextFragmentRendersItsMarkdownAndAnEmptyOneRendersNothing() async {
        var bench = await mount([Self.fragment("text", #"{"text":"Before the cards, **in bold**."}"#)])
        #expect(bench.has(containing: "Before the cards"))
        bench.close()
        bench = await mount([Self.fragment("text", #"{"text":""}"#), Self.fragment("text", #"{"wrong":1}"#)])
        #expect(bench.labels().isEmpty)
        bench.close()
    }

    // MARK: image, image_grid

    /// The colour drawn at a point from the window's top-left. A loaded
    /// image is not an accessibility element, so its pixels are what a
    /// test can read.
    private func color(_ bench: Bench, at p: CGPoint) -> (r: Int, g: Int, b: Int)? {
        let host = bench.window.contentView!
        host.layoutSubtreeIfNeeded()
        guard let rep = host.bitmapImageRepForCachingDisplay(in: host.bounds) else { return nil }
        host.cacheDisplay(in: host.bounds, to: rep)
        let scale = CGFloat(rep.pixelsWide) / host.bounds.width
        guard let c = rep.colorAt(x: Int(p.x * scale), y: Int(p.y * scale))?.usingColorSpace(.deviceRGB) else { return nil }
        return (Int(c.redComponent * 255), Int(c.greenComponent * 255), Int(c.blueComponent * 255))
    }

    private func near(_ c: (r: Int, g: Int, b: Int)?, _ want: NSColor) -> Bool {
        // Wide: the display's colour matching moves a channel by tens.
        guard let c, let w = want.usingColorSpace(.deviceRGB) else { return false }
        return abs(c.r - Int(w.redComponent * 255)) < 85 && abs(c.g - Int(w.greenComponent * 255)) < 85 && abs(c.b - Int(w.blueComponent * 255)) < 85
    }

    private static let teal = NSColor(deviceRed: 0.1, green: 0.7, blue: 0.75, alpha: 1)
    private static let orange = NSColor(deviceRed: 0.95, green: 0.55, blue: 0.1, alpha: 1)
    private static let purple = NSColor(deviceRed: 0.6, green: 0.2, blue: 0.8, alpha: 1)

    @Test
    func anImageLoadsFromItsURLWithItsCaptionAndShowsItsAltTextWhenItCannot() async throws {
        let good = try Self.pngFile("good.png", color: Self.teal)
        var bench = await mount([Self.fragment("image", #"{"url":"\#(good.absoluteString)","alt":"A teal swatch","caption":"Figure 1: the swatch"}"#)])
        await bench.waitFor("the image never loaded") { near(color(bench, at: CGPoint(x: 260, y: 120)), Self.teal) }
        #expect(bench.has("Figure 1: the swatch"))
        // Scaled to fit the 488pt column: 40×24 becomes 488×293, the caption under it.
        let caption = try #require(bench.elements().first { MacE2E.name($0) == "Figure 1: the swatch" }.flatMap(bench.frame))
        #expect(abs(caption.minY - (16 + 488 * 24 / 40 + 4)) < 3)
        bench.snapshot("image-loaded")
        bench.close()

        let missing = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-renderer-tests/absent-\(UUID().uuidString).png")
        bench = await mount([Self.fragment("image", #"{"url":"\#(missing.absoluteString)","alt":"The chart that went missing"}"#)])
        await bench.waitForLabel("The chart that went missing")
        bench.close()

        // With no alt text the failure line is drawn; see the report for
        // how it reads to VoiceOver.
        bench = await mount([Self.fragment("image", #"{"url":"\#(missing.absoluteString)"}"#)])
        await bench.waitFor("the failure line never showed") { bench.elements().contains { MacE2E.role($0) == "AXStaticText" } }
        bench.close()

        // No URL in the props: nothing is drawn.
        bench = await mount([Self.fragment("image", #"{"alt":"nothing to load"}"#)])
        #expect(bench.labels().isEmpty)
        #expect(!bench.elements().contains { MacE2E.role($0) == "AXStaticText" })
        bench.close()
    }

    @Test
    func anImageGridLaysItsImagesOutSideBySide() async throws {
        let a = try Self.pngFile("grid-a.png", color: Self.orange)
        let b = try Self.pngFile("grid-b.png", color: Self.purple)
        let bench = await mount([Self.fragment("image_grid", #"{"items":[{"url":"\#(a.absoluteString)","alt":"Orange"},{"url":"\#(b.absoluteString)","alt":"Purple"}]}"#)])
        defer { bench.close() }
        // 488pt of column holds three 140pt-minimum cells with 6pt gaps:
        // each is (488 - 12) / 3 wide, so the two images share the first row.
        let cell = (488.0 - 12) / 3
        let first = CGPoint(x: 16 + cell / 2, y: 16 + 50), second = CGPoint(x: 16 + cell + 6 + cell / 2, y: 16 + 50)
        await bench.waitFor("the grid never loaded") { near(color(bench, at: first), Self.orange) && near(color(bench, at: second), Self.purple) }
        #expect(!near(color(bench, at: CGPoint(x: 16 + 2 * (cell + 6) + cell / 2, y: 16 + 50)), Self.orange), "the third cell is empty")
        bench.snapshot("image-grid")
    }

    // MARK: Plugin panel

    nonisolated private static func proto(_ f: PsmithUIFragment) -> Psmith_V1_UIFragment {
        var p = Psmith_V1_UIFragment()
        p.component = f.component
        p.props = f.props
        p.key = f.key
        return p
    }

    private func mountPanel(_ backend: FakeBackend, subtitle: String = "Packs add reference material to the next message.",
                            composed: Locked<[String]> = Locked([])) async -> Bench {
        let world = BenchWorld(backend: backend)
        let panel = PluginPanelSheet(pluginName: "context_packs",
                                     panel: PsmithPluginPanel(title: "Context packs", sfSymbol: "shippingbox", subtitle: subtitle),
                                     conversationID: "conv-1", client: world.app.client) { composed.value.append($0) }
        return await world.mount(panel, size: CGSize(width: 520, height: 420))
    }

    nonisolated private static let panelPacks = fragment("card_list", """
        {"items":[{"title":"Fractions pack","description":"Not armed.","action":"plugin:arm?id=fractions"},
                  {"title":"Ask for a new pack","action":"compose:Make me a pack about decimals"}]}
        """)
    nonisolated private static let panelArmed = fragment("card_list", """
        {"items":[{"title":"Fractions pack","description":"Armed for the next message.","badges":["armed"]}]}
        """)

    @Test
    func thePanelLoadsItsFragmentsAndAPluginActionRedrawsItFromTheAnswer() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var loaded = Psmith_V1_GetPluginPanelResponse()
        loaded.fragments = [Self.proto(Self.panelPacks)]
        backend.stub("ConversationsService/GetPluginPanel", loaded)
        var after = Psmith_V1_InvokePluginActionResponse()
        after.fragments = [Self.proto(Self.panelArmed)]
        backend.stub("ConversationsService/InvokePluginAction", after)

        let bench = await mountPanel(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Not armed.")
        #expect(bench.has("Packs add reference material to the next message."))
        let asked = try #require(backend.requests("ConversationsService/GetPluginPanel", as: Psmith_V1_GetPluginPanelRequest.self).first)
        #expect(asked.conversationID == "conv-1")
        #expect(asked.pluginName == "context_packs")
        bench.snapshot("panel-loaded")

        await bench.click(try #require(bench.control(containing: "Fractions pack")))
        await bench.waitForLabel(containing: "Armed for the next message.")
        let sent = try #require(backend.requests("ConversationsService/InvokePluginAction", as: Psmith_V1_InvokePluginActionRequest.self).first)
        #expect(sent.conversationID == "conv-1")
        #expect(sent.pluginName == "context_packs")
        #expect(sent.action == "arm")
        #expect(sent.params == ["id": "fractions"])
        #expect(!bench.has(containing: "Ask for a new pack"), "the panel is what the plugin answered, not the old one")
    }

    @Test
    func aComposeActionInThePanelGoesToTheComposer() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var loaded = Psmith_V1_GetPluginPanelResponse()
        loaded.fragments = [Self.proto(Self.panelPacks)]
        backend.stub("ConversationsService/GetPluginPanel", loaded)
        let composed = Locked<[String]>([])
        let bench = await mountPanel(backend, composed: composed)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Ask for a new pack")
        await bench.click(try #require(bench.control(containing: "Ask for a new pack")))
        #expect(composed.value == ["Make me a pack about decimals"])
        #expect(backend.count("ConversationsService/InvokePluginAction") == 0)
    }

    @Test
    func anEmptyPanelSaysSoAndAFailedLoadShowsTheServersWords() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var bench = await mountPanel(backend, subtitle: "")
        await bench.waitForLabel("Nothing here yet.")
        #expect(!bench.has("Packs add reference material to the next message."), "no subtitle, no line for it")
        bench.close()

        backend.fail("ConversationsService/GetPluginPanel", code: "failed_precondition", "context_packs is not enabled here")
        bench = await mountPanel(backend)
        await bench.waitForLabel(containing: "context_packs is not enabled here")
        #expect(bench.has("Nothing here yet."))
        bench.close()
    }

    @Test
    func aFailedActionKeepsThePanelReadableUnderTheError() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        var loaded = Psmith_V1_GetPluginPanelResponse()
        loaded.fragments = [Self.proto(Self.panelPacks)]
        backend.stub("ConversationsService/GetPluginPanel", loaded)
        backend.fail("ConversationsService/InvokePluginAction", code: "internal", "the pack store is locked")
        let bench = await mountPanel(backend)
        defer { bench.close() }
        await bench.waitForLabel(containing: "Not armed.")
        await bench.click(try #require(bench.control(containing: "Fractions pack")))
        await bench.waitForLabel(containing: "the pack store is locked")
        #expect(bench.has(containing: "Not armed."), "the cards the user was reading stay")
        bench.snapshot("panel-action-failed")
    }
}
