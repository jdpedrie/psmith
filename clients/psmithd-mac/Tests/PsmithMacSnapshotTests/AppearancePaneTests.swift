import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// The Appearance pane: every control here is this Mac's, and applies as
/// it changes.
@Suite(.serialized)
@MainActor
struct AppearancePaneTests {
    static let size = CGSize(width: 1052, height: 760)

    private func mount() async -> (Bench, BenchWorld) {
        let world = BenchWorld()
        world.themes.current = .slate
        world.preferences.fontScale = 1.0
        world.preferences.showTurnDetails = false
        let bench = await world.mount(AppearanceSettingsView(), size: Self.size)
        return (bench, world)
    }

    @Test
    func aThemeTileSetsTheThemeAndTakesTheCheck() async throws {
        let defaults = SettingsDefaultsGuard(SettingsDefaultsGuard.appearanceKeys)
        defer { defaults.restore() }
        let (bench, world) = await mount()
        defer { bench.close() }
        for theme in Theme.allThemes {
            #expect(bench.control(theme.name) != nil, "no tile for \(theme.name)")
        }
        #expect(Bench.isSelected(bench.control("Slate Pro")))

        await bench.click("Sage & Graphite")
        #expect(world.themes.current.id == "sage")
        #expect(UserDefaults.standard.string(forKey: "psmith.theme.id") == "sage", "the choice wasn't kept for the next launch")
        await bench.waitFor("the check didn't move") {
            Bench.isSelected(bench.control("Sage & Graphite")) && !Bench.isSelected(bench.control("Slate Pro"))
        }
        bench.snapshot("sage-selected")

        await bench.click("Nordic Mist")
        #expect(world.themes.current.id == "nordic")
    }

    @Test
    func theSizeSliderSnapsToTenthsAndResetPutsItBack() async throws {
        let defaults = SettingsDefaultsGuard(SettingsDefaultsGuard.appearanceKeys)
        defer { defaults.restore() }
        let (bench, world) = await mount()
        defer { bench.close() }
        #expect(bench.has("100%"))
        #expect(!bench.has("Reset"), "nothing to reset at the default size")
        let slider = try #require(bench.elements().first { MacE2E.role($0) == "AXSlider" })
        let track = try #require(bench.frame(slider))
        // 0.8 to 1.6 across the track: a quarter of the way is 100%.
        func point(_ scale: Double) -> CGPoint {
            CGPoint(x: track.minX + track.width * (scale - 0.8) / 0.8, y: track.midY)
        }

        await bench.drag(from: point(1.0), to: point(1.31))
        #expect(abs(world.preferences.fontScale - 1.3) < 0.0001, "1.31 should snap to 1.3, got \(world.preferences.fontScale)")
        await bench.waitForLabel("130%")
        #expect(bench.has("Reset"))

        // Past either end it stops at the end.
        await bench.drag(from: point(1.3), to: CGPoint(x: track.maxX + 80, y: track.midY))
        #expect(abs(world.preferences.fontScale - AppPreferences.maxFontScale) < 0.0001)
        await bench.waitForLabel("160%")
        await bench.drag(from: point(1.5), to: CGPoint(x: track.minX - 80, y: track.midY))
        #expect(abs(world.preferences.fontScale - AppPreferences.minFontScale) < 0.0001)
        await bench.waitForLabel("80%")

        await bench.click("Reset")
        #expect(world.preferences.fontScale == 1.0)
        await bench.waitForNoLabel("Reset")
        #expect(bench.has("100%"))
    }

    @Test
    func showTurnDetailsFlipsThePreference() async throws {
        let defaults = SettingsDefaultsGuard(SettingsDefaultsGuard.appearanceKeys)
        defer { defaults.restore() }
        let (bench, world) = await mount()
        defer { bench.close() }
        #expect(bench.value("Show turn details") == "0")
        await bench.click("Show turn details")
        #expect(world.preferences.showTurnDetails)
        #expect(bench.value("Show turn details") == "1")
        await bench.click("Show turn details")
        #expect(!world.preferences.showTurnDetails)
    }
}
