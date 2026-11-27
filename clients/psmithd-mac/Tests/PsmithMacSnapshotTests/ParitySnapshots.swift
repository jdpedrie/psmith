import Testing
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI
import SnapshotHarness

/// The Settings boards on the "Proposed 25 Nov: parity with iOS" row, and
/// the parts the main-window boards share, as snapshots.
@MainActor
struct ParitySnapshots {
    private static let detail = [("detail", CGSize(width: 780, height: 880))]

    private func embedder(stored: Int32 = 18_406, waiting: Int32 = 5_212) -> EmbedderViewModel {
        let m = EmbedderViewModel(client: SnapshotStubs.makeClient())
        m.seedForPreview(
            saved: PsmithEmbedderConfig(type: "openai", baseURL: "http://localhost:11434/v1", model: "nomic-embed-text",
                                        dimensions: 768, apiKeySet: false, enabled: true),
            stats: PsmithEmbedderStats(unembeddedCount: waiting, workerActive: true, embeddedCount: stored))
        return m
    }

    private func page(_ model: EmbedderViewModel, step: EmbedderDetail.StoredStep = .rest) -> some View {
        EmbedderDetail(model: model, storedStep: step)
            .padding(.horizontal, 24)
            .padding(.vertical, 18)
            .frame(maxHeight: .infinity, alignment: .top)
            .background(SK.window)
    }

    /// Board ParityEmbedder: the stored count, and the danger zone at rest.
    @Test func embedderAtRest() { assertViewSnapshots(page(embedder()), sizes: Self.detail) }

    /// Board ParityEmbedderConfirm.
    @Test func embedderConfirmsDeletingStoredEmbeddings() {
        assertViewSnapshots(page(embedder(), step: .confirming), sizes: Self.detail)
    }

    /// Board ParityEmbedderNext.
    @Test func embedderAsksWhatNextAfterTheDelete() {
        assertViewSnapshots(page(embedder(stored: 0, waiting: 23_618), step: .next), sizes: Self.detail)
    }

    /// Board ParityEmbedderChange: a model and size that differ from the
    /// saved ones, with vectors stored.
    @Test func embedderSaysWhatAModelChangeCosts() {
        let m = embedder()
        m.modelDraft = "text-embedding-3-small"
        m.dimensionsDraft = 1536
        assertViewSnapshots(page(m), sizes: Self.detail)
    }

    @Test func embedderRefusesADimensionOutsideTheRange() {
        let m = embedder()
        m.dimensionsDraft = 9000
        assertViewSnapshots(page(m), sizes: Self.detail)
    }

    private func picker(selected: Bool, note: String?) -> some View {
        SKModelPickerList(
            models: SnapshotFixtures.enabledModels(),
            providerLabels: ["provider-anthropic": "Anthropic", "provider-groq": "Groq", "provider-google": "Google AI"],
            providerLogos: ["provider-anthropic": "anthropic", "provider-groq": "groq", "provider-google": "google"],
            selectedProviderID: selected ? "provider-anthropic" : nil,
            selectedModelID: selected ? "claude-opus-4-7" : nil,
            inheritLabel: "Use the profile’s model (Claude Opus 4.7)",
            currentProviderID: "provider-anthropic", currentModelID: "claude-opus-4-7", currentNote: note
        ) { _, _ in }
        .padding(20)
        .frame(maxHeight: .infinity, alignment: .top)
        .background(Theme.slate.chrome)
    }

    /// The conversation names its own model: the Current row has no chip
    /// and the model's own row carries the check.
    @Test func modelListWithAPinnedModel() {
        assertViewSnapshots(picker(selected: true, note: nil), sizes: [("column", CGSize(width: 760, height: 420))])
    }

    /// The conversation follows its profile: the chip says so and the
    /// profile row carries the check.
    @Test func modelListFollowingTheProfile() {
        assertViewSnapshots(picker(selected: false, note: "From Demo Assistant"), sizes: [("column", CGSize(width: 760, height: 420))])
    }

    /// `MKModelLabel` at the sizes the window uses, with a bundled mark,
    /// a colour mark and the globe a provider without one gets.
    @Test func modelLabels() {
        assertViewSnapshots(
            VStack(alignment: .leading, spacing: 12) {
                MKModelLabel(name: "Claude Opus 4.7", slug: "anthropic")
                MKModelLabel(name: "Gemini 2.5 Pro", slug: "google", size: 12.5, weight: .semibold)
                MKModelLabel(name: "Anthropic Claude Sonnet 4.6", slug: "anthropic", size: 11, color: SK.tertiary)
                MKModelLabel(name: "Local llama", slug: nil)
            }
            .padding(20)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .background(Theme.slate.chrome),
            sizes: [("labels", CGSize(width: 320, height: 150))])
    }
}
