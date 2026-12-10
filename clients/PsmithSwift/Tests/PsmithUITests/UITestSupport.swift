import Foundation
import SwiftUI
@testable import PsmithKit

/// Storage a test owns, exposed as the Binding a view's logic writes
/// through. Lets a form's helpers run with no view on screen.
@MainActor
final class Box<T> {
    var value: T
    init(_ value: T) { self.value = value }
    var binding: Binding<T> {
        Binding(get: { self.value }, set: { self.value = $0 })
    }
}

func testModel(
    _ providerID: String, _ modelID: String, name: String? = nil,
    contextWindow: Int32? = nil, pricing: PsmithModelPricing? = nil,
    capabilities: PsmithModelCapabilities? = nil
) -> PsmithUserModel {
    PsmithUserModel(
        providerID: providerID, modelID: modelID, displayName: name ?? modelID,
        contextWindow: contextWindow, maxOutputTokens: nil, pricing: pricing,
        knowledgeCutoff: nil, modalities: [], capabilities: capabilities, favorite: false
    )
}

func caps(
    streaming: Bool = false, thinking: Bool = false, toolUse: Bool = false,
    vision: Bool = false, promptCaching: Bool = false, generatesImages: Bool = false
) -> PsmithModelCapabilities {
    PsmithModelCapabilities(
        streaming: streaming, thinking: thinking, toolUse: toolUse,
        vision: vision, promptCaching: promptCaching, generatesImages: generatesImages)
}

func field(
    _ name: String, _ type: PsmithConfigFieldType, defaultJSON: String = "",
    options: [PsmithConfigOption] = [], category: String = "",
    filter: PsmithModelPickerFilter? = nil, items: [PsmithConfigField] = []
) -> PsmithConfigField {
    PsmithConfigField(
        name: name, display: name, description: "", type: type, defaultJSON: defaultJSON,
        options: options, modelPickerFilter: filter, category: category, itemFields: items)
}
