import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// One model's page, the provider and profile defaults pages, and the
/// model form's parsing, over a fake psmithd.
@MainActor
final class ModelDetailFakeTests: FakeServerCase {
    private let anthropic = PsmithUserModelProvider(from: .with { $0.id = "prov-1"; $0.label = "Anthropic"; $0.type = "anthropic" })

    private func proto(_ id: String = "opus", name: String = "Claude Opus", manual: Bool = false) -> Psmith_V1_UserModel {
        .with {
            $0.userModelProviderID = "prov-1"
            $0.modelID = id
            $0.displayName = name
            $0.contextWindow = 200_000
            $0.maxOutputTokens = 8_192
            $0.pricing = .with { $0.inputPerMillionTokens = 3; $0.outputPerMillionTokens = 15 }
            $0.modalities = ["text", "image"]
            $0.capabilities = .with { $0.streaming = true; $0.toolUse = true }
            $0.metadataSource = manual ? .manual : .catalog
        }
    }

    private func serveUpdates() {
        fake.on("ModelProvidersService/UpdateUserModel") { body in
            let req = (try? Psmith_V1_UpdateUserModelRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_UpdateUserModelResponse.with {
                $0.userModel = .with { $0.userModelProviderID = req.userModelProviderID; $0.modelID = req.modelID; $0.displayName = req.displayName }
            })
        }
    }

    // MARK: The form

    func testFormReadsNumbersTheWayTheyAreShownAndTyped() {
        let f = ModelForm()
        XCTAssertEqual(f.int("200,000"), 200_000)
        XCTAssertEqual(f.int(" 8 192 "), 8_192)
        XCTAssertNil(f.int(""))
        XCTAssertNil(f.int("128k"))
        XCTAssertEqual(f.double("0.25"), 0.25)
        XCTAssertEqual(f.double(" 3 "), 3)
        XCTAssertNil(f.double(""))
        XCTAssertNil(f.double("cheap"))
        XCTAssertEqual(ModelForm.price(nil), "")
        XCTAssertEqual(ModelForm.price(15), "15")
        XCTAssertEqual(ModelForm.price(1.25), "1.25")
    }

    func testFormNamesTheFieldsThatAreNotNumbersAndWillNotSaveThem() {
        var f = ModelForm()
        f.modelID = "m"
        XCTAssertTrue(f.canSave)
        f.contextWindow = "128k"
        f.maxOutput = "lots"
        f.inputPrice = "x"
        f.outputPrice = "1.5"
        f.cacheReadPrice = "y"
        f.cacheWritePrice = "z"
        XCTAssertEqual(f.invalid, ["Context window", "Max output", "Input price", "Cache read price", "Cache write price"])
        XCTAssertFalse(f.canSave, "reading “128k” as blank would wipe the stored window")
        f = ModelForm()
        XCTAssertFalse(f.canSave, "a model needs an ID")
        f.modelID = "m"
        f.costCustom = true
        XCTAssertTrue(f.costInvalid)
        XCTAssertFalse(f.canSave, "Custom with no amount isn't a threshold")
        f.costAmount = "0.5"
        XCTAssertEqual(f.costWarningUSD, 0.5)
        XCTAssertTrue(f.canSave)
    }

    func testFormSeedsFromAModelAndCountsEachChangedField() {
        var stored = proto()
        stored.knowledgeCutoff = "2025-04-01"
        stored.costWarningUsd = 0.75
        let base = ModelForm(PsmithUserModel(from: stored))
        XCTAssertEqual(base.contextWindow, Int32(200_000).formatted())
        XCTAssertEqual(base.inputPrice, "3")
        XCTAssertEqual(base.capabilities, ["streaming", "toolUse"])
        XCTAssertEqual(base.modalityList, ["text", "image"])
        XCTAssertTrue(base.cutoffOn)
        XCTAssertEqual(base.cutoffString, "2025-04-01")
        XCTAssertTrue(base.costCustom)
        XCTAssertEqual(base.costWarningUSD, 0.75)
        XCTAssertEqual(base.shownName, "Claude Opus")

        var f = base
        XCTAssertEqual(f.changes(from: base), 0)
        XCTAssertTrue(f == base)
        f.displayName = "  "
        XCTAssertEqual(f.shownName, "opus", "a blank name falls back to the ID")
        f.toggleCapability("vision")
        f.toggleCapability("streaming")
        f.toggleModality("audio")
        f.toggleModality("text")
        f.cutoffOn = false
        f.costCustom = false
        f.defaults.temperature = 0.2
        f.defaults.topK = 5
        XCTAssertEqual(f.changes(from: base), 8,
                       "name, capabilities, modalities, cutoff switch, cutoff value, cost, and two call settings")
        XCTAssertFalse(f == base)
        XCTAssertNil(f.cutoffString)
        XCTAssertNil(f.costWarningUSD)
        XCTAssertEqual(f.modalityList, ["image", "audio"], "modalities keep the form's order")
        let caps = f.capabilityValue
        XCTAssertFalse(caps.streaming)
        XCTAssertTrue(caps.toolUse)
        XCTAssertTrue(caps.vision)
        XCTAssertEqual(ModelForm.capabilitySet(caps), ["toolUse", "vision"])
    }

    func testFormPricingIsNilOnlyWhenEveryPriceIsBlank() {
        var f = ModelForm()
        XCTAssertNil(f.pricing)
        f.cacheReadPrice = "0.3"
        XCTAssertEqual(f.pricing?.cacheReadPerMillion, 0.3)
        XCTAssertNil(f.pricing?.inputPerMillion)
    }

    func testCutoffIsACalendarDayInTheDevicesZone() throws {
        let day = try XCTUnwrap(ModelForm.parseCutoff("2025-04-01"))
        XCTAssertEqual(Calendar.current.dateComponents([.year, .month, .day], from: day),
                       DateComponents(year: 2025, month: 4, day: 1))
        XCTAssertNil(ModelForm.parseCutoff("April 2025"))
        var f = ModelForm()
        f.cutoffOn = true
        f.cutoff = day
        XCTAssertEqual(f.cutoffString, "2025-04-01")
    }

    // MARK: Editing a model

    func testEditingAModelSavesTheWholeFormAndClearsBlankedNumbers() async throws {
        serveUpdates()
        let model = PsmithUserModel(from: proto())
        page { ModelDetailScreen(provider: anthropic, mode: .edit(model)) }
        await waitFor("the form wasn't seeded") { self.field(holding: "Claude Opus") != nil }
        await waitForLabel("From the catalog")
        XCTAssertFalse(has("Save"), "an untouched model has nothing to save")

        await type("Opus (work)", into: try XCTUnwrap(field(holding: "Claude Opus")))
        await type("", into: try XCTUnwrap(field(holding: Int32(8_192).formatted())))
        await press("Vision")
        await waitForLabel("3 unsaved changes")
        await press("Save")
        await waitForCall("ModelProvidersService/UpdateUserModel")
        let req: Psmith_V1_UpdateUserModelRequest = try XCTUnwrap(fake.last("ModelProvidersService/UpdateUserModel"))
        XCTAssertEqual(req.userModelProviderID, "prov-1")
        XCTAssertEqual(req.modelID, "opus")
        XCTAssertEqual(req.displayName, "Opus (work)")
        XCTAssertEqual(req.contextWindow, 200_000)
        XCTAssertFalse(req.clearContextWindow_p)
        XCTAssertTrue(req.clearMaxOutputTokens_p, "a blanked number clears its column")
        XCTAssertFalse(req.hasMaxOutputTokens)
        XCTAssertTrue(req.capabilities.vision)
        XCTAssertTrue(req.capabilities.toolUse)
        XCTAssertEqual(req.pricing.inputPerMillionTokens, 3)
        XCTAssertEqual(req.modalities, ["text", "image"])
        XCTAssertTrue(req.clearKnowledgeCutoff_p)
        XCTAssertFalse(req.hasCostWarningUsd, "the override has its own write")
        await waitFor("the save bar stayed") { !self.has("Save") }
        XCTAssertEqual(fake.count("ModelProvidersService/UpdateUserModel"), 1, "an unchanged cost warning needs no second write")
    }

    func testATextNumberBlocksTheSaveAndRevertRestoresTheForm() async throws {
        serveUpdates()
        let model = PsmithUserModel(from: proto())
        page { ModelDetailScreen(provider: anthropic, mode: .edit(model)) }
        await waitFor("the form wasn't seeded") { self.field(holding: Int32(200_000).formatted()) != nil }
        await type("128k", into: try XCTUnwrap(field(holding: Int32(200_000).formatted())))
        await waitForLabel("Not a number: Context window. Fix or clear it to save.")
        await press("Save")
        await spin(0.3)
        XCTAssertEqual(fake.count("ModelProvidersService/UpdateUserModel"), 0)
        await press("Revert")
        await waitFor("revert didn't restore the window") { self.field(holding: Int32(200_000).formatted()) != nil }
        XCTAssertFalse(hasText("Not a number"))
    }

    func testAFailedModelSaveShowsTheError() async throws {
        fake.on("ModelProvidersService/UpdateUserModel", .failure(code: "invalid_argument", message: "window too large"))
        page { ModelDetailScreen(provider: anthropic, mode: .edit(PsmithUserModel(from: proto()))) }
        await waitFor("the form wasn't seeded") { self.field(holding: "Claude Opus") != nil }
        await type("Renamed", into: try XCTUnwrap(field(holding: "Claude Opus")))
        await press("Save")
        await waitForLabel("window too large")
        await waitForElement("Save")
    }

    func testACustomCostWarningIsWrittenSeparatelyAndAnnounced() async throws {
        serveUpdates()
        let told = expectation(forNotification: .psmithCostThresholdChanged, object: nil)
        told.assertForOverFulfill = false
        page { ModelDetailScreen(provider: anthropic, mode: .edit(PsmithUserModel(from: proto()))) }
        await press("Custom")
        await waitFor("no amount field") { self.field("Amount in dollars") != nil }
        await type("0.9", into: try XCTUnwrap(field("Amount in dollars")))
        await press("Save")
        await waitForCall("ModelProvidersService/UpdateUserModel", count: 2)
        let calls = fake.calls("ModelProvidersService/UpdateUserModel").compactMap { try? Psmith_V1_UpdateUserModelRequest(serializedBytes: $0) }
        XCTAssertFalse(calls[0].hasCostWarningUsd)
        XCTAssertEqual(calls[1].costWarningUsd, 0.9)
        XCTAssertFalse(calls[1].clearCostWarningUsd_p)
        await fulfillment(of: [told], timeout: 4)
    }

    func testTurningAModelOffFromItsPage() async throws {
        page { ModelDetailScreen(provider: anthropic, mode: .edit(PsmithUserModel(from: proto()))) }
        await press("Enabled")
        await waitForCall("ModelProvidersService/DisableModels")
        let req: Psmith_V1_DisableModelsRequest = try XCTUnwrap(fake.last("ModelProvidersService/DisableModels"))
        XCTAssertEqual(req.userModelProviderID, "prov-1")
        XCTAssertEqual(req.modelIds, ["opus"])
        XCTAssertFalse(req.deleteManual)
    }

    func testDeletingAHandAddedModelAsksFirst() async throws {
        page { ModelDetailScreen(provider: anthropic, mode: .edit(PsmithUserModel(from: proto("tuned", name: "My fine-tune", manual: true)))) }
        await waitForLabel("Added by hand")
        XCTAssertFalse(hasText("Refresh from the Catalog"), "a hand-added model has no catalog entry to refresh from")
        await press("Delete Model")
        await waitForLabel("Delete My fine-tune?")
        XCTAssertEqual(fake.count("ModelProvidersService/DisableModels"), 0)
        await press("Cancel")
        await press("Delete Model")
        await press("Delete")
        await waitForCall("ModelProvidersService/DisableModels")
        let req: Psmith_V1_DisableModelsRequest = try XCTUnwrap(fake.last("ModelProvidersService/DisableModels"))
        XCTAssertEqual(req.modelIds, ["tuned"])
        XCTAssertTrue(req.deleteManual, "a hand-added model must be deleted, not just turned off")
    }

    func testACatalogModelHasNoDelete() async throws {
        page { ModelDetailScreen(provider: anthropic, mode: .edit(PsmithUserModel(from: proto()))) }
        await waitForLabel("From the catalog")
        XCTAssertFalse(has("Delete Model"))
    }

    func testRefreshFromTheCatalogReplacesTheFormOrSaysNothingChanged() async throws {
        var fresh = proto(name: "Claude Opus 4.7")
        fresh.contextWindow = 1_000_000
        fake.on("ModelProvidersService/RefreshUserModelMetadata", .message(Psmith_V1_RefreshUserModelMetadataResponse.with {
            $0.userModel = fresh; $0.refreshed = true
        }))
        page { ModelDetailScreen(provider: anthropic, mode: .edit(PsmithUserModel(from: proto()))) }
        await press("Refresh from the Catalog")
        await waitForLabel("Refreshed from the catalog.")
        XCTAssertNotNil(field(holding: "Claude Opus 4.7"))
        XCTAssertNotNil(field(holding: Int32(1_000_000).formatted()))
        XCTAssertFalse(has("Save"), "the refreshed values are the stored ones")
        let req: Psmith_V1_RefreshUserModelMetadataRequest = try XCTUnwrap(fake.last("ModelProvidersService/RefreshUserModelMetadata"))
        XCTAssertEqual(req.modelID, "opus")

        fake.on("ModelProvidersService/RefreshUserModelMetadata", .message(Psmith_V1_RefreshUserModelMetadataResponse.with {
            $0.userModel = fresh; $0.refreshed = false
        }))
        await press("Refresh from the Catalog")
        await waitForLabel("The catalog has no entry for this model. Nothing changed.")

        fake.on("ModelProvidersService/RefreshUserModelMetadata", .unavailable("catalog is offline"))
        await press("Refresh from the Catalog")
        await waitForLabel("catalog is offline")
    }

    // MARK: Adding a model by hand

    func testAddingACustomModelSendsWhatWasTyped() async throws {
        fake.on("ModelProvidersService/AddManualModel") { body in
            let req = (try? Psmith_V1_AddManualModelRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_AddManualModelResponse.with {
                $0.userModel = .with { $0.userModelProviderID = req.userModelProviderID; $0.modelID = req.modelID; $0.displayName = req.displayName }
            })
        }
        page { ModelDetailScreen(provider: anthropic, mode: .add) }
        await waitForLabel("Enter a model ID")
        await press("Add Model")
        await spin(0.3)
        XCTAssertEqual(fake.count("ModelProvidersService/AddManualModel"), 0, "a model with no ID was sent")

        await type(" my-tune ", into: try XCTUnwrap(field("claude-sonnet-5")))
        await waitForLabel("my-tune")
        await type("64000", into: try XCTUnwrap(field("tokens")))
        await press("Thinking")
        await press("Image")
        await press("Add Model")
        await waitForCall("ModelProvidersService/AddManualModel")
        let req: Psmith_V1_AddManualModelRequest = try XCTUnwrap(fake.last("ModelProvidersService/AddManualModel"))
        XCTAssertEqual(req.userModelProviderID, "prov-1")
        XCTAssertEqual(req.modelID, "my-tune")
        XCTAssertEqual(req.displayName, "my-tune", "with no name typed the ID is the name")
        XCTAssertEqual(req.contextWindow, 64_000)
        XCTAssertFalse(req.hasMaxOutputTokens)
        XCTAssertFalse(req.hasPricing)
        XCTAssertTrue(req.capabilities.streaming)
        XCTAssertTrue(req.capabilities.thinking)
        XCTAssertEqual(req.modalities, ["text", "image"])
        XCTAssertFalse(req.hasDefaultSettings)
    }

    // MARK: Provider and profile defaults

    func testProviderDefaultsSaveTheDraft() async throws {
        fake.on("ModelProvidersService/ListUserModelProviders", .message(Psmith_V1_ListUserModelProvidersResponse.with {
            $0.providers = [.with { $0.id = "prov-1"; $0.label = "Anthropic"; $0.type = "anthropic" }]
        }))
        fake.on("ModelProvidersService/UpdateUserModelProvider") { body in
            let req = (try? Psmith_V1_UpdateUserModelProviderRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_UpdateUserModelProviderResponse.with {
                $0.provider = .with { $0.id = req.id; $0.label = "Anthropic"; $0.type = "anthropic"; $0.defaultSettings = req.defaultSettings }
            })
        }
        await app.providers.load()
        page { ProviderDefaultsScreen(provider: anthropic) }
        await waitForLabel("Every Anthropic model starts here.")
        await press("Increase max output tokens")
        await press("Increase max output tokens")
        await waitForLabel("1 unsaved change")
        await press("Save")
        await waitForCall("ModelProvidersService/UpdateUserModelProvider")
        let req: Psmith_V1_UpdateUserModelProviderRequest = try XCTUnwrap(fake.last("ModelProvidersService/UpdateUserModelProvider"))
        XCTAssertEqual(req.id, "prov-1")
        XCTAssertEqual(req.defaultSettings.maxOutputTokens, 257)
        XCTAssertFalse(req.hasLabel)
        XCTAssertFalse(req.hasConfig)
        await waitFor("the save bar stayed") { !self.has("Save") }
        XCTAssertEqual(app.providers.providers.first?.defaultSettings?.maxOutputTokens, 257)
    }

    func testAFailedProviderDefaultsSaveShowsTheError() async throws {
        fake.on("ModelProvidersService/UpdateUserModelProvider", .unavailable("defaults are locked"))
        page { ProviderDefaultsScreen(provider: anthropic, draft: PsmithCallSettings(topK: 5)) }
        await press("Save")
        await waitForLabel("defaults are locked")
        await waitForElement("Save")
    }

    func testProfileCallSettingsSaveKeepsTheProfilesModelPick() async throws {
        fake.on("ProfilesService/UpdateProfile") { body in
            let req = (try? Psmith_V1_UpdateProfileRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_UpdateProfileResponse.with {
                $0.profile = .with { $0.id = req.id; $0.name = "Demo"; $0.defaultSettings = req.defaultSettings }
            })
        }
        app.profiles.profiles = [SettingsBoard.demo]
        app.profiles.availableModels = SettingsBoard.models
        app.profiles.providerTypes = ["provider-anthropic": "anthropic"]
        page { ProfileCallSettingsScreen(profileID: SettingsBoard.demo.id) }
        await waitForLabel("Demo’s defaults for every conversation it starts.")
        await waitForLabel("Claude Opus 4.7, then its provider")
        await press("Reset temperature")
        await waitForLabel("1 unsaved change")
        await press("Save")
        await waitForCall("ProfilesService/UpdateProfile")
        let req: Psmith_V1_UpdateProfileRequest = try XCTUnwrap(fake.last("ProfilesService/UpdateProfile"))
        XCTAssertEqual(req.id, "p-demo-7")
        XCTAssertFalse(req.defaultSettings.callSettings.hasTemperature)
        XCTAssertEqual(req.defaultSettings.callSettings.maxOutputTokens, 4_096)
        XCTAssertEqual(req.defaultSettings.defaultModelID, "claude-opus-4-7", "the model pick rides along with the call settings")
        XCTAssertEqual(req.defaultSettings.defaultProviderID, "provider-anthropic")
        XCTAssertFalse(req.hasName, "only the defaults are patched")
    }

    func testProfileCallSettingsRevertDropsTheDraft() async throws {
        app.profiles.profiles = [SettingsBoard.demo]
        app.profiles.availableModels = SettingsBoard.models
        page { ProfileCallSettingsScreen(profileID: SettingsBoard.demo.id) }
        await press("Reset temperature")
        await waitForLabel("1 unsaved change")
        await press("Revert")
        await waitFor("the save bar stayed") { !self.has("Save") }
        await waitForElement("Reset temperature")
        XCTAssertEqual(fake.count("ProfilesService/UpdateProfile"), 0)
    }

    func testProfileCallSettingsFailedSaveShowsTheError() async throws {
        fake.on("ProfilesService/UpdateProfile", .unavailable("profiles are locked"))
        app.profiles.profiles = [SettingsBoard.demo]
        app.profiles.availableModels = SettingsBoard.models
        page { ProfileCallSettingsScreen(profileID: SettingsBoard.demo.id) }
        await press("Reset temperature")
        await press("Save")
        await waitForLabel("profiles are locked")
    }
}
