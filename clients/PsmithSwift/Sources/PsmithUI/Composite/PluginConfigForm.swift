import SwiftUI
import PsmithKit

/// Renders one row per `PsmithConfigField` against a shared `[String: Any]`
/// config dict. The dict is the source of truth — fields with no entry
/// fall back to the field's `defaultJSON` literal at render time.
///
/// Per-field controls:
/// - `.number`   → TextField with String backing; blank entry means "default"
/// - `.text`     → TextField (single line)
/// - `.textarea` → TextEditor (multi-line, ~80pt min height, bordered)
/// - `.boolean`  → Toggle
/// - `.select`   → Picker(.menu) for >4 options; popover-with-buttons
///                 for ≤4 (matches ConversationListView.sortMenu — SwiftUI
///                 macOS Menu / 2-item Picker is buggy on macOS 26).
public struct PluginConfigForm: View {
    @Environment(\.theme) private var theme
    let fields: [PsmithConfigField]
    @Binding var config: [String: Any]
    /// Available user_models for `.modelPicker` fields. Empty when
    /// the host doesn't pass any — in that case the picker
    /// renders a "no models configured" hint instead of an empty
    /// chooser.
    let availableModels: [PsmithUserModel]
    /// Provider metadata the shared `ModelPickerList` needs to
    /// render section headers + provider logos. Mirrors what
    /// `ConversationViewModel` holds — pass them through unchanged
    /// from the host. Optional: empty dicts produce a list with
    /// fallback labels and no logos.
    let providerLabels: [String: String]
    let providerTypes: [String: String]
    let providerPresetIDs: [String: String]
    /// Profiles offered by `.profilePicker` fields, as (id, name). Empty when
    /// the host passes none, in which case the control degrades to showing the
    /// stored id rather than an empty chooser — a raw uuid the user can still
    /// see beats a control that looks broken.
    let availableProfiles: [(id: String, name: String)]

    public init(
        fields: [PsmithConfigField],
        config: Binding<[String: Any]>,
        availableModels: [PsmithUserModel] = [],
        providerLabels: [String: String] = [:],
        providerTypes: [String: String] = [:],
        providerPresetIDs: [String: String] = [:],
        availableProfiles: [(id: String, name: String)] = []
    ) {
        self.fields = fields
        self._config = config
        self.availableModels = availableModels
        self.providerLabels = providerLabels
        self.providerTypes = providerTypes
        self.providerPresetIDs = providerPresetIDs
        self.availableProfiles = availableProfiles
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            // Group fields by Category so plugins with many fields
            // of the same kind (app_tools' per-tool toggles bundled
            // by capability) stay scannable. Ungrouped fields
            // (Category == "") render first, then each named
            // section in the order it first appears in `fields`.
            let groups = groupedFields()
            ForEach(groups, id: \.0) { (category, fieldsInGroup) in
                if category.isEmpty {
                    VStack(alignment: .leading, spacing: 14) {
                        ForEach(fieldsInGroup) { f in fieldRow(f) }
                    }
                } else {
                    VStack(alignment: .leading, spacing: 10) {
                        Text(category)
                            .scaledFont(.caption, weight: .semibold)
                            .foregroundStyle(.secondary)
                            .textCase(.uppercase)
                        VStack(alignment: .leading, spacing: 14) {
                            ForEach(fieldsInGroup) { f in fieldRow(f) }
                        }
                        .padding(12)
                        .background(Color.primary.opacity(0.03))
                        .clipShape(RoundedRectangle(cornerRadius: 8))
                    }
                }
            }
        }
    }

    /// Stable grouping: empty-category fields first (rendered ungrouped),
    /// then each named category in the order it first appears so a
    /// plugin's catalog ordering carries through to the rendered form.
    func groupedFields() -> [(String, [PsmithConfigField])] {
        var order: [String] = []
        var seen = Set<String>()
        var buckets: [String: [PsmithConfigField]] = [:]
        for f in fields {
            if !seen.contains(f.category) {
                seen.insert(f.category)
                order.append(f.category)
            }
            buckets[f.category, default: []].append(f)
        }
        // Empty category (ungrouped) bubbles to the front; everything
        // else preserves discovery order.
        order.sort { (a, b) in
            if a == b { return false }
            if a.isEmpty { return true }
            if b.isEmpty { return false }
            return false   // stable: relative order of named groups preserved
        }
        return order.map { ($0, buckets[$0] ?? []) }
    }

    @ViewBuilder
    private func fieldRow(_ field: PsmithConfigField) -> some View {
        let unsatisfied = field.isUnsatisfied(by: config[field.name])
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 4) {
                Text(field.display.isEmpty ? field.name : field.display)
                    .scaledFont(.callout, weight: .medium)
                if field.required {
                    Text("*")
                        .scaledFont(.callout, weight: .semibold)
                        .foregroundStyle(unsatisfied ? .red : .secondary)
                        .help("Required")
                }
                if field.merge == .appendString {
                    Text("Appends")
                        .scaledFont(.caption2, weight: .semibold)
                        .padding(.horizontal, 5)
                        .padding(.vertical, 1)
                        .background(
                            RoundedRectangle(cornerRadius: 3, style: .continuous)
                                .fill(theme.accent.opacity(0.18))
                        )
                        .foregroundStyle(theme.accent)
                        .help("This field concatenates across the profile chain and any conversation override. Your entry is added on top of inherited values, not replacing them.")
                }
            }
            control(for: field)
            if unsatisfied {
                Text("Required.")
                    .scaledFont(.caption2, weight: .medium)
                    .foregroundStyle(.red)
            }
            if !field.description.isEmpty {
                Text(field.description)
                    .scaledFont(.caption2)
                    .foregroundStyle(.tertiary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    @ViewBuilder
    private func control(for field: PsmithConfigField) -> some View {
        switch field.type {
        case .number:      numberField(field)
        case .text:        textField(field)
        case .textarea:    textareaField(field)
        case .boolean:     booleanField(field)
        case .select:      selectField(field)
        case .modelPicker: modelPickerField(field)
        case .list:        ListFieldEditor(field: field, config: $config, availableProfiles: availableProfiles)
        case .profilePicker: profilePickerField(field)
        case .autoID:
            // Machine-filled row identity. Never rendered — it exists so a
            // plugin can key state to a config row, not for a user to set.
            EmptyView()
        }
    }

    // MARK: profile picker

    /// Chooses a whole profile, so the chosen thing brings its own system
    /// prompt, model and plugins rather than just a model id.
    @ViewBuilder
    private func profilePickerField(_ field: PsmithConfigField) -> some View {
        let current = (config[field.name] as? String) ?? ""
        if availableProfiles.isEmpty {
            // No list to choose from. Show what is stored rather than an
            // empty menu, so the value is at least legible and copyable.
            Text(current.isEmpty ? "No profiles available" : current)
                .scaledFont(.caption)
                .foregroundStyle(.secondary)
                .textSelection(.enabled)
        } else {
            Picker("", selection: Binding(
                get: { current },
                set: { config[field.name] = $0 }
            )) {
                Text("Choose a profile").tag("")
                ForEach(availableProfiles, id: \.id) { p in
                    Text(p.name).tag(p.id)
                }
            }
            .labelsHidden()
            .pickerStyle(.menu)
        }
    }

    // MARK: model picker

    private func modelPickerField(_ field: PsmithConfigField) -> some View {
        ModelPickerFieldControl(
            field: field,
            allModels: availableModels,
            providerLabels: providerLabels,
            providerTypes: providerTypes,
            providerPresetIDs: providerPresetIDs,
            current: pickerSelection(for: field),
            onPick: { ref in
                config[field.name] = [
                    "provider_id": ref.providerID,
                    "model_id": ref.modelID,
                ]
            }
        )
    }

    func pickerSelection(for field: PsmithConfigField) -> (providerID: String, modelID: String)? {
        if let dict = config[field.name] as? [String: Any],
           let pid = dict["provider_id"] as? String,
           let mid = dict["model_id"] as? String,
           !pid.isEmpty, !mid.isEmpty {
            return (pid, mid)
        }
        return nil
    }

    // MARK: number

    private func numberField(_ field: PsmithConfigField) -> some View {
        TextField("", text: numberBinding(field))
            .textFieldStyle(.roundedBorder)
            .frame(maxWidth: 200)
    }

    func numberBinding(_ field: PsmithConfigField) -> Binding<String> {
        Binding<String>(
            get: {
                if let v = config[field.name] {
                    if let d = v as? Double { return formatNumber(d) }
                    if let i = v as? Int    { return String(i) }
                    if let s = v as? String { return s }
                }
                return decodeDefaultString(field) ?? ""
            },
            set: { newValue in
                let trimmed = newValue.trimmingCharacters(in: .whitespaces)
                if trimmed.isEmpty {
                    // Clearing reverts to the field's default.
                    config.removeValue(forKey: field.name)
                } else if let d = Double(trimmed) {
                    if d.rounded() == d, abs(d) < Double(Int.max) {
                        config[field.name] = Int(d)
                    } else {
                        config[field.name] = d
                    }
                } else {
                    config[field.name] = trimmed
                }
            }
        )
    }

    func formatNumber(_ d: Double) -> String {
        if d.rounded() == d, abs(d) < Double(Int.max) { return String(Int(d)) }
        return String(d)
    }

    // MARK: text

    private func textField(_ field: PsmithConfigField) -> some View {
        TextField("", text: textBinding(field))
            .textFieldStyle(.roundedBorder)
    }

    /// Shared by the text and textarea controls.
    func textBinding(_ field: PsmithConfigField) -> Binding<String> {
        Binding<String>(
            get: {
                if let s = config[field.name] as? String { return s }
                return decodeDefaultString(field) ?? ""
            },
            set: { newValue in
                config[field.name] = newValue
            }
        )
    }

    // MARK: textarea

    private func textareaField(_ field: PsmithConfigField) -> some View {
        TextEditor(text: textBinding(field))
            .scaledFont(.callout)
            .scrollContentBackground(.hidden)
            .padding(8)
            .background(Color.primary.opacity(0.04))
            .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(.separator))
            .clipShape(RoundedRectangle(cornerRadius: 6))
            .frame(minHeight: 80)
    }

    // MARK: boolean

    private func booleanField(_ field: PsmithConfigField) -> some View {
        Toggle("", isOn: booleanBinding(field))
            .labelsHidden()
            .toggleStyle(.switch)
    }

    func booleanBinding(_ field: PsmithConfigField) -> Binding<Bool> {
        Binding<Bool>(
            get: {
                if let b = config[field.name] as? Bool { return b }
                return decodeDefaultBool(field) ?? false
            },
            set: { config[field.name] = $0 }
        )
    }

    // MARK: select

    @ViewBuilder
    private func selectField(_ field: PsmithConfigField) -> some View {
        let binding = selectBinding(field)
        // Always use the popover-button style so SELECT and
        // MODEL_PICKER triggers look the same. (Earlier the form
        // forked into a native Picker(.menu) for >4 options to
        // dodge a SwiftUI macOS Menu bug, but that produced two
        // different styles in the same form — the popover already
        // scrolls, so one style covers both.)
        SelectFieldPopover(field: field, selection: binding)
    }

    func selectBinding(_ field: PsmithConfigField) -> Binding<String> {
        Binding<String>(
            get: {
                if let s = config[field.name] as? String { return s }
                return decodeDefaultString(field) ?? (field.options.first?.value ?? "")
            },
            set: { config[field.name] = $0 }
        )
    }

    // MARK: defaults decoding

    func decodeDefaultString(_ field: PsmithConfigField) -> String? {
        guard !field.defaultJSON.isEmpty,
              let data = field.defaultJSON.data(using: .utf8) else { return nil }
        if let s = try? JSONDecoder().decode(String.self, from: data) { return s }
        if let i = try? JSONDecoder().decode(Int.self, from: data)    { return String(i) }
        if let d = try? JSONDecoder().decode(Double.self, from: data) {
            if d.rounded() == d, abs(d) < Double(Int.max) { return String(Int(d)) }
            return String(d)
        }
        if let b = try? JSONDecoder().decode(Bool.self, from: data)   { return String(b) }
        return nil
    }

    func decodeDefaultBool(_ field: PsmithConfigField) -> Bool? {
        guard !field.defaultJSON.isEmpty,
              let data = field.defaultJSON.data(using: .utf8) else { return nil }
        return try? JSONDecoder().decode(Bool.self, from: data)
    }
}

/// Model-picker control for `.modelPicker` config fields.
/// Trigger button + sheet wrapping the shared `ModelPickerList` —
/// the same chooser the conversation composer uses, just filtered
/// by the field's `ModelPickerFilter`. Tapping a row commits the
/// `(provider_id, model_id)` selection to the host's config dict
/// via `onPick` and dismisses the sheet.
private struct ModelPickerFieldControl: View {
    let field: PsmithConfigField
    let allModels: [PsmithUserModel]
    let providerLabels: [String: String]
    let providerTypes: [String: String]
    let providerPresetIDs: [String: String]
    let current: (providerID: String, modelID: String)?
    let onPick: ((providerID: String, modelID: String)) -> Void

    @State private var shown = false

    private var matchingModels: [PsmithUserModel] {
        modelPickerMatches(allModels, filter: field.modelPickerFilter)
    }

    private var currentLabel: String {
        modelPickerCurrentLabel(current, in: allModels)
    }

    private var emptyHint: String {
        modelPickerEmptyHint(filter: field.modelPickerFilter)
    }

    var body: some View {
        let models = matchingModels
        if models.isEmpty {
            Text(emptyHint)
                .scaledFont(.callout)
                .foregroundStyle(.secondary)
                .padding(.vertical, 4)
        } else {
            Button {
                shown = true
            } label: {
                HStack(spacing: 4) {
                    Text(currentLabel)
                    Image(systemName: "chevron.down").scaledFont(.caption2)
                }
                .padding(.horizontal, 10)
                .padding(.vertical, 5)
                .background(Color.primary.opacity(0.04))
                .clipShape(RoundedRectangle(cornerRadius: 6))
                .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(.separator))
            }
            .buttonStyle(.plain)
            .sheet(isPresented: $shown) {
                ModelPickerSheetContent(
                    models: models,
                    providerLabels: providerLabels,
                    providerTypes: providerTypes,
                    providerPresetIDs: providerPresetIDs,
                    current: current,
                    onPick: { providerID, modelID in
                        onPick((providerID: providerID, modelID: modelID))
                        shown = false
                    },
                    onDismiss: { shown = false }
                )
            }
        }
    }
}

/// The models a `.modelPicker` field offers. Each filter flag is "must
/// be true on the model"; an unset flag is no constraint. A model with
/// no capability metadata is unknown, so it isn't offered once any
/// constraint is on.
func modelPickerMatches(_ allModels: [PsmithUserModel], filter: PsmithModelPickerFilter?) -> [PsmithUserModel] {
    guard let f = filter else { return allModels }
    return allModels.filter { m in
        let caps = m.capabilities
        if f.requiresStreaming       && !(caps?.streaming       ?? false) { return false }
        if f.requiresThinking        && !(caps?.thinking        ?? false) { return false }
        if f.requiresToolUse         && !(caps?.toolUse         ?? false) { return false }
        if f.requiresVision          && !(caps?.vision          ?? false) { return false }
        if f.requiresPromptCaching   && !(caps?.promptCaching   ?? false) { return false }
        if f.requiresGeneratesImages && !(caps?.generatesImages ?? false) { return false }
        return true
    }
}

func modelPickerCurrentLabel(_ current: (providerID: String, modelID: String)?, in allModels: [PsmithUserModel]) -> String {
    if let cur = current,
       let m = allModels.first(where: { $0.providerID == cur.providerID && $0.modelID == cur.modelID }) {
        return m.displayName
    }
    if let cur = current { return cur.modelID }
    return "(choose model)"
}

func modelPickerEmptyHint(filter: PsmithModelPickerFilter?) -> String {
    if let f = filter, f.requiresGeneratesImages {
        return "No image-generating models configured. Add one under Providers (e.g. OpenAI gpt-image-1, Google gemini-2.5-flash-image-preview)."
    }
    return "No models configured. Add one under Providers."
}

func selectFieldLabel(_ field: PsmithConfigField, selection: String) -> String {
    if let opt = field.options.first(where: { $0.value == selection }) {
        return opt.label.isEmpty ? opt.value : opt.label
    }
    return selection.isEmpty ? "(choose)" : selection
}

/// Sheet content wrapping the shared `ModelPickerList` — same
/// look + behavior as the conversation composer's
/// `ModelPickerSheet`, but parameterised by an injected
/// pre-filtered model list and a host-owned commit callback.
private struct ModelPickerSheetContent: View {
    let models: [PsmithUserModel]
    let providerLabels: [String: String]
    let providerTypes: [String: String]
    let providerPresetIDs: [String: String]
    let current: (providerID: String, modelID: String)?
    let onPick: (_ providerID: String, _ modelID: String) -> Void
    let onDismiss: () -> Void

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: 16) {
                    if !models.isEmpty {
                        Text("\(models.count) model\(models.count == 1 ? "" : "s") across \(providerCount) provider\(providerCount == 1 ? "" : "s")")
                            .scaledFont(.caption, weight: .semibold)
                            .foregroundStyle(.tertiary)
                            .textCase(.uppercase)
                            .padding(.horizontal, 4)
                    }
                    ModelPickerList(
                        models: models,
                        providerLabels: providerLabels,
                        providerTypes: providerTypes,
                        providerPresetIDs: providerPresetIDs,
                        selectedProviderID: current?.providerID,
                        selectedModelID: current?.modelID,
                        onSelect: onPick
                    )
                }
                .padding(.horizontal, 14)
                .padding(.top, 8)
                .padding(.bottom, 24)
            }
            #if os(iOS)
            .navigationTitle("Model")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("Done", action: onDismiss)
                }
            }
            #else
            .navigationTitle("Model")
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Done", action: onDismiss)
                }
            }
            #endif
        }
        #if os(iOS)
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
        #endif
    }

    private var providerCount: Int {
        Set(models.map(\.providerID)).count
    }
}

/// Popover-with-buttons select. SwiftUI's `Menu` and 2-item `Picker(.menu)`
/// render empty on macOS 26 — see feedback_swiftui_menu_macos_bug.md and
/// ConversationListView.sortMenu for the same shape.
private struct SelectFieldPopover: View {
    let field: PsmithConfigField
    @Binding var selection: String
    @State private var shown = false

    private var currentLabel: String {
        selectFieldLabel(field, selection: selection)
    }

    var body: some View {
        Button {
            shown = true
        } label: {
            HStack(spacing: 4) {
                Text(currentLabel)
                Image(systemName: "chevron.down").scaledFont(.caption2)
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 5)
            .background(Color.primary.opacity(0.04))
            .clipShape(RoundedRectangle(cornerRadius: 6))
            .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(.separator))
        }
        .buttonStyle(.plain)
        .popover(isPresented: $shown, arrowEdge: .bottom) {
            // Scroll wraps the option list so a long set (e.g.
            // imagegen's 6-option `quality` field) doesn't blow the
            // popover off-screen. ~320pt cap = ~10 rows visible.
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(field.options, id: \.value) { opt in
                        Button {
                            selection = opt.value
                            shown = false
                        } label: {
                            HStack {
                                Text(opt.label.isEmpty ? opt.value : opt.label)
                                    .foregroundStyle(.primary)
                                Spacer()
                                if opt.value == selection {
                                    Image(systemName: "checkmark")
                                        .foregroundStyle(.secondary)
                                        .scaledFont(.caption)
                                }
                            }
                            .padding(.horizontal, 14)
                            .padding(.vertical, 6)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                    }
                }
                .padding(.vertical, 4)
            }
            .frame(minWidth: 220, maxHeight: 320)
        }
    }
}
