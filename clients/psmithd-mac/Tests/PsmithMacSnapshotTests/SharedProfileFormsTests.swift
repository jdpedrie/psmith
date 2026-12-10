import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The shared profile card picker (`ProfilePickerRow` and its cards) on a
/// view model loaded from a fake server.
@Suite(.serialized)
@MainActor
struct SharedProfileFormsTests {
    @Observable
    final class Box<Value> {
        var value: Value
        init(_ value: Value) { self.value = value }
    }

    private struct PickerHost: View {
        let model: ProfilesViewModel
        @Bindable var selected: Box<String?>
        var none = false
        var parents = false
        var exclude: String?
        let opened: Box<[String]>
        var body: some View {
            ProfilePickerRow(model: model, selectedID: $selected.value, includeNoneOption: none, allowParentOnly: parents,
                             excludeID: exclude) { opened.value.append($0) }
                .padding(20)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .background(SK.window)
        }
    }

    private func cards(_ bench: Bench) -> [String] {
        bench.elements().filter { MacE2E.role($0) == "AXButton" }.map(MacE2E.name)
    }

    @Test
    func thePickerPutsFavoritesFirstAndHidesTemplatesUnlessAskedFor() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let world = BenchWorld(profiles: fake)
        await world.app.profiles.load()
        let selected = Box<String?>("p-coding")
        let opened = Box<[String]>([])
        let bench = await world.mount(PickerHost(model: world.app.profiles, selected: selected, opened: opened), size: CGSize(width: 900, height: 180))
        defer { bench.close() }
        #expect(cards(bench) == [
            "Writing, Long-form drafts.",
            "Code Review, Coding / Shared Defaults, Reads a diff line by line.",
            "Coding, Shared Defaults, Reviews and refactors.",
        ], "the favorite first, then by name; the parent-only template is left out")
        #expect(bench.fields().isEmpty, "no filter for a handful")
        bench.snapshot("picker")

        await bench.click("Writing, Long-form drafts.")
        #expect(selected.value == "p-writing")

        let parents = await world.mount(PickerHost(model: world.app.profiles, selected: Box<String?>(nil), none: true, parents: true,
                                                   exclude: "p-coding", opened: opened), size: CGSize(width: 900, height: 180))
        defer { parents.close() }
        #expect(cards(parents) == [
            "Standalone, No parent profile.",
            "Writing, Long-form drafts.",
            "Code Review, Coding / Shared Defaults, Reads a diff line by line.",
            "Shared Defaults, PARENT, House rules every profile starts from.",
        ], "a parent picker offers None and templates, and not the profile being edited")
        parents.snapshot("parent-picker")
    }

    @Test
    func aParentPickersNoneCardClearsTheChoice() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let world = BenchWorld(profiles: fake)
        await world.app.profiles.load()
        let selected = Box<String?>("p-writing")
        let bench = await world.mount(PickerHost(model: world.app.profiles, selected: selected, none: true, parents: true, opened: Box<[String]>([])),
                                      size: CGSize(width: 900, height: 180))
        defer { bench.close() }
        await bench.click("Standalone, No parent profile.")
        #expect(selected.value == nil)
        await bench.click("Code Review, Coding / Shared Defaults, Reads a diff line by line.")
        #expect(selected.value == "p-review")
    }

    @Test
    func aCardsStarAndGearActWithoutSelectingTheCard() async throws {
        let fake = try ProfilesSettingsFake()
        defer { fake.stop() }
        let world = BenchWorld(profiles: fake)
        await world.app.profiles.load()
        let selected = Box<String?>(nil)
        let opened = Box<[String]>([])
        let bench = await world.mount(PickerHost(model: world.app.profiles, selected: selected, opened: opened), size: CGSize(width: 900, height: 180))
        defer { bench.close() }
        // The star and gear sit inside the card's own button, so they have
        // no accessibility element of their own: 12pt in from the card's
        // top right, the gear last.
        let card = try #require(bench.control("Coding, Shared Defaults, Reviews and refactors.").flatMap(bench.frame))
        await bench.click(at: CGPoint(x: card.maxX - 20, y: card.minY + 21))
        #expect(opened.value == ["p-coding"])
        await bench.click(at: CGPoint(x: card.maxX - 41, y: card.minY + 21))
        guard await bench.waitFor("the favorite never reached the server", { fake.updates.count == 1 }) else { return }
        #expect(fake.updates[0].id == "p-coding")
        #expect(fake.updates[0].hasFavorite && fake.updates[0].favorite)
        #expect(selected.value == nil, "neither selects the card")
        await bench.waitFor("the favorite didn't move to the front") { cards(bench).first == "Coding, Shared Defaults, Reviews and refactors." }
    }

    @Test
    func pastFourProfilesAFilterAppearsAndSaysWhenNothingMatches() async throws {
        var profiles = ProfilesSettingsFake.family()
        profiles.append(ProfilesSettingsFake.profile("p-notes", "Notes", description: "Meeting minutes."))
        profiles.append(ProfilesSettingsFake.profile("p-travel", "Travel", description: "Itineraries."))
        let fake = try ProfilesSettingsFake(profiles: profiles)
        defer { fake.stop() }
        let world = BenchWorld(profiles: fake)
        await world.app.profiles.load()
        let bench = await world.mount(PickerHost(model: world.app.profiles, selected: Box<String?>(nil), opened: Box<[String]>([])),
                                      size: CGSize(width: 1500, height: 220))
        defer { bench.close() }
        let filter = try #require(bench.fields().first)
        #expect(cards(bench).count == 5)
        await bench.type("MINUTES", into: filter)
        await bench.waitFor("the filter never applied") { cards(bench) == ["Notes, Meeting minutes."] }
        await bench.type("trav", into: filter)
        await bench.waitFor("the name filter never applied") { cards(bench) == ["Travel, Itineraries."] }
        await bench.type("zzz", into: filter)
        await bench.waitForLabel("No profiles match.")
        bench.snapshot("no-match")
    }
}
