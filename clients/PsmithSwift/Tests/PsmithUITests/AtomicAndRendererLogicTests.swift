import Foundation
import MarkdownUI
import SwiftUI
import Testing
@testable import PsmithKit
@testable import PsmithUI

/// Plugin renderer props, markdown preparation, and the small stores.
@Suite("Atomic and renderer logic", .serialized)
@MainActor
struct AtomicAndRendererLogicTests {

    func fragment(_ component: String, _ json: String, plugin: String? = nil) -> PsmithUIFragment {
        PsmithUIFragment(component: component, props: Data(json.utf8), plugin: plugin)
    }

    // MARK: - key_value

    @Test("key_value: the wrapped pairs form keeps order and duplicates")
    func keyValueWrapped() {
        let r = KeyValueRenderer(fragment: fragment("key_value", "{}"))
        let pairs = r.parsePairs(from: Data(#"{"pairs":[{"key":"Time","value":"Dusk"},{"key":"Place","value":"Harbor"},{"key":"Time","value":"Later"}]}"#.utf8))
        #expect(pairs.map(\.key) == ["Time", "Place", "Time"])
        #expect(pairs.map(\.value) == ["Dusk", "Harbor", "Later"])
    }

    @Test("key_value: the flat form stringifies numbers, nulls and nested values")
    func keyValueFlat() {
        let r = KeyValueRenderer(fragment: fragment("key_value", "{}"))
        let pairs = r.parsePairs(from: Data(#"{"Location":"Harbor","Count":3,"Ratio":1.5,"Open":true,"Nothing":null,"Tags":["a","b"],"Nested":{"k":"v"}}"#.utf8))
        let byKey = Dictionary(uniqueKeysWithValues: pairs.map { ($0.key, $0.value) })
        #expect(byKey.count == 7)
        #expect(byKey["Location"] == "Harbor")
        #expect(byKey["Count"] == "3")
        #expect(byKey["Ratio"] == "1.5")
        #expect(byKey["Open"] == "1")
        #expect(byKey["Nothing"] == "")
        #expect(byKey["Tags"] == #"["a","b"]"#)
        #expect(byKey["Nested"] == #"{"k":"v"}"#)
    }

    @Test("key_value: anything that isn't an object yields no pairs")
    func keyValueBad() {
        let r = KeyValueRenderer(fragment: fragment("key_value", "{}"))
        #expect(r.parsePairs(from: Data("not json".utf8)).isEmpty)
        #expect(r.parsePairs(from: Data("[1,2]".utf8)).isEmpty)
        #expect(r.parsePairs(from: Data()).isEmpty)
        #expect(r.parsePairs(from: Data("{}".utf8)).isEmpty)
        // A pairs entry of the wrong shape falls back to the flat reading.
        let odd = r.parsePairs(from: Data(#"{"pairs":"none"}"#.utf8))
        #expect(odd.map(\.key) == ["pairs"] && odd.map(\.value) == ["none"])
    }

    // MARK: - Props shapes

    @Test("card_list props: optional parts may be absent; a missing title fails the whole list")
    func cardListProps() throws {
        let props = try JSONDecoder().decode(CardListRenderer.Props.self, from: Data("""
            {"items":[
              {"title":"A","description":"d","url":"https://example.test","image":"i.png","badges":["x","y"],"action":"plugin:pick?id=1"},
              {"title":"B"}
            ]}
            """.utf8))
        #expect(props.items.map(\.title) == ["A", "B"])
        #expect(props.items[0].badges == ["x", "y"])
        #expect(props.items[0].action.flatMap(FragmentActionParser.parse) == .plugin(action: "pick", params: ["id": "1"]))
        #expect(props.items[1].description == nil && props.items[1].url == nil && props.items[1].action == nil)
        #expect(throws: DecodingError.self) {
            _ = try JSONDecoder().decode(CardListRenderer.Props.self, from: Data(#"{"items":[{"description":"no title"}]}"#.utf8))
        }
    }

    @Test("choice_list, error, text and image props decode their documented shapes")
    func otherProps() throws {
        let choices = try JSONDecoder().decode(ChoiceListRenderer.Props.self, from: Data(
            #"{"items":[{"label":"A","value":"a","action":"send:A"},{"label":"B"}]}"#.utf8))
        #expect(choices.items.map(\.label) == ["A", "B"])
        #expect(choices.items[0].action.flatMap(FragmentActionParser.parse) == .send("A"))
        #expect(choices.items[1].value == nil && choices.items[1].action == nil)

        let err = try JSONDecoder().decode(ErrorRenderer.Props.self, from: Data(#"{"message":"boom","code":"E1"}"#.utf8))
        #expect(err.message == "boom" && err.code == "E1" && err.retry == nil)
        #expect(throws: DecodingError.self) {
            _ = try JSONDecoder().decode(ErrorRenderer.Props.self, from: Data(#"{"code":"E1"}"#.utf8))
        }

        let text = try JSONDecoder().decode(TextRenderer.Props.self, from: Data(#"{"text":"hello"}"#.utf8))
        #expect(text.text == "hello")

        let image = try JSONDecoder().decode(ImageRenderer.Props.self, from: Data(#"{"url":"https://example.test/a.png","alt":"A"}"#.utf8))
        #expect(image.url == "https://example.test/a.png" && image.alt == "A" && image.caption == nil)
        let grid = try JSONDecoder().decode(ImageGridRenderer.Props.self, from: Data(
            #"{"items":[{"url":"u1"},{"url":"u2","caption":"c"}]}"#.utf8))
        #expect(grid.items.map(\.url) == ["u1", "u2"])
        #expect(grid.items[1].caption == "c")
    }

    @Test("raw_json pretty-prints valid JSON and gives up on anything else")
    func rawJSON() {
        let r = RawJSONRenderer(fragment: fragment("raw_json", "{}"))
        #expect(r.prettyJSON(Data(#"{"a":[1,2]}"#.utf8)) == "{\n  \"a\" : [\n    1,\n    2\n  ]\n}")
        #expect(r.prettyJSON(Data("nope".utf8)) == nil)
        #expect(r.prettyJSON(Data()) == nil)
    }

    // MARK: - Fragment actions

    @Test("fragment action parsing: verbs, urls, plugin params, and what is refused")
    func actionParsing() {
        #expect(FragmentActionParser.parse("compose:Tell me more: please") == .compose("Tell me more: please"))
        #expect(FragmentActionParser.parse("send:") == .send(""))
        #expect(FragmentActionParser.parse("external:https://example.test/a?b=1") == .external(URL(string: "https://example.test/a?b=1")!))
        #expect(FragmentActionParser.parse("external:") == nil)
        #expect(FragmentActionParser.parse("plugin:toggle?id=a%20b&flag") == .plugin(action: "toggle", params: ["id": "a b", "flag": ""]))
        #expect(FragmentActionParser.parse("plugin:refresh") == .plugin(action: "refresh", params: [:]))
        #expect(FragmentActionParser.parse("plugin:refresh?") == .plugin(action: "refresh", params: [:]))
        #expect(FragmentActionParser.parse("plugin:?id=1") == nil)
        #expect(FragmentActionParser.parse("plugin:") == nil)
        #expect(FragmentActionParser.parse("nav:somewhere") == nil)
        #expect(FragmentActionParser.parse("no scheme") == nil)
    }

    @Test("a fragment's handler routes plugin actions to its owner and everything else to the general handler")
    func fragmentHandlerRouting() {
        var general: [FragmentAction] = []
        var plugin: [(String, String, [String: String])] = []
        let view = FragmentView(
            fragments: [],
            onAction: { general.append($0) },
            onPluginAction: { plugin.append(($0, $1, $2)) })

        let owned = view.handler(for: fragment("card_list", "{}", plugin: "context_packs"))
        owned?(.plugin(action: "toggle", params: ["id": "1"]))
        owned?(.send("hi"))
        #expect(plugin.count == 1)
        #expect(plugin.first?.0 == "context_packs" && plugin.first?.1 == "toggle" && plugin.first?.2 == ["id": "1"])
        #expect(general == [.send("hi")])

        // No owner: plugin actions have nowhere specific to go.
        let unowned = view.handler(for: fragment("card_list", "{}"))
        unowned?(.plugin(action: "toggle", params: [:]))
        #expect(plugin.count == 1)
        #expect(general == [.send("hi"), .plugin(action: "toggle", params: [:])])

        #expect(FragmentView(fragments: []).handler(for: fragment("card_list", "{}", plugin: "p")) == nil)
        let noPluginRoute = FragmentView(fragments: [], onAction: { general.append($0) })
        noPluginRoute.handler(for: fragment("card_list", "{}", plugin: "p"))?(.plugin(action: "x", params: [:]))
        #expect(general.last == .plugin(action: "x", params: [:]))
    }

    // MARK: - Markdown preparation

    @Test("single newlines become hard breaks, except at blank lines, after existing breaks, and inside fences")
    func hardenLineBreaks() {
        #expect(MarkdownText.hardenLineBreaks("one\ntwo") == "one  \ntwo")
        #expect(MarkdownText.hardenLineBreaks("one\n\ntwo") == "one\n\ntwo")
        #expect(MarkdownText.hardenLineBreaks("one  \ntwo") == "one  \ntwo")
        #expect(MarkdownText.hardenLineBreaks("one\ntwo\n") == "one  \ntwo\n")
        #expect(MarkdownText.hardenLineBreaks("") == "")
        #expect(MarkdownText.hardenLineBreaks("solo") == "solo")
        #expect(MarkdownText.hardenLineBreaks("a\n```\nx = 1\ny = 2\n```\nb\nc")
            == "a  \n```\nx = 1\ny = 2\n```  \nb  \nc")
        #expect(MarkdownText.hardenLineBreaks("~~~\nraw\nlines\n~~~") == "~~~\nraw\nlines\n~~~")
        #expect(MarkdownText.hardenLineBreaks("  ```swift\nlet a = 1\nlet b = 2\n  ```\nafter\nmore")
            == "  ```swift\nlet a = 1\nlet b = 2\n  ```  \nafter  \nmore")
    }

    @Test("the markdown cache parses once per key, hardening line breaks, until invalidated or cleared")
    func markdownCache() {
        let cache = MarkdownCache.shared
        cache.clear()
        defer { cache.clear() }

        let first = cache.parsed(forKey: "k1", source: "one\ntwo")
        #expect(first == MarkdownContent("one  \ntwo"))
        // Same key, different source: the cached parse wins.
        #expect(cache.parsed(forKey: "k1", source: "changed") == first)

        cache.invalidate("k1")
        #expect(cache.parsed(forKey: "k1", source: "changed") == MarkdownContent("changed"))

        _ = cache.parsed(forKey: "k2", source: "kept")
        cache.clear()
        #expect(cache.parsed(forKey: "k2", source: "new") == MarkdownContent("new"))
    }

    @Test("prewarm installs missing entries off the main thread and leaves cached ones alone")
    func markdownPrewarm() async {
        let cache = MarkdownCache.shared
        cache.clear()
        defer { cache.clear() }
        let kept = cache.parsed(forKey: "have", source: "original")

        cache.prewarm([(key: "have", source: "replacement"), (key: "warm", source: "a\nb")])
        // The install hops back to the main actor.
        var warmed = false
        for _ in 0..<300 {
            if let got = cache.store["warm"] { warmed = got == MarkdownContent("a  \nb"); break }
            try? await Task.sleep(nanoseconds: 10_000_000)
        }
        #expect(warmed)
        #expect(cache.parsed(forKey: "have", source: "ignored") == kept)

        // Nothing missing: no work, nothing changes.
        cache.prewarm([(key: "have", source: "x")])
        #expect(cache.parsed(forKey: "have", source: "ignored") == kept)
    }

    // MARK: - Theme

    @Test("hex colours parse with or without the hash; nonsense is black")
    func hexColors() {
        #expect(Color.hex("#FF8000") == Color(red: 1, green: 128.0 / 255.0, blue: 0))
        #expect(Color.hex("00ff00") == Color(red: 0, green: 1, blue: 0))
        #expect(Color.hex("#000000") == Color(red: 0, green: 0, blue: 0))
        #expect(Color.hex("zzzzzz") == Color(red: 0, green: 0, blue: 0))
    }

    @Test("persona colours wrap around the palette; no palette or a negative slot is secondary")
    func personaColors() {
        let theme = Theme(
            id: "t", name: "T", blurb: "", accent: .red, bubbleTint: .red, highlight: .red, chrome: .red,
            personaColors: [.red, .green, .blue])
        #expect(theme.personaColor(0) == .red)
        #expect(theme.personaColor(2) == .blue)
        #expect(theme.personaColor(3) == .red)
        #expect(theme.personaColor(7) == .green)
        #expect(theme.personaColor(-1) == .secondary)
        let bare = Theme(id: "b", name: "B", blurb: "", accent: .red, bubbleTint: .red, highlight: .red, chrome: .red)
        #expect(bare.personaColor(0) == .secondary)
    }

    @Test("built-in themes have unique ids and the system theme leads")
    func themeList() {
        #expect(Theme.allThemes.map(\.id).first == Theme.system.id)
        #expect(Set(Theme.allThemes.map(\.id)).count == Theme.allThemes.count)
        #expect(Theme.allThemes.count == 6)
        #expect(Theme.allThemes.allSatisfy { !$0.name.isEmpty })
    }

    @Test("the theme store persists the choice and falls back to system for an unknown id")
    func themeStore() {
        let key = "psmith.theme.id"
        let before = UserDefaults.standard.string(forKey: key)
        defer {
            if let before { UserDefaults.standard.set(before, forKey: key) } else { UserDefaults.standard.removeObject(forKey: key) }
        }
        UserDefaults.standard.removeObject(forKey: key)
        #expect(ThemeStore().current == .system)

        let store = ThemeStore()
        store.current = .clay
        #expect(UserDefaults.standard.string(forKey: key) == Theme.clay.id)
        #expect(ThemeStore().current == .clay)

        UserDefaults.standard.set("a-theme-that-was-removed", forKey: key)
        #expect(ThemeStore().current == .system)
    }

    // MARK: - App preferences

    @Test("app preferences persist, and the font scale clamps to its range")
    func appPreferences() {
        let keys = [
            "psmith.appPrefs.notifyOnUnfocusedCompletion", "psmith.appPrefs.fontScale", "psmith.appPrefs.showTurnDetails",
        ]
        let before = keys.map { UserDefaults.standard.object(forKey: $0) }
        defer {
            for (k, v) in zip(keys, before) {
                if let v { UserDefaults.standard.set(v, forKey: k) } else { UserDefaults.standard.removeObject(forKey: k) }
            }
        }
        keys.forEach { UserDefaults.standard.removeObject(forKey: $0) }

        let fresh = AppPreferences()
        #expect(fresh.notifyOnUnfocusedCompletion)
        #expect(fresh.fontScale == 1.0)
        #expect(!fresh.showTurnDetails)

        fresh.notifyOnUnfocusedCompletion = false
        fresh.showTurnDetails = true
        fresh.fontScale = 1.3
        let reloaded = AppPreferences()
        #expect(!reloaded.notifyOnUnfocusedCompletion)
        #expect(reloaded.showTurnDetails)
        #expect(reloaded.fontScale == 1.3)

        fresh.fontScale = 9
        #expect(fresh.fontScale == AppPreferences.maxFontScale)
        #expect(UserDefaults.standard.double(forKey: keys[1]) == AppPreferences.maxFontScale)
        fresh.fontScale = 0.1
        #expect(fresh.fontScale == AppPreferences.minFontScale)
        #expect(AppPreferences().fontScale == AppPreferences.minFontScale)

        // A stored value outside the range is clamped on load too.
        UserDefaults.standard.set(5.0, forKey: keys[1])
        #expect(AppPreferences().fontScale == AppPreferences.maxFontScale)
    }

    // MARK: - Scaled fonts

    @Test("base sizes come from the system tables and keep their order")
    func baseSizes() {
        let styles: [Font.TextStyle] = [
            .largeTitle, .title, .title2, .title3, .headline, .subheadline, .body, .callout, .footnote, .caption, .caption2,
        ]
        for style in styles { #expect(baseSize(for: style) > 0) }
        #expect(baseSize(for: .largeTitle) > baseSize(for: .title))
        #expect(baseSize(for: .title) > baseSize(for: .title2))
        #expect(baseSize(for: .title2) > baseSize(for: .title3))
        #expect(baseSize(for: .title3) >= baseSize(for: .body))
        #expect(baseSize(for: .body) >= baseSize(for: .callout))
        #expect(baseSize(for: .callout) >= baseSize(for: .footnote))
        #expect(baseSize(for: .footnote) >= baseSize(for: .caption))
        #expect(baseSize(for: .caption) >= baseSize(for: .caption2))
        #if canImport(AppKit)
        #expect(baseSize(for: .body) == NSFont.preferredFont(forTextStyle: .body).pointSize)
        #endif
        var env = EnvironmentValues()
        #expect(env.fontScale == 1.0)
        env.fontScale = 1.4
        #expect(env.fontScale == 1.4)
        #expect(env.theme == .system)
        env.theme = .sage
        #expect(env.theme == .sage)
    }
}

#if canImport(AppKit)
import AppKit

/// MarkdownAttributedRenderer builds the selectable transcript text.
/// The Mac snapshot suite pins how it looks; these pin what it says and
/// which fonts carry which blocks.
@Suite("Markdown attributed renderer")
@MainActor
struct MarkdownAttributedRendererTests {
    let renderer = MarkdownAttributedRenderer(baseSize: 14)

    func font(_ s: NSAttributedString, at needle: String) -> NSFont? {
        let range = (s.string as NSString).range(of: needle)
        guard range.location != NSNotFound else { return nil }
        return s.attribute(.font, at: range.location, effectiveRange: nil) as? NSFont
    }

    @Test("paragraphs are separated, and a single newline inside one is a line break")
    func paragraphs() {
        let out = renderer.render("first line\nsecond line\n\nnext paragraph").string
        #expect(out.contains("first line"))
        #expect(out.contains("second line"))
        let first = (out as NSString).range(of: "first line").location
        let second = (out as NSString).range(of: "second line").location
        let next = (out as NSString).range(of: "next paragraph").location
        #expect(first < second && second < next)
        let between = (out as NSString).substring(with: NSRange(location: first + 10, length: second - first - 10))
        #expect(between.contains("\n"))
        #expect(!out.contains("  \n"))
    }

    @Test("inline styles change the font, not the text")
    func inlineStyles() {
        let out = renderer.render("plain **bold** *slanted* `code`")
        #expect(out.string == "plain bold slanted code")
        let plain = font(out, at: "plain")
        #expect(plain?.pointSize == 14)
        #expect(font(out, at: "bold")?.fontDescriptor.symbolicTraits.contains(.bold) == true)
        #expect(font(out, at: "slanted")?.fontDescriptor.symbolicTraits.contains(.italic) == true)
        #expect(font(out, at: "code")?.fontDescriptor.symbolicTraits.contains(.monoSpace) == true)
        #expect(plain?.fontDescriptor.symbolicTraits.contains(.bold) == false)
    }

    @Test("headings are larger than body text, bigger levels larger still")
    func headings() {
        let out = renderer.render("# Top\n\n### Third\n\nbody")
        let top = font(out, at: "Top")?.pointSize ?? 0
        let third = font(out, at: "Third")?.pointSize ?? 0
        let body = font(out, at: "body")?.pointSize ?? 0
        #expect(body == 14)
        #expect(top > third)
        #expect(third >= body)
        #expect(!out.string.contains("#"))
    }

    @Test("bulleted and numbered lists carry their markers, numbered ones their ordinals")
    func lists() {
        let bullets = renderer.render("- alpha\n- beta").string
        #expect(bullets.contains("alpha") && bullets.contains("beta"))
        #expect(bullets.contains("•"))
        #expect(!bullets.contains("- alpha"))
        #expect(bullets.components(separatedBy: "\n").count == 2)

        let numbered = renderer.render("1. one\n2. two\n3. three").string
        #expect(numbered.contains("1.") && numbered.contains("2.") && numbered.contains("3."))
        #expect(!numbered.contains("•"))
        let one = (numbered as NSString).range(of: "one").location
        let three = (numbered as NSString).range(of: "three").location
        #expect(one < three)
    }

    @Test("a code fence keeps its lines verbatim in the monospaced font")
    func codeBlock() {
        let out = renderer.render("before\n\n```\nlet a = 1\nlet b = 2\n```\n\nafter")
        #expect(out.string.contains("let a = 1\nlet b = 2"))
        #expect(!out.string.contains("```"))
        #expect(font(out, at: "let a")?.fontDescriptor.symbolicTraits.contains(.monoSpace) == true)
        #expect(font(out, at: "after")?.fontDescriptor.symbolicTraits.contains(.monoSpace) == false)
    }

    @Test("table cells in a row join with a divider, rows sit on separate lines")
    func table() {
        let out = renderer.render("| Name | Qty |\n|---|---|\n| Apples | 3 |\n| Pears | 5 |").string
        #expect(out.contains("Name  |  Qty"))
        #expect(out.contains("Apples  |  3"))
        #expect(out.contains("Pears  |  5"))
        let lines = out.components(separatedBy: "\n").filter { !$0.isEmpty }
        #expect(lines.count == 3)
    }

    @Test("empty input renders empty; text with nothing special comes through unchanged")
    func trivial() {
        #expect(renderer.render("").string == "")
        #expect(renderer.render("just words").string == "just words")
    }
}
#endif
