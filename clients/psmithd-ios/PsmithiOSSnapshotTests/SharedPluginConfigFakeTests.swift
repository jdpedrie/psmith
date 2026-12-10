import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The per-plugin config page Info pushes for a conversation override, and
/// the add-plugin sheet, driven through their controls.
@MainActor
final class SharedPluginConfigFakeTests: FakeServerCase {
    private func field(_ name: String, _ type: PsmithConfigFieldType = .text, global: Bool = false) -> PsmithConfigField {
        PsmithConfigField(name: name, display: name.capitalized, description: "", type: type, defaultJSON: "",
                          options: [], required: false, global: global)
    }

    private func pluginType(_ name: String, display: String, description: String = "",
                            fields: [PsmithConfigField]) -> PsmithPluginType {
        PsmithPluginType(name: name, displayName: display, description: description,
                         capabilities: .init(configurable: !fields.isEmpty), configFields: fields)
    }

    /// Holds the draft the way PluginOverrideEditor does, and reports
    /// every write the page makes to it.
    private final class Draft {
        var config: [String: Any]
        var writes = 0
        init(_ config: [String: Any]) { self.config = config }
    }

    private func configPage(_ type: PsmithPluginType?, name: String = "notes", draft: Draft) {
        page {
            PluginConfigSubScreen(
                pluginName: name, pluginType: type,
                config: Binding(get: { draft.config }, set: { draft.config = $0; draft.writes += 1 }),
                availableModels: [], providerLabels: [:], providerTypes: [:], providerPresetIDs: [:])
        }
    }

    func testTheConfigPageEditsThePluginsOwnFieldsIntoTheDraft() async throws {
        let draft = Draft(["prefix": "old"])
        let notes = pluginType("notes", display: "Notes", description: "Keeps running notes on the chat.",
                               fields: [field("prefix"), field("api_key", global: true)])
        configPage(notes, draft: draft)
        await waitForLabel("Keeps running notes on the chat.")
        await waitForLabel("Prefix")
        XCTAssertFalse(hasText("Api_key"), "a global field belongs to Settings › Plugins, not a profile")

        let box = try XCTUnwrap(textFields().first { $0.text == "old" }, "the stored value isn't in its field")
        await type("new note", into: box)
        await waitFor("the edit never reached the draft") { (draft.config["prefix"] as? String) == "new note" }
        XCTAssertGreaterThan(draft.writes, 0)
    }

    func testAPluginWithOnlyGlobalFieldsPointsAtSettings() async throws {
        let draft = Draft([:])
        configPage(pluginType("search", display: "Web Search", fields: [field("api_key", global: true)]), draft: draft)
        await waitForLabel("This plugin has no per-profile fields. Its global settings live in Settings → Plugins.")
        XCTAssertTrue(textFields().isEmpty, "nothing to edit, so no field should show")
        XCTAssertEqual(draft.writes, 0)
    }

    func testAMissingDescriptorSaysSoInsteadOfAForm() async throws {
        let draft = Draft(["prefix": "kept"])
        configPage(nil, name: "gone_plugin", draft: draft)
        await waitForLabel("Plugin descriptor not loaded — pull back to refresh, then re-enter.")
        XCTAssertTrue(textFields().isEmpty)
        XCTAssertEqual(draft.config["prefix"] as? String, "kept")
    }

    // MARK: Add plugin sheet

    // The sheet brings its own NavigationStack, so it's mounted as the
    // window's root rather than pushed.
    func testTheAddSheetListsEachPluginAndHandsBackThePick() async throws {
        var picked: [String] = []
        let types = [pluginType("memory", display: "Memory", description: "Remembers facts across chats.", fields: []),
                     pluginType("dice", display: "Dice", fields: [])]
        mount(AddPluginSheet(types: types) { picked.append($0.name) }, app: app, convos: convos)
        await waitForLabel("Remembers facts across chats.")
        await waitForLabel("Add Plugin")
        await press(containing: "Dice")
        XCTAssertEqual(picked, ["dice"])
        await press(containing: "Memory")
        XCTAssertEqual(picked, ["dice", "memory"])
    }

    func testTheAddSheetSaysWhenEverythingIsAttached() async throws {
        var picked = 0
        mount(AddPluginSheet(types: []) { _ in picked += 1 }, app: app, convos: convos)
        await waitForLabel("Every available plugin is already attached.")
        await waitForElement("Cancel")
        XCTAssertEqual(picked, 0)
    }
}
