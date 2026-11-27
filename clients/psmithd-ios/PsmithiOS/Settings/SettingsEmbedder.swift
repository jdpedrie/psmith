import SwiftUI
import PsmithKit
import PsmithUI

/// Settings › Embedder (board SettingsEmbedder): the driver, its endpoint
/// and key, the on switch and the queue. Switching driver type changes the
/// placeholders but never overwrites what's typed. Edits collect in the
/// save bar.
struct SettingsEmbedder: View {
    @Environment(AppModel.self) private var app
    @State private var model: EmbedderViewModel?
    @State private var confirmingDelete = false
    @State private var stored: EmbedderStoredStep = .idle

    var body: some View {
        Group {
            if let model {
                SettingsEmbedderScreen(
                    type: Binding(get: { model.typeDraft }, set: { model.typeDraft = $0 }),
                    baseURL: Binding(get: { model.baseURLDraft }, set: { model.baseURLDraft = $0 }),
                    modelName: Binding(get: { model.modelDraft }, set: { model.modelDraft = $0 }),
                    dimensions: Binding(get: { model.dimensionsDraft }, set: { model.dimensionsDraft = $0 }),
                    apiKey: Binding(get: { model.apiKeyDraft }, set: { model.apiKeyDraft = $0 }),
                    enabled: Binding(get: { model.enabledDraft }, set: { model.enabledDraft = $0 }),
                    availableTypes: model.availableTypes,
                    saved: model.saved,
                    stats: model.stats,
                    isDirty: model.isDirty,
                    saving: model.saving,
                    testing: model.testing,
                    deleting: model.deleting,
                    saveError: model.saveError,
                    testResult: model.testResult,
                    confirmingDelete: $confirmingDelete,
                    onSave: { Task { _ = await model.save() } },
                    onRevert: { model.discardChanges() },
                    onTest: { Task { await model.test() } },
                    onDelete: { Task { await model.delete() } },
                    stored: $stored,
                    deletingStored: model.deletingStoredEmbeddings,
                    onDeleteStored: {
                        Task {
                            let n = model.stats?.embeddedCount ?? 0
                            stored = await model.deleteStoredEmbeddings() ? .whatNext(cleared: n) : .idle
                        }
                    },
                    onTurnOff: {
                        stored = .idle
                        Task {
                            model.discardChanges()
                            model.enabledDraft = false
                            _ = await model.save()
                        }
                    }
                )
            } else {
                ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(IK.settingsGround.ignoresSafeArea())
                    .navigationTitle("Embedder")
                    .navigationBarTitleDisplayMode(.inline)
            }
        }
        .task {
            guard model == nil else { return }
            let m = EmbedderViewModel(client: app.client)
            model = m
            await m.load()
        }
    }
}

/// Where "Delete stored embeddings" stands: its row, the confirm in its
/// place, then the question of what happens next.
enum EmbedderStoredStep: Equatable {
    case idle, confirming
    case whatNext(cleared: Int32)
}

struct SettingsEmbedderScreen: View {
    @Binding var type: String
    @Binding var baseURL: String
    @Binding var modelName: String
    @Binding var dimensions: Int32
    @Binding var apiKey: String
    @Binding var enabled: Bool
    let availableTypes: [String]
    let saved: PsmithEmbedderConfig?
    let stats: PsmithEmbedderStats?
    let isDirty: Bool
    let saving: Bool
    let testing: Bool
    let deleting: Bool
    let saveError: String?
    let testResult: PsmithEmbedderTestResult?
    @Binding var confirmingDelete: Bool
    let onSave: () -> Void
    let onRevert: () -> Void
    let onTest: () -> Void
    let onDelete: () -> Void
    var stored: Binding<EmbedderStoredStep> = .constant(.idle)
    var deletingStored = false
    var onDeleteStored: () -> Void = {}
    var onTurnOff: () -> Void = {}

    static let dimensionRange: ClosedRange<Int32> = 1...8192
    @State private var dimensionText = ""
    private var dimensionInvalid: Bool {
        guard let n = Int32(dimensionText.trimmingCharacters(in: .whitespaces)) else { return true }
        return !Self.dimensionRange.contains(n)
    }

    private var changeCount: Int {
        guard let saved else { return 1 }
        return [type != saved.type, baseURL != saved.baseURL, modelName != saved.model,
                dimensions != saved.dimensions, !apiKey.isEmpty, enabled != saved.enabled].filter { $0 }.count
    }

    private var storedCount: Int32 { stats?.embeddedCount ?? 0 }

    /// Stored embeddings are deleted in place: the row asks, then asks
    /// what happens next. Leaving without answering leaves embedding on.
    @ViewBuilder
    private var storedRow: some View {
        switch stored.wrappedValue {
        case .idle:
            dangerRow(deletingStored ? "Deleting…" : "Delete stored embeddings", busy: deletingStored) {
                stored.wrappedValue = .confirming
            }
            .disabled(deletingStored || storedCount == 0)
            .opacity(storedCount == 0 && !deletingStored ? 0.5 : 1)
        case .confirming:
            IKSInsetConfirm(
                question: "Delete \(storedCount.formatted()) stored embedding\(storedCount == 1 ? "" : "s")?",
                detail: "Memory search finds nothing until messages are embedded again. The messages themselves are untouched.",
                onCancel: { stored.wrappedValue = .idle },
                onConfirm: { stored.wrappedValue = .idle; onDeleteStored() })
        case .whatNext(let cleared):
            VStack(alignment: .leading, spacing: 0) {
                Text("Embeddings deleted. What next?").font(.system(size: 15, weight: .semibold)).foregroundStyle(IK.text)
                Text("Re-embedding sends \(cleared == 1 ? "the 1 message" : "all \(cleared.formatted()) messages") through \(saved?.model ?? "the model") again. Turning it off keeps this configuration and stops embedding.")
                    .font(.system(size: 13)).ikLineHeight(13, 18).foregroundStyle(IK.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.top, 2)
                HStack(spacing: 8) {
                    Spacer(minLength: 0)
                    Button("Turn Embedding Off", action: onTurnOff).ikButton()
                    Button("Re-embed") { stored.wrappedValue = .idle }.ikButton(.primary)
                }
                .padding(.top, 10)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 12)
            .background(RoundedRectangle(cornerRadius: 14).fill(IK.wash(0.05)))
            .overlay(RoundedRectangle(cornerRadius: 14).strokeBorder(IK.ring(0.08), lineWidth: 1))
            .padding(8)
        }
    }

    private func dangerRow(_ title: String, busy: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            IKSRow {
                Text(title).foregroundStyle(IK.red)
                Spacer(minLength: 0)
                if busy { ProgressView().controlSize(.small) }
            }
        }
        .buttonStyle(.plain)
        .disabled(busy)
    }

    var body: some View {
        IKSettingsPage(title: "Embedder") {
            IKSFooter("Embeds every message so the memory plugin can pull older context back into long conversations. Off by default. Keys are encrypted at rest.", top: 0)

            IKSHead("Driver")
            IKGroup {
                Menu {
                    Picker("Type", selection: $type) {
                        ForEach(availableTypes.isEmpty ? [type] : availableTypes, id: \.self) { Text($0).tag($0) }
                    }
                } label: {
                    IKSRow {
                        Text("Type").foregroundStyle(IK.text).frame(maxWidth: .infinity, alignment: .leading)
                        Text(type).font(.system(size: 14, design: .monospaced)).foregroundStyle(IK.secondary)
                        IKChevron()
                    }
                }
                .buttonStyle(.plain)
            }
            IKSFooter("“openai” works with OpenAI, Ollama, Voyage, Together, or any OpenAI-compatible API.")

            IKSHead("Connection")
            IKGroup {
                IKSInlineField(label: "Base URL", text: $baseURL, placeholder: "https://api.openai.com/v1", keyboard: .URL)
                IKSInlineField(label: "Model", text: $modelName, placeholder: "text-embedding-3-small")
                IKSRow {
                    Text("Dimensions").fixedSize()
                    TextField(text: $dimensionText, prompt: Text("768").foregroundStyle(IK.tertiary)) { Text("Dimensions") }
                        .font(.system(size: 15)).monospacedDigit()
                        .foregroundStyle(dimensionInvalid ? IK.red : IK.text)
                        .multilineTextAlignment(.trailing)
                        .keyboardType(.numberPad)
                        .accessibilityLabel("Dimensions")
                }
                IKSInlineField(label: "API key", text: $apiKey,
                               placeholder: saved?.apiKeySet == true ? "Replace existing key" : "Leave empty for Ollama",
                               secure: true)
            }
            IKSFooter("Must match the model: nomic-embed-text is 768, text-embedding-3-small 1536.")
            if dimensionInvalid && !dimensionText.isEmpty {
                IKSError(text: "Dimensions must be between 1 and 8,192.")
            }

            IKSHead("State")
            IKGroup {
                IKSRow { IKSToggle("Use this embedder", isOn: $enabled) }
                if let stats {
                    IKSRow {
                        Text("\(stats.unembeddedCount.formatted()) message\(stats.unembeddedCount == 1 ? "" : "s") pending")
                            .monospacedDigit()
                            .frame(maxWidth: .infinity, alignment: .leading)
                        Text(stats.workerActive ? "Worker running" : "Worker idle")
                            .font(.system(size: 12, weight: .semibold))
                            .foregroundStyle(IK.secondary)
                            .padding(.horizontal, 8)
                            .padding(.vertical, 2)
                            .background(Capsule().fill(IK.wash(0.08)))
                    }
                }
                if let stats, saved != nil {
                    IKSValueRow(title: "Stored", value: "\(stats.embeddedCount.formatted()) message\(stats.embeddedCount == 1 ? "" : "s")")
                }
                if saved != nil && !isDirty {
                    IKSRow(vertical: 10) {
                        IKSTitleNote(title: "Test connection", note: "Embeds “ping” through the saved settings.", noteSize: 12.5)
                        Button(testing ? "Testing…" : "Test", action: onTest).ikButton().disabled(testing)
                    }
                    if let r = testResult {
                        IKSResultRow(ok: r.ok, title: r.ok ? "Connection OK" : "Test failed", detail: r.errorMessage,
                                     value: r.latencyMs > 0 ? "\(r.latencyMs) ms" : nil)
                    }
                }
            }
            if let saveError { IKSError(text: saveError) }

            if saved != nil {
                IKSHead("Danger zone")
                IKGroup {
                    storedRow
                    if confirmingDelete {
                        IKSInsetConfirm(
                            question: "Delete the embedder configuration?",
                            detail: "New messages stop getting embedded and the memory plugin fails until you set it up again. Messages already embedded stay searchable.",
                            onCancel: { confirmingDelete = false },
                            onConfirm: { confirmingDelete = false; onDelete() })
                    } else {
                        dangerRow(deleting ? "Working…" : "Delete configuration", busy: deleting) { confirmingDelete = true }
                    }
                }
            }
        } bar: {
            if isDirty {
                IKSaveBar(summary: SettingsFormat.unsaved(changeCount), canSave: !saving && !dimensionInvalid,
                          onRevert: onRevert, onSave: onSave)
            }
        }
        .onChange(of: dimensions, initial: true) { _, n in
            if Int32(dimensionText) != n { dimensionText = String(n) }
        }
        .onChange(of: dimensionText) { _, text in
            if let n = Int32(text.trimmingCharacters(in: .whitespaces)), Self.dimensionRange.contains(n), n != dimensions {
                dimensions = n
            }
        }
    }
}
