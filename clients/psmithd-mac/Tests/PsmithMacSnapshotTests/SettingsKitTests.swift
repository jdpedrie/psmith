import Testing
import AppKit
import SwiftUI
import Observation
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// What the kit's controls write, held where a test can read it.
@Observable
@MainActor
final class SettingsKitState {
    var stepped = 0.5
    var smooth = 0.5
    var count = 5
    var notes = ""
    var secret = ""
    var removed = 0
    var retried = 0
    var answers: [String] = []
    var saves = 0
    var discards = 0
    var saving = false
    var canSave = true
    var segment = "day"
    var tab = 1
    var back: [String] = []
    var search = ""
    var checked = false
    var added = 0
}

/// One of each shared Settings control, on a page shaped like a pane.
private struct SettingsKitBoard: View {
    @Bindable var s: SettingsKitState

    var body: some View {
        SKSplit(sideWidth: 200) {
            SKListHeader(text: "Records")
            SKListItem(title: "First", subtitle: "muted", selected: false, muted: true, action: { s.answers.append("first") },
                       lead: { SKDot(color: SK.green) }, trail: { SKChip(text: "On") })
            SKAddItem(title: "Add record…", selected: s.added > 0) { s.added += 1 }
        } detail: {
            SKBreadcrumb(parts: [("Providers", { s.back.append("providers") }), ("Anthropic", { s.back.append("anthropic") })], current: "Claude")
            SKPageHead(title: "Kit", subtitle: "Every shared control") { SKChip.synced }
            SKSubtabs(options: [(1, "One"), (2, "Two"), (3, "Three")], selection: $s.tab)
            SKBanner(.error, "Couldn't save", message: "The server said no.")
            SKBanner(kind: .warning, title: "The last test failed") {
                Button("Retry") { s.retried += 1 }.skButton(small: true)
            }
            SKBanner(.ok, "Connected")
            SKBanner(.info, "Synced to your account", message: "Other devices pick this up.")
            SKGroup("Controls") {
                SKRow("Stepped", detail: "Quarters.") {
                    SKSlider(value: $s.stepped, range: 0...1, step: 0.25, width: 200, ticks: 5).accessibilityLabel("Stepped")
                }
                SKRow("Smooth") {
                    SKSlider(value: $s.smooth, range: 0...10, width: 160).accessibilityLabel("Smooth")
                }
                SKRow("Count") { SKStepper(value: $s.count, range: 0...10, step: 4) }
                SKRow("Range") {
                    SKSegmented(options: [("day", "Day"), ("week", "Week")], selection: $s.segment, fill: true).frame(width: 220)
                }
                SKRow("Search") { SKSearchField(placeholder: "Find a record", text: $s.search).frame(width: 220) }
                SKRow("Pop-up", detail: "Never opened in a test.") {
                    SKPopup(value: "Choice", minWidth: 120) { Button("Choice") {} }
                }
                SKRow("Key") { SKSecretField(isSaved: true, draft: $s.secret, onRemove: { s.removed += 1 }) }
                SKRow("New key") { SKSecretField(isSaved: false, draft: .constant("")) }
                SKRawRow { SKCheckbox(title: "Checked", isOn: $s.checked) }
                SKRawRow(vertical: 10) {
                    SKTextArea(text: $s.notes, lines: 3, label: "Notes", placeholder: "Notes for the model")
                }
                SKRawRow(vertical: 10) {
                    SKTextArea(text: .constant("fixed = width"), lines: 2, mono: true)
                }
            } trailing: {
                SKChip.thisMac
            } footer: {
                Text("A footnote under the group.")
            }
            SKConfirmStrip(question: "Delete it?", detail: "This can't be undone.", confirmLabel: "Delete Record",
                           onCancel: { s.answers.append("cancel") }, onConfirm: { s.answers.append("confirm") })
                .padding(.bottom, 12)
            SKChoiceStrip(title: "Deleted", detail: "Keep the vectors or drop them.", secondaryLabel: "Keep", primaryLabel: "Drop",
                          onSecondary: { s.answers.append("keep") }, onPrimary: { s.answers.append("drop") })
        } bottom: {
            SKSaveBar(summary: "Name changed", note: "Applies to new conversations.", saving: s.saving, canSave: s.canSave,
                      onDiscard: { s.discards += 1 }, onSave: { s.saves += 1 })
        }
        .background(SK.window)
    }
}

@Suite(.serialized)
@MainActor
struct SettingsKitTests {
    static let size = CGSize(width: 1052, height: 1240)

    private func mount(_ state: SettingsKitState = SettingsKitState()) async -> (Bench, SettingsKitState) {
        (await Bench.mount(SettingsKitBoard(s: state), size: Self.size), state)
    }

    private func slider(_ bench: Bench, _ name: String) throws -> CGRect {
        let e = try #require(bench.elements().first { MacE2E.role($0) == "AXSlider" && MacE2E.name($0) == name }, "no slider \(name)")
        return try #require(bench.frame(e))
    }

    // MARK: Pure

    @Test
    func aHexColorIsItsThreeBytesInSRGB() throws {
        let c = try #require(NSColor(Color(hex: 0x4C96D9)).usingColorSpace(.sRGB))
        #expect(abs(c.redComponent - 0x4C / 255.0) < 0.002)
        #expect(abs(c.greenComponent - 0x96 / 255.0) < 0.002)
        #expect(abs(c.blueComponent - 0xD9 / 255.0) < 0.002)
        #expect(c.alphaComponent == 1)
        let faint = try #require(NSColor(Color(hex: 0xFFFFFF, opacity: 0.25)).usingColorSpace(.sRGB))
        #expect(abs(faint.alphaComponent - 0.25) < 0.002)
    }

    @Test
    func theChevronIsDrawnOnTheBoardsTwentyUnitGrid() {
        let up = SKChevron(up: true).path(in: CGRect(x: 0, y: 0, width: 20, height: 20)).boundingRect
        #expect(up == CGRect(x: 5, y: 7, width: 10, height: 5))
        let down = SKChevron(up: false).path(in: CGRect(x: 0, y: 0, width: 10, height: 10)).boundingRect
        #expect(down == CGRect(x: 2.5, y: 4, width: 5, height: 2.5), "half the box, half the size")
    }

    // MARK: Events

    @Test
    func aSliderFollowsTheDragSnapsToItsStepAndStopsAtItsEnds() async throws {
        let (bench, s) = await mount()
        defer { bench.close() }
        let stepped = try slider(bench, "Stepped")
        func at(_ r: CGRect, _ fraction: CGFloat) -> CGPoint { CGPoint(x: r.minX + r.width * fraction, y: r.midY) }
        await bench.drag(from: at(stepped, 0.5), to: at(stepped, 0.8))
        #expect(s.stepped == 0.75, "0.8 is nearest the 0.75 step")
        await bench.drag(from: at(stepped, 0.75), to: at(stepped, 1.4))
        #expect(s.stepped == 1)
        await bench.drag(from: at(stepped, 0.9), to: at(stepped, -0.3))
        #expect(s.stepped == 0)
        // A click is a drag that doesn't move.
        await bench.click(at: at(stepped, 0.5))
        #expect(s.stepped == 0.5)

        let smooth = try slider(bench, "Smooth")
        await bench.drag(from: at(smooth, 0.5), to: at(smooth, 0.3))
        #expect(abs(s.smooth - 3) < 0.15, "no step: the value under the pointer, got \(s.smooth)")
    }

    @Test
    func theStepperStepsWithinItsRangeAndTakesATypedNumber() async throws {
        let (bench, s) = await mount()
        defer { bench.close() }
        await bench.click("Increase")
        #expect(s.count == 9)
        await bench.click("Increase")
        #expect(s.count == 10, "stops at the top of the range")
        await bench.click("Decrease")
        await bench.click("Decrease")
        #expect(s.count == 2)
        await bench.click("Decrease")
        #expect(s.count == 0, "stops at the bottom")
        // The stepper's number field is the first on the page.
        await bench.type("7", into: try #require(bench.fields().first))
        await bench.commit()
        #expect(s.count == 7)
    }

    @Test
    func theTextAreaTakesTypingAndTheFieldsTheirText() async throws {
        let (bench, s) = await mount()
        defer { bench.close() }
        let editors = bench.editors()
        #expect(editors.count == 2)
        await bench.type("Two lines\nof notes", into: try #require(editors.first))
        #expect(s.notes == "Two lines\nof notes")

        await bench.fill("Find a record", "anth")
        #expect(s.search == "anth")
        await bench.fill("Secret", "sk-new")
        #expect(s.secret == "sk-new")
        #expect(bench.fields().filter { $0.accessibilityLabel() == "Secret" }.allSatisfy { $0 is NSSecureTextField }, "a key is typed hidden")
        await bench.click("Remove")
        #expect(s.removed == 1)
        #expect(bench.all("Remove").count == 1, "a key that isn't saved has nothing to remove")
        #expect(bench.all("Saved", text: true).count == 1)
    }

    @Test
    func stripsBannersAndTheSaveBarCallBackWhatWasClicked() async throws {
        let (bench, s) = await mount()
        defer { bench.close() }
        await bench.click("Retry")
        #expect(s.retried == 1)
        await bench.click("Cancel")
        await bench.click("Delete Record")
        await bench.click("Keep")
        await bench.click("Drop")
        #expect(s.answers == ["cancel", "confirm", "keep", "drop"])

        #expect(bench.has("Applies to new conversations."))
        await bench.click("Discard")
        await bench.click("Save")
        #expect(s.discards == 1 && s.saves == 1)
        await bench.key(1, "s", modifiers: .command)
        #expect(s.saves == 2, "⌘S saves")

        s.canSave = false
        await bench.pump(0.2)
        #expect(!bench.isEnabled("Save"), "a value the server would refuse can't be saved")
        #expect(bench.isEnabled("Discard"))
        await bench.click("Save")
        #expect(s.saves == 2)

        s.canSave = true
        s.saving = true
        await bench.waitForLabel("Saving…")
        #expect(!bench.isEnabled("Saving…") && !bench.isEnabled("Discard"), "nothing to click while a save is out")
    }

    @Test
    func tabsSegmentsTheCheckboxAndTheListSelectWhatWasClicked() async throws {
        let (bench, s) = await mount()
        defer { bench.close() }
        #expect(Bench.isSelected(bench.control("One")))
        await bench.click("Three")
        #expect(s.tab == 3)
        await bench.waitFor("the tab's mark didn't move") { Bench.isSelected(bench.control("Three")) && !Bench.isSelected(bench.control("One")) }

        await bench.click("Week")
        #expect(s.segment == "week")
        #expect(Bench.isSelected(bench.control("Week")))

        #expect(bench.value("Checked") == "0")
        await bench.click("Checked")
        #expect(s.checked)
        #expect(bench.value("Checked") == "1")

        await bench.click(try #require(bench.control(containing: "First")))
        await bench.click("Add record…")
        #expect(s.answers == ["first"])
        #expect(s.added == 1)

        // Every part of the breadcrumb but the last goes back; ⌘[ is the nearest.
        await bench.click("Providers")
        await bench.click("Anthropic")
        #expect(s.back == ["providers", "anthropic"])
        await bench.key(33, "[", modifiers: .command)
        #expect(s.back == ["providers", "anthropic", "anthropic"])
        bench.snapshot("board")
    }
}
