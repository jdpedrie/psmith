import Foundation
import SwiftUI
import Testing
@testable import PsmithKit
@testable import PsmithUI

/// PluginConfigForm and ListFieldEditor: how a typed value lands in the
/// config dictionary, how defaults show, and the list editor's rows.
@Suite("Plugin config form logic")
@MainActor
struct PluginConfigFormLogicTests {

    func form(_ box: Box<[String: Any]>, fields: [PsmithConfigField] = []) -> PluginConfigForm {
        PluginConfigForm(fields: fields, config: box.binding)
    }

    // MARK: - Grouping

    @Test("ungrouped fields come first, then categories in first-seen order, fields in order within each")
    func grouping() {
        let fields = [
            field("a", .text, category: "Tools"),
            field("b", .text),
            field("c", .text, category: "Limits"),
            field("d", .text, category: "Tools"),
            field("e", .text),
        ]
        let groups = form(Box([:]), fields: fields).groupedFields()
        #expect(groups.map(\.0) == ["", "Tools", "Limits"])
        #expect(groups.map { $0.1.map(\.name) } == [["b", "e"], ["a", "d"], ["c"]])

        let named = form(Box([:]), fields: [field("x", .text, category: "Z"), field("y", .text, category: "A")])
        #expect(named.groupedFields().map(\.0) == ["Z", "A"])
        #expect(form(Box([:])).groupedFields().isEmpty)
    }

    // MARK: - Number

    @Test("number field: whole numbers store as Int, fractions as Double, junk as text, blank reverts to default")
    func numberCoercion() {
        let box = Box<[String: Any]>([:])
        let f = field("n", .number, defaultJSON: "5")
        let b = form(box).numberBinding(f)
        #expect(b.wrappedValue == "5")

        b.wrappedValue = " 12 "
        #expect(box.value["n"] as? Int == 12)
        #expect(b.wrappedValue == "12")

        b.wrappedValue = "3.0"
        #expect(box.value["n"] is Int)
        #expect(box.value["n"] as? Int == 3)

        b.wrappedValue = "0.25"
        #expect(box.value["n"] as? Double == 0.25)
        #expect(b.wrappedValue == "0.25")

        b.wrappedValue = "-7"
        #expect(box.value["n"] as? Int == -7)

        b.wrappedValue = "1e30"
        #expect(box.value["n"] as? Double == 1e30)
        #expect(!(box.value["n"] is Int))

        b.wrappedValue = "twelve"
        #expect(box.value["n"] as? String == "twelve")
        #expect(b.wrappedValue == "twelve")

        b.wrappedValue = "   "
        #expect(box.value["n"] == nil)
        #expect(b.wrappedValue == "5")
    }

    @Test("number display: stored doubles drop a zero fraction; no value and no default is blank")
    func numberDisplay() {
        let box = Box<[String: Any]>(["n": 4.0])
        let f = form(box)
        #expect(f.numberBinding(field("n", .number)).wrappedValue == "4")
        box.value["n"] = 4.5
        #expect(f.numberBinding(field("n", .number)).wrappedValue == "4.5")
        #expect(f.numberBinding(field("missing", .number)).wrappedValue == "")
        #expect(f.formatNumber(2) == "2")
        #expect(f.formatNumber(-2.75) == "-2.75")
        #expect(f.formatNumber(1e30) == "1e+30")
    }

    // MARK: - Defaults

    @Test("defaults decode from JSON by type")
    func defaults() {
        let f = form(Box([:]))
        #expect(f.decodeDefaultString(field("s", .text, defaultJSON: #""hello""#)) == "hello")
        #expect(f.decodeDefaultString(field("i", .number, defaultJSON: "42")) == "42")
        #expect(f.decodeDefaultString(field("d", .number, defaultJSON: "1.5")) == "1.5")
        #expect(f.decodeDefaultString(field("b", .boolean, defaultJSON: "true")) == "true")
        #expect(f.decodeDefaultString(field("none", .text)) == nil)
        #expect(f.decodeDefaultString(field("obj", .text, defaultJSON: #"{"a":1}"#)) == nil)
        #expect(f.decodeDefaultString(field("bad", .text, defaultJSON: "not json")) == nil)

        #expect(f.decodeDefaultBool(field("b", .boolean, defaultJSON: "true")) == true)
        #expect(f.decodeDefaultBool(field("b", .boolean, defaultJSON: "false")) == false)
        #expect(f.decodeDefaultBool(field("b", .boolean)) == nil)
        #expect(f.decodeDefaultBool(field("b", .boolean, defaultJSON: #""yes""#)) == nil)
    }

    // MARK: - Text, boolean, select

    @Test("text field shows the default until typed, then stores verbatim (an empty string is a value)")
    func textBinding() {
        let box = Box<[String: Any]>([:])
        let b = form(box).textBinding(field("t", .text, defaultJSON: #""dflt""#))
        #expect(b.wrappedValue == "dflt")
        b.wrappedValue = "  typed  "
        #expect(box.value["t"] as? String == "  typed  ")
        b.wrappedValue = ""
        #expect(box.value["t"] as? String == "")
        #expect(b.wrappedValue == "")
    }

    @Test("boolean field: stored value, else default, else off")
    func booleanBinding() {
        let box = Box<[String: Any]>([:])
        let f = form(box)
        #expect(f.booleanBinding(field("on", .boolean, defaultJSON: "true")).wrappedValue == true)
        #expect(f.booleanBinding(field("plain", .boolean)).wrappedValue == false)
        let b = f.booleanBinding(field("on", .boolean, defaultJSON: "true"))
        b.wrappedValue = false
        #expect(box.value["on"] as? Bool == false)
        #expect(b.wrappedValue == false)
    }

    @Test("select field: stored value, else default, else the first option")
    func selectBinding() {
        let opts = [PsmithConfigOption(value: "a", label: "Alpha"), PsmithConfigOption(value: "b", label: "")]
        let box = Box<[String: Any]>([:])
        let f = form(box)
        #expect(f.selectBinding(field("s", .select, options: opts)).wrappedValue == "a")
        #expect(f.selectBinding(field("s", .select, defaultJSON: #""b""#, options: opts)).wrappedValue == "b")
        #expect(f.selectBinding(field("s", .select)).wrappedValue == "")
        let b = f.selectBinding(field("s", .select, options: opts))
        b.wrappedValue = "b"
        #expect(box.value["s"] as? String == "b")
        #expect(b.wrappedValue == "b")

        let sel = field("s", .select, options: opts)
        #expect(selectFieldLabel(sel, selection: "a") == "Alpha")
        #expect(selectFieldLabel(sel, selection: "b") == "b")
        #expect(selectFieldLabel(sel, selection: "gone") == "gone")
        #expect(selectFieldLabel(sel, selection: "") == "(choose)")
    }

    // MARK: - Model picker

    @Test("model picker selection needs both ids")
    func pickerSelection() {
        let box = Box<[String: Any]>(["m": ["provider_id": "p", "model_id": "x"]])
        let f = form(box)
        let sel = f.pickerSelection(for: field("m", .modelPicker))
        #expect(sel?.providerID == "p" && sel?.modelID == "x")
        box.value["m"] = ["provider_id": "p", "model_id": ""]
        #expect(f.pickerSelection(for: field("m", .modelPicker)) == nil)
        box.value["m"] = ["model_id": "x"]
        #expect(f.pickerSelection(for: field("m", .modelPicker)) == nil)
        box.value["m"] = "x"
        #expect(f.pickerSelection(for: field("m", .modelPicker)) == nil)
        #expect(f.pickerSelection(for: field("absent", .modelPicker)) == nil)
    }

    @Test("model picker offers only models with every required capability; unknown capabilities don't qualify")
    func modelPickerFilter() {
        let all = [
            testModel("p", "plain", capabilities: caps(streaming: true)),
            testModel("p", "painter", capabilities: caps(streaming: true, generatesImages: true)),
            testModel("p", "thinker", capabilities: caps(streaming: true, thinking: true, toolUse: true, vision: true, promptCaching: true)),
            testModel("p", "unknown"),
        ]
        func names(_ f: PsmithModelPickerFilter?) -> [String] { modelPickerMatches(all, filter: f).map(\.modelID) }
        #expect(names(nil) == ["plain", "painter", "thinker", "unknown"])
        #expect(names(PsmithModelPickerFilter()) == ["plain", "painter", "thinker", "unknown"])
        #expect(names(PsmithModelPickerFilter(requiresStreaming: true)) == ["plain", "painter", "thinker"])
        #expect(names(PsmithModelPickerFilter(requiresGeneratesImages: true)) == ["painter"])
        #expect(names(PsmithModelPickerFilter(requiresThinking: true)) == ["thinker"])
        #expect(names(PsmithModelPickerFilter(requiresToolUse: true)) == ["thinker"])
        #expect(names(PsmithModelPickerFilter(requiresVision: true)) == ["thinker"])
        #expect(names(PsmithModelPickerFilter(requiresPromptCaching: true)) == ["thinker"])
        #expect(names(PsmithModelPickerFilter(requiresThinking: true, requiresGeneratesImages: true)).isEmpty)
    }

    @Test("model picker label and empty hint")
    func modelPickerLabels() {
        let all = [testModel("p", "m1", name: "Model One")]
        #expect(modelPickerCurrentLabel((providerID: "p", modelID: "m1"), in: all) == "Model One")
        #expect(modelPickerCurrentLabel((providerID: "other", modelID: "m1"), in: all) == "m1")
        #expect(modelPickerCurrentLabel(nil, in: all) == "(choose model)")
        #expect(modelPickerEmptyHint(filter: nil) == "No models configured. Add one under Providers.")
        #expect(modelPickerEmptyHint(filter: PsmithModelPickerFilter(requiresVision: true))
            == "No models configured. Add one under Providers.")
        #expect(modelPickerEmptyHint(filter: PsmithModelPickerFilter(requiresGeneratesImages: true))
            .hasPrefix("No image-generating models configured."))
    }

    // MARK: - List editor

    static let packs = field("packs", .list, items: [
        field("id", .autoID), field("name", .text), field("body", .textarea), field("pinned", .boolean),
    ])

    func editor(_ box: Box<[String: Any]>, _ f: PsmithConfigField = packs) -> ListFieldEditor {
        ListFieldEditor(field: f, config: box.binding)
    }

    @Test("a new row has an id, blank text and false flags; add appends it")
    func addRow() {
        let row = ListFieldEditor.newRow(for: Self.packs)
        #expect(UUID(uuidString: row["id"] as? String ?? "") != nil)
        #expect(row["name"] as? String == "")
        #expect(row["body"] as? String == "")
        #expect(row["pinned"] as? Bool == false)
        #expect(row.count == 4)

        let box = Box<[String: Any]>([:])
        let e = editor(box)
        #expect(e.rows.isEmpty)
        e.addRow()
        e.addRow()
        #expect(e.rows.count == 2)
        #expect(e.rows[0]["id"] as? String != e.rows[1]["id"] as? String)
    }

    @Test("row bindings edit one cell; out-of-range indexes are inert")
    func rowBindings() {
        let box = Box<[String: Any]>(["packs": [
            ["id": "r1", "name": "One", "pinned": true, "count": 3, "ratio": 1.5],
            ["id": "r2", "name": "Two"],
        ]])
        let e = editor(box)
        let name = e.stringBinding(field("name", .text), index: 1)
        #expect(name.wrappedValue == "Two")
        name.wrappedValue = "Deux"
        #expect(e.rows[1]["name"] as? String == "Deux")
        #expect(e.rows[0]["name"] as? String == "One")
        #expect(e.stringBinding(field("count", .number), index: 0).wrappedValue == "3")
        #expect(e.stringBinding(field("ratio", .number), index: 0).wrappedValue == "1.5")
        #expect(e.stringBinding(field("absent", .text), index: 0).wrappedValue == "")

        let pinned = e.boolBinding(field("pinned", .boolean), index: 1)
        #expect(pinned.wrappedValue == false)
        #expect(e.boolBinding(field("pinned", .boolean), index: 0).wrappedValue == true)
        pinned.wrappedValue = true
        #expect(e.rows[1]["pinned"] as? Bool == true)

        let ghost = e.stringBinding(field("name", .text), index: 9)
        #expect(ghost.wrappedValue == "")
        ghost.wrappedValue = "nobody"
        let ghostFlag = e.boolBinding(field("pinned", .boolean), index: 9)
        #expect(ghostFlag.wrappedValue == false)
        ghostFlag.wrappedValue = true
        #expect(e.rows.count == 2)
    }

    @Test("remove drops the row at the index and ignores a bad index")
    func removeRow() {
        let box = Box<[String: Any]>(["packs": [["id": "r1"], ["id": "r2"], ["id": "r3"]]])
        let e = editor(box)
        e.removeRow(at: 1)
        #expect(e.rows.map { $0["id"] as? String } == ["r1", "r3"])
        e.removeRow(at: 5)
        e.removeRow(at: -1)
        #expect(e.rows.count == 2)
    }

    @Test("row key prefers the auto id; summary is the first non-blank text")
    func rowKeyAndSummary() {
        let e = editor(Box([:]))
        #expect(e.rowKey(["id": "abc", "name": "n"], index: 4) == "abc")
        #expect(e.rowKey(["id": "", "name": "n"], index: 4) == "index-4")
        #expect(e.rowKey(["name": "n"], index: 0) == "index-0")
        let noID = editor(Box([:]), field("l", .list, items: [field("name", .text)]))
        #expect(noID.rowKey(["id": "abc"], index: 2) == "index-2")

        #expect(e.summary(["id": "abc", "name": "Runbook", "body": "text"]) == "Runbook")
        #expect(e.summary(["id": "abc", "name": "   ", "body": "Body text"]) == "Body text")
        #expect(e.summary(["id": "abc", "name": "", "pinned": true]) == "Untitled")
        #expect(e.summary([:]) == "Untitled")
    }

    @Test("paste accepts a bare array or one wrapped under the field's name, and backfills ids")
    func pasteAccepts() throws {
        func rows(_ text: String) throws -> [[String: Any]] {
            guard case .rows(let r) = ListFieldEditor.parsePaste(text, field: Self.packs) else {
                Issue.record("expected rows for \(text)")
                return []
            }
            return r
        }
        let bare = try rows(#"[{"id":"keep","name":"A"},{"name":"B"},{"id":"","name":"C"}]"#)
        #expect(bare.map { $0["name"] as? String } == ["A", "B", "C"])
        #expect(bare[0]["id"] as? String == "keep")
        #expect(UUID(uuidString: bare[1]["id"] as? String ?? "") != nil)
        #expect(UUID(uuidString: bare[2]["id"] as? String ?? "") != nil)

        let wrapped = try rows(#"{"packs":[{"id":"x","name":"W"}],"other":1}"#)
        #expect(wrapped.count == 1 && wrapped[0]["name"] as? String == "W")
        #expect(try rows("[]").isEmpty)

        // No auto id in the schema: rows pass through untouched.
        guard case .rows(let plain) = ListFieldEditor.parsePaste(
            #"[{"name":"A"}]"#, field: field("l", .list, items: [field("name", .text)])) else {
            Issue.record("expected rows")
            return
        }
        #expect(plain[0]["id"] == nil)
    }

    @Test("paste refuses other shapes and bad JSON with a message")
    func pasteRefuses() {
        func failure(_ text: String) -> String? {
            if case .failure(let m) = ListFieldEditor.parsePaste(text, field: Self.packs) { return m }
            return nil
        }
        #expect(failure(#"{"wrong":[{"name":"A"}]}"#) == "Expected a JSON array of objects.")
        #expect(failure("[1,2,3]") == "Expected a JSON array of objects.")
        #expect(failure(#"{"packs":"nope"}"#) == "Expected a JSON array of objects.")
        #expect(failure("[{").map { $0.hasPrefix("Not valid JSON: ") } == true)
        #expect(failure("").map { $0.hasPrefix("Not valid JSON: ") } == true)
    }
}
