import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The pieces the profile and plugin forms are built from: the inline
/// model list, a plugin's fields, and a list field's rows.
@Suite(.serialized)
@MainActor
struct ProfilesKitTests {
    @Observable
    final class Box<Value> {
        var value: Value
        init(_ value: Value) { self.value = value }
    }

    // MARK: Fixtures

    private static func model(_ provider: String, _ id: String, _ name: String, context: Int32? = 200_000,
                              input: Double? = 15, output: Double? = 75, thinking: Bool = true, vision: Bool = true,
                              tools: Bool = true, images: Bool = false, capabilities: Bool = true) -> PsmithUserModel {
        PsmithUserModel(providerID: provider, modelID: id, displayName: name, contextWindow: context, maxOutputTokens: 8_192,
                        pricing: input == nil && output == nil ? nil
                            : PsmithModelPricing(inputPerMillion: input, outputPerMillion: output, cacheReadPerMillion: nil, cacheWritePerMillion: nil),
                        knowledgeCutoff: nil, modalities: ["text"],
                        capabilities: capabilities ? PsmithModelCapabilities(streaming: true, thinking: thinking, toolUse: tools, vision: vision,
                                                                             promptCaching: true, generatesImages: images) : nil,
                        favorite: false, defaultSettings: nil)
    }

    private static let models = [
        model("prov-a", "opus", "Claude Opus"),
        model("prov-a", "haiku", "Claude Haiku", input: 1, output: 5, thinking: false),
        model("prov-o", "large", "GPT Large", context: 1_000_000, input: 2.5, output: 10),
        model("prov-o", "image", "GPT Image", context: 32_000, input: 5, output: 40, thinking: false, vision: false, tools: false, images: true),
    ]
    private static let labels = ["prov-a": "Anthropic", "prov-o": "OpenAI"]

    private static func field(_ name: String, _ display: String, _ type: PsmithConfigFieldType, description: String = "", defaultJSON: String = "",
                              options: [PsmithConfigOption] = [], required: Bool = false, filter: PsmithModelPickerFilter? = nil,
                              merge: PsmithConfigFieldMerge = .replace, category: String = "", items: [PsmithConfigField] = []) -> PsmithConfigField {
        PsmithConfigField(name: name, display: display, description: description, type: type, defaultJSON: defaultJSON, options: options,
                          required: required, modelPickerFilter: filter, merge: merge, category: category, itemFields: items)
    }

    // MARK: Model list

    @Test
    func aModelsLineGivesItsWindowPriceAndWhatItCanDo() {
        #expect(SKModelPickerList.meta(Self.models[0]) == "200K · $15 / $75 · think · see · tools")
        #expect(SKModelPickerList.meta(Self.models[2]) == "1M · $2.50 / $10 · think · see · tools")
        #expect(SKModelPickerList.meta(Self.models[3]) == "32K · $5 / $40")
        #expect(SKModelPickerList.meta(Self.model("p", "m", "M", context: nil, input: nil, output: 3, capabilities: false)) == "— / $3",
                "a missing price is a dash")
        #expect(SKModelPickerList.meta(Self.model("p", "m", "M", context: nil, input: nil, output: nil, capabilities: false)) == "")
    }

    private struct PickerHost: View {
        let models: [PsmithUserModel]
        var selected: (String?, String?) = (nil, nil)
        var inheritLabel: String?
        var requires: PsmithModelPickerFilter?
        var current: (String?, String?) = (nil, nil)
        var currentNote: String?
        let picked: Box<[String]>

        var body: some View {
            ScrollView {
                SKModelPickerList(models: models, providerLabels: ProfilesKitTests.labels, providerLogos: ["prov-a": "anthropic"],
                                  selectedProviderID: selected.0, selectedModelID: selected.1, inheritLabel: inheritLabel, requires: requires,
                                  currentProviderID: current.0, currentModelID: current.1, currentNote: currentNote) { p, m in
                    picked.value.append("\(p ?? "nil")/\(m ?? "nil")")
                }
                .padding(20)
            }
            .background(SK.window)
        }
    }

    @Test
    func theModelListPinsTheCurrentModelAndPicksOrClears() async throws {
        let picked = Box<[String]>([])
        let bench = await Bench.mount(PickerHost(models: Self.models, inheritLabel: "Follow the profile",
                                                 current: ("prov-a", "opus"), currentNote: "From Coding", picked: picked),
                                      size: CGSize(width: 640, height: 420))
        defer { bench.close() }
        #expect(bench.has("Current model: Claude Opus"), "the model in use, though nothing is selected here")
        let labels = bench.labels()
        let anthropic = try #require(labels.firstIndex(of: "Anthropic"))
        let openai = try #require(labels.firstIndex(of: "OpenAI"))
        #expect(anthropic < openai, "providers by name")
        let haiku = try #require(labels.firstIndex { $0.hasPrefix("Claude Haiku") })
        let opus = try #require(labels.lastIndex { $0.hasPrefix("Claude Opus") })
        #expect(haiku < opus, "models by name within one")
        bench.snapshot("current-pinned")

        let large = try #require(bench.control(containing: "GPT Large"))
        await bench.click(large)
        await bench.click("Follow the profile")
        #expect(picked.value == ["prov-o/large", "nil/nil"])

        await bench.fill("Filter models", "IMAGE")
        await bench.waitFor("the filter never applied") { !bench.has(containing: "GPT Large") }
        #expect(bench.has(containing: "GPT Image"))
        #expect(bench.has("Current model: Claude Opus"), "the pinned row is not filtered away")
        #expect(!bench.has("Anthropic"), "a provider with no match drops its heading")
    }

    @Test
    func aModelThatLacksWhatAFieldNeedsSaysWhatAndCantBePicked() async throws {
        let picked = Box<[String]>([])
        let bench = await Bench.mount(PickerHost(models: Self.models, selected: ("prov-a", "opus"),
                                                 requires: PsmithModelPickerFilter(requiresThinking: true, requiresToolUse: true, requiresVision: true),
                                                 picked: picked),
                                      size: CGSize(width: 640, height: 360))
        defer { bench.close() }
        let haiku = try #require(bench.control(containing: "Claude Haiku"))
        #expect(MacE2E.name(haiku).contains("Needs thinking"))
        #expect(!Bench.isEnabled(haiku))
        let image = try #require(bench.control(containing: "GPT Image"))
        #expect(MacE2E.name(image).contains("Needs tools, vision, thinking"))
        #expect(Bench.isEnabled(bench.control(containing: "GPT Large")))
        #expect(!bench.has("Current model: Claude Opus"), "no pinned row unless the caller names a current model")
        bench.snapshot("requirements")
        await bench.click(haiku)
        #expect(picked.value.isEmpty)

        let images = await Bench.mount(PickerHost(models: Self.models, requires: PsmithModelPickerFilter(requiresGeneratesImages: true), picked: picked),
                                       size: CGSize(width: 640, height: 360))
        defer { images.close() }
        #expect(images.control(containing: "Claude Opus").map { MacE2E.name($0).contains("Needs image output") } == true)
        #expect(Bench.isEnabled(images.control(containing: "GPT Image")))

        let none = await Bench.mount(PickerHost(models: [], picked: picked), size: CGSize(width: 640, height: 200))
        defer { none.close() }
        #expect(none.has("No models are on yet. Turn some on in Models."))
    }

    // MARK: Plugin fields

    private struct FieldsHost: View {
        let fields: [PsmithConfigField]
        @Bindable var box: Box<[String: Any]>
        var profiles: [PsmithProfile] = []

        var body: some View {
            ScrollView {
                SKPluginFields(fields: fields, values: $box.value, models: ProfilesKitTests.models, providerLabels: ProfilesKitTests.labels,
                               providerLogos: [:], profiles: profiles)
                    .padding(20)
            }
            .background(SK.window)
        }
    }

    @Test
    func menusShowTheStoredChoiceOrTheDefaultAndAModelFieldStoresBothIDs() async throws {
        let fields = [
            Self.field("quality", "Quality", .select, defaultJSON: "\"high\"",
                       options: [PsmithConfigOption(value: "low", label: "Draft"), PsmithConfigOption(value: "high", label: "Final")]),
            Self.field("size", "Size", .select, options: [PsmithConfigOption(value: "s", label: "Small"), PsmithConfigOption(value: "l", label: "Large")]),
            Self.field("mood", "Mood", .select),
            Self.field("delegate", "Delegate", .profilePicker, description: "Who answers."),
            Self.field("stored", "Stored", .profilePicker),
            Self.field("artist", "Artist", .modelPicker, required: true, filter: PsmithModelPickerFilter(requiresGeneratesImages: true)),
            Self.field("row_id", "", .autoID),
        ]
        let box = Box<[String: Any]>(["stored": "p-writing", "size": "l"])
        let profiles = [SnapshotFixtures.profile(id: "p-writing", name: "Writing"), SnapshotFixtures.profile(id: "p-coding", name: "Coding")]
        let bench = await Bench.mount(FieldsHost(fields: fields, box: box, profiles: profiles), size: CGSize(width: 760, height: 560))
        defer { bench.close() }
        // The menus are read, never opened: a pop-up would block the test.
        #expect(bench.has("Final"), "the default's label")
        #expect(bench.has("Large"), "the stored value's label")
        #expect(bench.has("Choose"), "no options, no default")
        #expect(bench.has("Choose a profile"))
        #expect(bench.has("Writing"), "a stored profile id shows that profile's name")
        #expect(!bench.has("row_id"), "an auto id is never drawn")
        bench.snapshot("menus-and-model")

        await bench.click("Model: Choose")
        let image = try #require(bench.control(containing: "GPT Image"))
        #expect(!Bench.isEnabled(bench.control(containing: "Claude Opus")), "the field's filter applies")
        await bench.click(image)
        let stored = try #require(box.value["artist"] as? [String: String])
        #expect(stored == ["provider_id": "prov-o", "model_id": "image"])
        await bench.waitForLabel("Model: GPT Image")
    }

    @Test
    func textNumberAndAreaFieldsStoreTheirTypesAndEmptyRemovesTheKey() async throws {
        let fields = [
            Self.field("count", "", .number, defaultJSON: "3"),
            Self.field("label", "Label", .text, defaultJSON: "\"draft\"", required: true),
            Self.field("notes", "Notes", .textarea, description: "Shown to the model.", required: true, merge: .appendString),
            Self.field("extra", "Extra", .textarea, merge: .appendString),
            Self.field("loud", "Loud", .boolean, category: "Tone"),
        ]
        let box = Box<[String: Any]>(["label": 7])
        let bench = await Bench.mount(FieldsHost(fields: fields, box: box), size: CGSize(width: 760, height: 620))
        defer { bench.close() }
        #expect(bench.field("count") != nil, "a field with no display name is titled by its key")
        #expect(bench.field("Label")?.stringValue == "7", "a number stored where text is expected still shows")
        #expect(bench.has("Shown to the model. Adds to the parent's instead of replacing it."))
        #expect(bench.has("Adds to the parent's instead of replacing it."), "said by itself when the field has no description")
        #expect(bench.has("Required"))
        #expect(bench.has("Tone"))
        bench.snapshot("typed-fields")

        await bench.fill("count", "12")
        #expect(box.value["count"] as? Int == 12)
        await bench.fill("count", "0.5")
        #expect(box.value["count"] as? Double == 0.5)
        await bench.fill("count", "about ten")
        #expect(box.value["count"] as? String == "about ten", "kept as typed for the server to refuse")
        await bench.fill("count", "  ")
        #expect(box.value["count"] == nil)

        await bench.fill("Label", "")
        #expect(box.value["label"] == nil)
        await bench.fill("Label", "final")
        #expect(box.value["label"] as? String == "final")
        guard await bench.waitFor("no text areas", { bench.editors().count == 2 }) else { return }
        #expect(bench.has("Required"), "the notes are still owed")
        await bench.type("Keep it short.", into: bench.editors()[0])
        #expect(box.value["notes"] as? String == "Keep it short.")
        #expect(!bench.has("Required"), "both required fields are satisfied")
        #expect(bench.value("Loud") == "0")
        await bench.click("Loud")
        #expect(box.value["loud"] as? Bool == true)
    }

    // MARK: List field

    private static let snippets = field("snippets", "Snippets", .list, items: [
        field("id", "", .autoID),
        field("title", "Title", .text),
        field("body", "Body", .textarea),
    ])

    private struct ListHost: View {
        let field: PsmithConfigField
        @Bindable var box: Box<[[String: Any]]>

        var body: some View {
            ScrollView { SKListFieldGroup(field: field, rows: $box.value).padding(20) }.background(SK.window)
        }
    }

    @Test
    func listRowsOpenOneAtATimeAreNamedByTheirFirstTextAndDelete() async throws {
        let box = Box<[[String: Any]]>([["id": "a", "title": "House style"], ["id": "b", "body": "Only a body"], ["id": "c"]])
        let bench = await Bench.mount(ListHost(field: Self.snippets, box: box), size: CGSize(width: 760, height: 620))
        defer { bench.close() }
        #expect(bench.control("House style") != nil)
        #expect(bench.control("Only a body") != nil, "the first text a row has")
        #expect(bench.control("Untitled") != nil)
        #expect(bench.field("Title") == nil, "rows start closed")

        await bench.click("House style")
        await bench.waitFor("the row never opened") { bench.field("Title")?.stringValue == "House style" }
        await bench.fill("Title", "Tone")
        #expect(box.value[0]["title"] as? String == "Tone")
        #expect(box.value[0]["id"] as? String == "a", "editing keeps the row's id")
        bench.snapshot("row-open")

        await bench.click("Only a body")
        await bench.waitFor("the second row never took over") { bench.field("Title")?.stringValue == "" }
        #expect(bench.fields().filter { $0.accessibilityLabel() == "Title" }.count == 1, "one row open at a time")
        await bench.click("Only a body")
        await bench.waitFor("the row never closed") { bench.field("Title") == nil }

        await bench.click("Delete", index: 1)
        #expect(box.value.compactMap { $0["id"] as? String } == ["a", "c"])

        await bench.click("Add")
        try #require(box.value.count == 3)
        #expect((box.value[2]["id"] as? String)?.count == 36, "a new row gets a fresh id")
        await bench.waitFor("the new row never opened") { bench.field("Title") != nil }
    }

    @Test
    func pastedJSONReplacesTheRowsOrSaysWhyItCant() async throws {
        let box = Box<[[String: Any]]>([["id": "a", "title": "Old"]])
        let bench = await Bench.mount(ListHost(field: Self.snippets, box: box), size: CGSize(width: 760, height: 620))
        defer { bench.close() }
        await bench.click("Paste JSON")
        await bench.waitForLabel("An array of rows. Replaces everything above.")
        #expect(!bench.isEnabled("Replace Rows"), "nothing pasted yet")
        guard await bench.waitFor("no paste editor", { bench.editors().count == 1 }) else { return }

        await bench.profilesTypeVerbatim("[{", into: bench.editors()[0])
        await bench.click("Replace Rows")
        await bench.waitForLabel("Doesn't parse as JSON.")
        await bench.profilesTypeVerbatim(#"{"other": [1]}"#, into: bench.editors()[0])
        await bench.click("Replace Rows")
        await bench.waitForLabel("Expected a list of rows.")
        #expect(box.value.count == 1 && box.value[0]["title"] as? String == "Old", "a paste that fails changes nothing")
        bench.snapshot("paste-error")

        await bench.profilesTypeVerbatim(#"[{"title": "One"}, {"id": "kept", "title": "Two"}]"#, into: bench.editors()[0])
        await bench.click("Replace Rows")
        await bench.waitForNoLabel("Replace Rows")
        #expect(box.value.map { $0["title"] as? String } == ["One", "Two"])
        try #require(box.value.count == 2)
        #expect((box.value[0]["id"] as? String)?.count == 36, "a row pasted without an id gets one")
        #expect(box.value[1]["id"] as? String == "kept")

        // The whole plugin config, as copied from another profile.
        await bench.click("Paste JSON")
        guard await bench.waitFor("no paste editor", { bench.editors().count == 1 }) else { return }
        #expect(bench.editors()[0].string.isEmpty, "the last paste is not kept")
        await bench.profilesTypeVerbatim(#"{"snippets": [{"title": "Wrapped"}], "other": true}"#, into: bench.editors()[0])
        await bench.click("Replace Rows")
        await bench.waitForNoLabel("Replace Rows")
        #expect(box.value.map { $0["title"] as? String } == ["Wrapped"])

        await bench.click("Paste JSON")
        guard await bench.waitFor("no paste editor", { bench.editors().count == 1 }) else { return }
        await bench.profilesTypeVerbatim("[]", into: bench.editors()[0])
        await bench.click("Cancel")
        await bench.waitForNoLabel("Replace Rows")
        #expect(box.value.count == 1, "cancel leaves the rows alone")
    }

    // MARK: Parent cards

    private struct CardsHost: View {
        let profiles: [PsmithProfile]
        @Bindable var box: Box<String?>
        var body: some View {
            SKParentCards(profiles: profiles, excluding: "p-child", parentID: $box.value).padding(20)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading).background(SK.window)
        }
    }

    @Test
    func aParentCardSelectsAndNoneClears() async throws {
        let root = SnapshotFixtures.profile(id: "p-root", name: "Root", description: "")
        let template = SnapshotFixtures.parentOnlyProfile(id: "p-template", name: "Template")
        let child = SnapshotFixtures.profile(id: "p-child", name: "Child", parent: root)
        let box = Box<String?>("p-root")
        let bench = await Bench.mount(CardsHost(profiles: [root, template, child], box: box), size: CGSize(width: 700, height: 120))
        defer { bench.close() }
        #expect(bench.control(containing: "Child") == nil)
        #expect(Bench.isSelected(bench.control(containing: "Root")))
        #expect(!Bench.isSelected(bench.control("None, Standalone")))
        bench.snapshot("cards")
        await bench.click("Template, Parent only")
        #expect(box.value == "p-template")
        #expect(Bench.isSelected(bench.control("Template, Parent only")))
        await bench.click("None, Standalone")
        #expect(box.value == nil)
        #expect(Bench.isSelected(bench.control("None, Standalone")))
    }
}
