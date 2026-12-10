import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// The pages a profile pushes: its models, compression, titles, parent and
/// long text fields. Each edit lands in the profile's one draft.
@MainActor
final class ProfilePagesFakeTests: FakeServerCase {
    override func setUp() async throws {
        try await super.setUp()
        app.profiles.profiles = SettingsBoard.profiles
        app.profiles.availableModels = SettingsBoard.models
        app.profiles.providerLabels = ["provider-anthropic": "Anthropic", "provider-openai": "OpenAI"]
        app.profiles.providerTypes = ["provider-anthropic": "anthropic", "provider-openai": "openai-compatible"]
        // The model pages reload the catalog when they appear.
        fake.on("ModelProvidersService/ListUserModelProviders", .message(Psmith_V1_ListUserModelProvidersResponse.with {
            $0.providers = [.with { $0.id = "provider-anthropic"; $0.label = "Anthropic"; $0.type = "anthropic" }]
        }))
        fake.on("ModelProvidersService/ListUserModels", .message(Psmith_V1_ListUserModelsResponse.with {
            $0.models = [
                .with { $0.userModelProviderID = "provider-anthropic"; $0.modelID = "claude-opus-4-7"; $0.displayName = "Claude Opus 4.7" },
                .with { $0.userModelProviderID = "provider-anthropic"; $0.modelID = "claude-haiku-4-5"; $0.displayName = "Claude Haiku 4.5" },
            ]
        }))
    }

    private func draft(_ profile: PsmithProfile = SettingsBoard.demo) -> ProfileDraft { ProfileDraft(profile: profile) }

    // MARK: Compression

    func testCompressionModeAndGuideJoinTheDraft() async throws {
        let d = draft()
        page { ProfileCompressionPage(draft: d) }
        await waitForLabel("Replace starts the new context from the summary alone.")
        XCTAssertFalse(has("Save"), "nothing is unsaved yet")

        await press("Append")
        XCTAssertEqual(d.fields.compressionMode, .append)
        await waitForLabel("1 unsaved change")
        await press("Replace")
        XCTAssertEqual(d.fields.compressionMode, .replace)
        await press("Inherit")
        XCTAssertNil(d.fields.compressionMode)
        await waitFor("the save bar stayed with nothing changed") { !self.has("Save") }

        await typeText("Keep decisions and open questions.", into: try XCTUnwrap(textViews().last, "no guide field"))
        XCTAssertEqual(d.fields.compressionGuide, "Keep decisions and open questions.")
        await waitForLabel("1 unsaved change")
        await press("Revert")
        XCTAssertEqual(d.fields.compressionGuide, "")
        XCTAssertEqual(d.changeCount, 0)
    }

    func testCompressionPageSavesTheDraftFromItsOwnBar() async throws {
        fake.on("ProfilesService/UpdateProfile", .message(Psmith_V1_UpdateProfileResponse.with { $0.profile = .with { $0.id = "p-demo-7"; $0.name = "Demo" } }))
        let d = draft()
        page { ProfileCompressionPage(draft: d) }
        await press("Append")
        await press("Save")
        await waitForCall("ProfilesService/UpdateProfile")
        let req: Psmith_V1_UpdateProfileRequest = try XCTUnwrap(fake.last("ProfilesService/UpdateProfile"))
        XCTAssertEqual(req.id, "p-demo-7")
        XCTAssertEqual(req.compressionMode, .append)
        XCTAssertFalse(req.clearFields_p.contains("compression_mode"))
        await waitFor("the draft kept its change after a save") { d.changeCount == 0 }
    }

    /// A profile that doesn't exist yet has no bar on the pushed pages:
    /// it's created from the profile page.
    func testANewProfilesPagesHaveNoSaveBar() async throws {
        let d = ProfileDraft(profile: nil)
        d.fields.name = "Scratch"
        page { ProfileCompressionPage(draft: d) }
        await press("Append")
        await spin(0.3)
        XCTAssertTrue(d.isDirty)
        XCTAssertFalse(has("Save"))
    }

    // MARK: Titles

    func testOnDeviceTitlesHideTheCloudModel() async throws {
        let d = draft()
        page { ProfileTitlesPage(draft: d) }
        await waitForLabel("Cloud model")
        await waitForLabel("Claude Haiku 4.5")
        await press("On-device")
        XCTAssertEqual(d.fields.titleProviderKind, PsmithTitleProviderKind.appleFoundation)
        await waitFor("the cloud model stayed for on-device titles") { !self.hasText("Cloud model") }
        await press("Cloud or inherit")
        XCTAssertNil(d.fields.titleProviderKind)
        await waitForLabel("Cloud model")

        await typeText("Prefer technical phrasing", into: try XCTUnwrap(textViews().last, "no guide field"))
        XCTAssertEqual(d.fields.titleGuide, "Prefer technical phrasing")
    }

    // MARK: Parent

    /// A profile can't build on itself or on anything that builds on it:
    /// either would close the chain into a loop.
    func testParentPageLeavesOutTheProfileAndItsDescendants() async throws {
        let d = draft(SettingsBoard.shared)
        page { ProfileParentPage(draft: d) }
        await waitForLabel("Nothing")
        await waitForLabel("Chief of staff")
        await waitForLabel("Council")
        XCTAssertFalse(hasText("Shared defaults"), "a profile was offered as its own parent")
        XCTAssertFalse(hasText("Coding"), "a child was offered as its parent's parent")
        XCTAssertFalse(hasText("Pirate tutor"))
        await waitForLabel("Demo")
    }

    func testPickingAParentWritesItAndNothingClearsIt() async throws {
        let d = draft()
        XCTAssertEqual(d.fields.parentProfileID, "p-chief-4")
        page { ProfileParentPage(draft: d) }
        await waitForLabel("Template")
        await press(containing: "Shared defaults")
        XCTAssertEqual(d.fields.parentProfileID, "p-shared-1")
        XCTAssertEqual(d.changeCount, 1)

        page { ProfileParentPage(draft: d) }
        await press(containing: "Nothing")
        XCTAssertNil(d.fields.parentProfileID)
    }

    // MARK: Models

    func testModelPagePicksAModelAndInheritClearsIt() async throws {
        let d = draft()
        page {
            ProfileModelPage(title: "Replies", provider: Bindable(d).fields.defaultProviderID,
                             model: Bindable(d).fields.defaultModelID)
        }
        await waitForLabel("Claude Haiku 4.5")
        await press(containing: "Claude Haiku 4.5")
        XCTAssertEqual(d.fields.defaultModelID, "claude-haiku-4-5")
        XCTAssertEqual(d.fields.defaultProviderID, "provider-anthropic")
        XCTAssertEqual(d.changeCount, 1, "provider and model are one choice")

        page {
            ProfileModelPage(title: "Replies", provider: Bindable(d).fields.defaultProviderID,
                             model: Bindable(d).fields.defaultModelID)
        }
        await waitForLabel("Inherit from the profile it’s based on, if any.")
        await press(containing: "Inherit from the profile")
        XCTAssertNil(d.fields.defaultModelID)
        XCTAssertNil(d.fields.defaultProviderID)
    }

    // MARK: Long text

    func testATextPageEditsItsField() async throws {
        let d = draft()
        page {
            ProfileTextPage(title: "Welcome message", note: "Shown as the first reply in a new conversation.",
                            text: Bindable(d).fields.welcomeMessage)
        }
        await waitForLabel("Shown as the first reply in a new conversation.")
        await typeText("Hello. What are we building?", into: try XCTUnwrap(textViews().first, "no text box"))
        XCTAssertEqual(d.fields.welcomeMessage, "Hello. What are we building?")
        XCTAssertEqual(d.changeCount, 1)
    }

    // MARK: The profile page's rows

    func testProfilePageRowsSummariseTheDraft() async throws {
        let d = SettingsBoard.demoDraft()
        d.fields.titleProviderKind = PsmithTitleProviderKind.appleFoundation
        d.fields.welcomeMessage = "Line one\nline two"
        page { SettingsProfileScreen(draft: d, onSave: {}) }
        await waitForLabel("Replaces Chief of staff’s prompt")
        await waitForLabel("On-device")
        await waitForLabel("Line one line two")
        await waitForLabel("2 overrides")
        await waitForLabel("3 on")
        await waitForLabel("characters")
        await waitForLabel("Share or delete")
        await press("Favorite")
        XCTAssertTrue(d.fields.favorite)
        await press("Parent only")
        XCTAssertTrue(d.fields.parentOnly)
    }

    func testANewProfilePageOffersCreateOnceNamed() async throws {
        let d = ProfileDraft(profile: nil)
        var saves = 0
        page { SettingsProfileScreen(draft: d, onSave: { saves += 1 }) }
        await waitForLabel("After it’s created")
        await waitForLabel("Sent at the top of every conversation")
        XCTAssertFalse(hasText("Share or delete"), "nothing to share before it exists")
        XCTAssertFalse(has("Create"))
        await type("Travel", into: try XCTUnwrap(field("Profile name")))
        await waitForLabel("New profile")
        await press("Create")
        XCTAssertEqual(saves, 1)
        await press("Revert")
        XCTAssertEqual(d.fields.name, "")
    }
}
