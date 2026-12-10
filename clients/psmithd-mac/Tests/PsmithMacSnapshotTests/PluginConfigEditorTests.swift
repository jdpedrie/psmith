import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The shared plugin-config editor (`PluginConfigEditor`, the form behind
/// it and its list-field editor), hosted on a config dictionary the test
/// reads back. Its select popover, model sheet and menu pickers are never
/// opened here: each would put a window on screen.
@Suite(.serialized)
@MainActor
struct PluginConfigEditorTests {
    @Observable
    final class Box {
        var config: [String: Any]
        init(_ config: [String: Any] = [:]) { self.config = config }
    }

    private struct Host: View {
        let fields: [PsmithConfigField]
        @Bindable var box: Box
        var models: [PsmithUserModel] = []
        var profiles: [(id: String, name: String)] = []

        var body: some View {
            ScrollView {
                PluginConfigEditor(pluginName: "test_plugin", fields: fields, config: $box.config, availableModels: models,
                                   providerLabels: ["prov-a": "Anthropic"], providerTypes: ["prov-a": "anthropic"],
                                   availableProfiles: profiles)
                    .padding(20)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            .background(SK.window)
        }
    }

    private func mount(_ fields: [PsmithConfigField], _ box: Box, models: [PsmithUserModel] = [], profiles: [(id: String, name: String)] = [],
                       height: CGFloat = 640) async -> Bench {
        await Bench.mount(Host(fields: fields, box: box, models: models, profiles: profiles), size: CGSize(width: 640, height: height))
    }

    private static func field(_ name: String, _ display: String, _ type: PsmithConfigFieldType, description: String = "", defaultJSON: String = "",
                              options: [PsmithConfigOption] = [], required: Bool = false, filter: PsmithModelPickerFilter? = nil,
                              merge: PsmithConfigFieldMerge = .replace, category: String = "", items: [PsmithConfigField] = []) -> PsmithConfigField {
        PsmithConfigField(name: name, display: display, description: description, type: type, defaultJSON: defaultJSON, options: options,
                          required: required, modelPickerFilter: filter, merge: merge, category: category, itemFields: items)
    }

    private func switches(_ bench: Bench) -> [NSObject] {
        bench.elements().filter { ["AXCheckBox", "AXSwitch"].contains(MacE2E.role($0)) }
    }

    // MARK: Flat fields

    @Test
    func aFieldShowsItsDefaultUntilSetAndStoresTheTypeItWasGiven() async throws {
        let fields = [
            Self.field("count", "Count", .number, description: "How many.", defaultJSON: "5"),
            Self.field("ratio", "", .number, defaultJSON: "2.5"),
            Self.field("tag", "Tag", .text, defaultJSON: "\"<choices>\""),
            Self.field("flag_text", "Flag text", .text, defaultJSON: "true"),
            Self.field("on", "Enabled", .boolean, defaultJSON: "true", category: "Switches"),
            Self.field("off", "Verbose", .boolean, category: "Switches"),
            Self.field("late", "Late", .text, category: "Last"),
            Self.field("loose", "Loose", .text),
        ]
        let box = Box(["ratio": 3.0])
        let bench = await mount(fields, box)
        defer { bench.close() }
        let inputs = bench.fields()
        try #require(inputs.count == 6)
        #expect(inputs.prefix(4).map(\.stringValue) == ["5", "3", "<choices>", "true"], "defaults decoded from their JSON; a whole double shows as an integer")
        let labels = bench.labels()
        let loose = try #require(labels.firstIndex(of: "Loose"))
        let named = try #require(labels.firstIndex { $0.lowercased() == "switches" })
        let last = try #require(labels.firstIndex { $0.lowercased() == "last" })
        #expect(loose < named && named < last, "uncategorized fields first, then categories in the order they first appear")
        #expect(bench.has("ratio"), "a field with no display name is titled by its key")
        #expect(bench.has("How many."))
        #expect(bench.labels().contains { $0.lowercased() == "switches" }, "named categories get a heading")
        let toggles = switches(bench)
        try #require(toggles.count == 2)
        #expect(toggles.map { MacE2E.value($0) } == ["1", "0"])
        bench.snapshot("defaults")

        await bench.type("12", into: inputs[0])
        #expect(box.config["count"] as? Int == 12)
        await bench.type("0.25", into: inputs[0])
        #expect(box.config["count"] as? Double == 0.25)
        await bench.type("dozen", into: inputs[0])
        #expect(box.config["count"] as? String == "dozen")
        #expect(bench.fields()[0].stringValue == "dozen")
        await bench.type(" ", into: inputs[0])
        #expect(box.config["count"] == nil, "cleared, it goes back to the default")
        await bench.commit()
        #expect(bench.fields()[0].stringValue == "5")

        await bench.type("[[", into: inputs[2])
        #expect(box.config["tag"] as? String == "[[")
        // A native switch tracks a mouse press in its own event loop, so it
        // is pressed the way VoiceOver presses it.
        await bench.press(toggles[0])
        #expect(box.config["on"] as? Bool == false)
        await bench.press(toggles[1])
        #expect(box.config["off"] as? Bool == true)
    }

    @Test
    func aRequiredFieldLeftEmptySaysSoAndAnAppendingAreaIsMarked() async throws {
        let fields = [
            Self.field("key", "API key", .text, required: true),
            Self.field("prompt", "Prompt", .textarea, description: "Added to the system message.", defaultJSON: "\"Be brief.\"", merge: .appendString),
        ]
        let box = Box()
        let bench = await mount(fields, box)
        defer { bench.close() }
        #expect(bench.has("Required."))
        #expect(bench.has("*"))
        #expect(bench.has("Appends"))
        guard await bench.waitFor("no text area", { bench.editors().count == 1 }) else { return }
        #expect(bench.editors()[0].string == "Be brief.")
        bench.snapshot("required-and-appends")

        await bench.type("sk-123", into: try #require(bench.fields().first))
        await bench.waitForNoLabel("Required.")
        await bench.type("Answer in French.", into: bench.editors()[0])
        #expect(box.config["prompt"] as? String == "Answer in French.")
        #expect(box.config["key"] as? String == "sk-123")
    }

    // MARK: Choosers, closed

    private static func model(_ id: String, _ name: String, _ caps: PsmithModelCapabilities?) -> PsmithUserModel {
        SnapshotFixtures.userModel(providerID: "prov-a", modelID: id, displayName: name, capabilities: caps)
    }

    @Test
    func aModelFieldNamesItsChoiceAndSaysWhenNoModelQualifies() async throws {
        let all = PsmithModelCapabilities(streaming: true, thinking: true, toolUse: true, vision: true, promptCaching: true, generatesImages: true)
        let plain = PsmithModelCapabilities(streaming: false, thinking: false, toolUse: false, vision: false, promptCaching: false)
        let models = [Self.model("full", "Full Model", all), Self.model("plain", "Plain Model", plain), Self.model("unknown", "Unknown Model", nil)]
        let fields = [
            Self.field("any", "Any", .modelPicker),
            Self.field("stored", "Stored", .modelPicker),
            Self.field("gone", "Gone", .modelPicker),
            Self.field("strict", "Strict", .modelPicker, filter: PsmithModelPickerFilter(
                requiresStreaming: true, requiresThinking: true, requiresToolUse: true, requiresVision: true,
                requiresPromptCaching: true, requiresGeneratesImages: true)),
        ]
        let box = Box([
            "stored": ["provider_id": "prov-a", "model_id": "plain"],
            "gone": ["provider_id": "prov-a", "model_id": "retired-model"],
            "strict": ["provider_id": "", "model_id": "full"],
        ])
        let bench = await mount(fields, box, models: models)
        defer { bench.close() }
        #expect(bench.all("(choose model)").count == 2, "nothing stored, and a half-stored choice, both read as unset")
        #expect(bench.has("Plain Model"))
        #expect(bench.has("retired-model"), "a model no longer on shows its id")
        bench.snapshot("model-fields")

        // One filter flag at a time: only the model with every capability passes,
        // and one whose capabilities are unknown never does.
        let flags: [PsmithModelPickerFilter] = [
            PsmithModelPickerFilter(requiresStreaming: true), PsmithModelPickerFilter(requiresThinking: true),
            PsmithModelPickerFilter(requiresToolUse: true), PsmithModelPickerFilter(requiresVision: true),
            PsmithModelPickerFilter(requiresPromptCaching: true),
        ]
        for flag in flags {
            let none = await mount([Self.field("m", "Model", .modelPicker, filter: flag)], Box(), models: Array(models.dropFirst()), height: 160)
            #expect(none.has("No models configured. Add one under Providers."))
            none.close()
            let some = await mount([Self.field("m", "Model", .modelPicker, filter: flag)], Box(), models: models, height: 160)
            #expect(some.has("(choose model)"))
            some.close()
        }
        let images = await mount([Self.field("m", "Model", .modelPicker, filter: PsmithModelPickerFilter(requiresGeneratesImages: true))],
                                 Box(), models: Array(models.dropFirst()), height: 160)
        defer { images.close() }
        #expect(images.has(containing: "No image-generating models configured."))
    }

    @Test
    func selectAndProfileFieldsShowWhatIsStoredWithoutBeingOpened() async throws {
        let options = [PsmithConfigOption(value: "low", label: "Draft"), PsmithConfigOption(value: "high", label: "")]
        let fields = [
            Self.field("stored", "Stored", .select, options: options),
            Self.field("defaulted", "Defaulted", .select, defaultJSON: "\"high\"", options: options),
            Self.field("first", "First", .select, options: options),
            Self.field("unknown", "Unknown", .select, options: options),
            Self.field("empty", "Empty", .select),
            Self.field("who", "Who", .profilePicker),
            Self.field("row", "", .autoID),
        ]
        let box = Box(["stored": "low", "unknown": "retired", "who": "profile-uuid-1"])
        let bench = await mount(fields, box)
        defer { bench.close() }
        #expect(bench.all("Draft", text: true).count == 2, "the stored option, and the first one where nothing is stored")
        #expect(bench.has("high"), "an option with no label shows its value")
        #expect(bench.has("retired"), "a value that is no longer an option still shows")
        #expect(bench.has("(choose)"))
        #expect(bench.has("profile-uuid-1"), "with no profiles to offer, the stored id is shown")
        bench.snapshot("choosers")

        let unset = await mount([Self.field("who", "Who", .profilePicker)], Box(), height: 120)
        defer { unset.close() }
        #expect(unset.has("No profiles available"))
        let offered = await mount([Self.field("who", "Who", .profilePicker)], Box(["who": "p-2"]),
                                  profiles: [(id: "p-1", name: "Coding"), (id: "p-2", name: "Writing")], height: 120)
        defer { offered.close() }
        #expect(!offered.has("p-2"), "with profiles to offer the id is not shown raw")
        #expect(offered.elements().contains { MacE2E.role($0) == "AXPopUpButton" })
    }

    // MARK: List field

    // The list editor's Add, Paste JSON, Apply, Cancel and trash buttons are
    // borderless AppKit buttons: a mouse press on one is tracked in a nested
    // event loop that a test can't feed, so they are pressed through
    // accessibility. Its rows are plain SwiftUI buttons and take real clicks.

    private static let steps = field("steps", "Steps", .list, description: "Run in order.", items: [
        field("id", "", .autoID),
        field("title", "Title", .text, description: "Shown in the list."),
        field("body", "", .textarea),
        field("pinned", "Pinned", .boolean),
        field("weight", "Weight", .number),
        field("mode", "Mode", .select, options: [PsmithConfigOption(value: "fast", label: "Fast"), PsmithConfigOption(value: "slow", label: "")]),
        field("reviewer", "Reviewer", .profilePicker),
    ])

    @Test
    func aListFieldAddsARowWithItsIDEditsItAndDeletesIt() async throws {
        let box = Box()
        let bench = await mount([Self.steps], box, height: 900)
        defer { bench.close() }
        #expect(bench.has("None yet."))
        #expect(bench.has("Run in order."))

        await bench.press("Add")
        var rows = try #require(box.config["steps"] as? [[String: Any]])
        try #require(rows.count == 1)
        let id = try #require(rows[0]["id"] as? String)
        #expect(id.count == 36, "an id is filled once, when the row is made")
        #expect(rows[0]["pinned"] as? Bool == false)
        #expect(rows[0]["title"] as? String == "")
        await bench.waitForLabel("Untitled")
        #expect(bench.has("Shown in the list."), "a new row opens")
        #expect(bench.has("body"), "an item field with no display name is titled by its key")
        #expect(!bench.has("None yet."))

        // Title, weight, then the reviewer as plain text: no profiles are offered.
        let inputs = bench.fields()
        try #require(inputs.count == 3)
        await bench.type("Lint", into: inputs[0])
        await bench.type("3", into: inputs[1])
        await bench.type("profile-uuid-9", into: inputs[2])
        guard await bench.waitFor("no body editor", { bench.editors().count == 1 }) else { return }
        await bench.type("Run the linter.", into: bench.editors()[0])
        let pinned = try #require(switches(bench).first)
        await bench.press(pinned)
        rows = try #require(box.config["steps"] as? [[String: Any]])
        #expect(rows[0]["title"] as? String == "Lint")
        #expect(rows[0]["weight"] as? String == "3")
        #expect(rows[0]["reviewer"] as? String == "profile-uuid-9")
        #expect(rows[0]["body"] as? String == "Run the linter.")
        #expect(rows[0]["pinned"] as? Bool == true)
        #expect(rows[0]["id"] as? String == id, "edits keep the row's id")
        await bench.waitForLabel("Lint")
        bench.snapshot("row-open")

        await bench.click("Lint")
        await bench.waitFor("the row never closed") { bench.fields().isEmpty }
        await bench.press("Add")
        await bench.waitFor("the second row never opened") { bench.fields().count == 3 }
        #expect((box.config["steps"] as? [[String: Any]])?.count == 2)
        #expect(bench.fields()[0].stringValue == "", "only the new row is open")

        await bench.press("Delete Lint")
        rows = try #require(box.config["steps"] as? [[String: Any]])
        #expect(rows.count == 1)
        #expect(rows[0]["id"] as? String != id)
        await bench.press("Delete Untitled")
        await bench.waitForLabel("None yet.")
    }

    @Test
    func storedRowsShowNumbersAsTextAndOfferProfilesWhenThereAreSome() async throws {
        let box = Box(["steps": [
            ["title": "  ", "body": "Only a body", "weight": 4, "mode": "slow", "reviewer": "p-2"],
            ["title": "Second", "weight": 0.5],
        ]])
        let bench = await mount([Self.steps], box, profiles: [(id: "p-1", name: "Coding"), (id: "p-2", name: "Writing")], height: 900)
        defer { bench.close() }
        #expect(bench.control("Only a body") != nil, "a blank title is passed over for the first real text")
        await bench.click("Only a body")
        await bench.waitFor("the row never opened") { bench.fields().count == 2 }
        #expect(bench.fields().map(\.stringValue) == ["  ", "4"], "title and weight; the reviewer is a menu now")
        #expect(bench.elements().filter { MacE2E.role($0) == "AXPopUpButton" }.count == 2, "mode and reviewer")
        bench.snapshot("stored-row")

        // Rows with no id are told apart by position.
        await bench.click("Second")
        await bench.waitFor("the second row never took over") { bench.fields().map(\.stringValue) == ["Second", "0.5"] }
        await bench.type("Renamed", into: bench.fields()[0])
        let rows = try #require(box.config["steps"] as? [[String: Any]])
        #expect(rows[1]["title"] as? String == "Renamed")
        #expect(rows[0]["body"] as? String == "Only a body")
    }

    @Test
    func pastedRowsReplaceTheListOrSayWhyNot() async throws {
        let box = Box(["steps": [["id": "old", "title": "Old"]]])
        let bench = await mount([Self.steps], box, height: 900)
        defer { bench.close() }
        await bench.press("Paste JSON")
        await bench.waitForLabel("Paste a JSON array of rows. Replaces everything above.")
        #expect(!bench.isEnabled("Apply"))
        guard await bench.waitFor("no paste editor", { bench.editors().count == 1 }) else { return }

        await bench.profilesTypeVerbatim("[{", into: bench.editors()[0])
        await bench.press("Apply")
        await bench.waitForLabel(containing: "Not valid JSON:")
        await bench.profilesTypeVerbatim(#"{"other": true}"#, into: bench.editors()[0])
        await bench.press("Apply")
        await bench.waitForLabel("Expected a JSON array of objects.")
        #expect((box.config["steps"] as? [[String: Any]])?.first?["id"] as? String == "old", "nothing is applied unless it all parses")
        bench.snapshot("paste-error")

        await bench.profilesTypeVerbatim(#"[{"title": "One"}, {"id": "kept", "title": "Two"}, {"id": "", "title": "Three"}]"#, into: bench.editors()[0])
        await bench.press("Apply")
        await bench.waitForNoLabel("Apply")
        var rows = try #require(box.config["steps"] as? [[String: Any]])
        #expect(rows.map { $0["title"] as? String } == ["One", "Two", "Three"])
        #expect((rows[0]["id"] as? String)?.count == 36, "a row pasted without an id gets one")
        #expect(rows[1]["id"] as? String == "kept")
        #expect((rows[2]["id"] as? String)?.count == 36, "an empty id counts as none")

        await bench.press("Paste JSON")
        guard await bench.waitFor("no paste editor", { bench.editors().count == 1 }) else { return }
        await bench.profilesTypeVerbatim(#"{"steps": [{"title": "Wrapped"}]}"#, into: bench.editors()[0])
        await bench.press("Apply")
        await bench.waitForNoLabel("Apply")
        rows = try #require(box.config["steps"] as? [[String: Any]])
        #expect(rows.map { $0["title"] as? String } == ["Wrapped"])

        await bench.press("Paste JSON")
        guard await bench.waitFor("no paste editor", { bench.editors().count == 1 }) else { return }
        await bench.profilesTypeVerbatim("[]", into: bench.editors()[0])
        await bench.press("Cancel")
        await bench.waitForNoLabel("Apply")
        #expect((box.config["steps"] as? [[String: Any]])?.count == 1, "cancel leaves the rows alone")
        await bench.press("Paste JSON")
        guard await bench.waitFor("no paste editor", { bench.editors().count == 1 }) else { return }
        #expect(bench.editors()[0].string.isEmpty, "a cancelled paste is not kept")
        await bench.press("Paste JSON")
        await bench.waitForNoLabel("Apply")
    }
}
