import SwiftUI

struct DefinitionView: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(\.scenePhase) private var phase
    @State private var previewSelection = WidgetPreview.Selection()
    @State private var model: DefinitionEditor
    @State private var removing = false
    @State private var confirming = false
    @State private var discarding = false
    @FocusState private var writing: Bool

    init(tool: Tool, client: DeviceClient, library: LibrarySession) {
        _model = State(initialValue: DefinitionEditor(tool, client: client, library: library))
    }

    var body: some View {
        Form {
            if let draft = model.draft {
                if let newer = model.newer { conflict(draft, newer) }
                if model.text.isEmpty, !model.starters.isEmpty {
                    Section {
                        Menu("Start with a layout", systemImage: "square.grid.2x2") {
                            ForEach(model.starters) { design in
                                Button(design.title) {
                                    expanded = false
                                    model.replace(with: design.body)
                                    Task { await model.check() }
                                }
                            }
                        }
                    } footer: {
                        Text("Check the storage keys and fields against your existing tool. This adds a definition only.")
                    }
                }
                if let design = model.fields { settings(design) }
                Section {
                    DisclosureGroup("Definition JSON", isExpanded: $expanded) {
                        TextEditor(text: Binding(get: { model.text }, set: model.replace))
                            .autocorrectionDisabled().textInputAutocapitalization(.never)
                            .font(.caption.monospaced()).frame(height: 260).focused($writing)
                            .accessibilityLabel("Definition JSON")
                    }
                    Button("Check and preview") {
                        writing = false
                        Task { await model.check() }
                    }.disabled(model.text.isEmpty || model.newer != nil)
                } footer: {
                    Text("Drafts are stored on this device. Preview sends a copy to Exhibit without saving it. Changes to access require a new review.")
                }
                if let value = model.preview { preview(value) }
                if let problem = model.problem { Text(verbatim: problem).font(.callout).textSelection(.enabled) }
                if draft.changed {
                    Button("Discard draft", role: .destructive) { discarding = true }
                        .confirmationDialog("Discard your edits?", isPresented: $discarding) {
                            Button("Discard", role: .destructive) { model.reset(to: model.newer ?? draft.base) }
                        }
                }
                if !draft.base.body.isEmpty && model.newer == nil {
                    Section {
                        Button("Delete Home Screen definition", role: .destructive) { removing = true }
                            .confirmationDialog("Disconnect every device using this widget?", isPresented: $removing) {
                                Button("Delete definition", role: .destructive) { Task { await model.save(remove: true) } }
                            } message: {
                                Text("The tool, its gallery tile, saved data and schedules will remain. Restoring a version won’t restore device access.")
                            }
                    } footer: {
                        Text("You can manage schedules on the tool screen. Removing a copy in iOS leaves this definition available.")
                    }
                }
            } else if let problem = model.problem {
                Section {
                    Text(verbatim: problem)
                    Button("Try again") { Task { await model.load() } }
                }
            }
        }
        .disabled(model.working)
        .scrollContentBackground(.hidden).background(.paper)
        .scrollDismissesKeyboard(.interactively)
        .navigationTitle("Edit Home Screen")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .confirmationAction) {
                Button("Save") {
                    if model.needsConfirmation { confirming = true }
                    else { Task { await model.save() } }
                }
                .disabled(!model.canSave)
                .confirmationDialog("Does this match the current tool?", isPresented: $confirming) {
                    Button("Confirm compatibility and save") { Task { await model.save(confirmed: true) } }
                } message: {
                    Text("The source changed. Check that each storage key, field and operation still has the same meaning. Each device must review access again.")
                }
            }
            ToolbarItemGroup(placement: .keyboard) {
                Spacer()
                Button("Done") { writing = false }
            }
        }
        .overlay { if model.working { ProgressView().padding().background(.regularMaterial, in: Capsule()) } }
        .onChange(of: model.complete) { _, complete in if complete { dismiss() } }
        .onChange(of: phase) { _, phase in
            if phase == .background { model.persist() }
            if phase == .active, model.preview != nil { Task { await model.check() } }
        }
        .onDisappear { model.persist() }
        .task {
            if model.draft == nil {
                await model.load()
                expanded = model.fields == nil && (model.starters.isEmpty || !model.text.isEmpty)
            }
        }
    }

    @State private var expanded = false

    private func settings(_ design: DesignFields) -> some View {
        Section("Appearance") {
            ForEach(design.fields) { field in
                let input = Binding(get: { model.fields?[field] ?? "" }, set: { model.change(field, to: $0) })
                if field.choices.isEmpty {
                    VStack(alignment: .leading) {
                        Text(verbatim: field.name).font(.caption).foregroundStyle(.mutedInk)
                        TextField(field.name, text: input, axis: .vertical)
                            .accessibilityIdentifier("design-" + field.id)
                    }
                } else {
                    Picker(field.name, selection: input) {
                        ForEach(field.choices, id: \.self) { value in Text(verbatim: DesignFields.styleName(value)).tag(value) }
                    }
                }
            }
        }
    }

    private func conflict(_ draft: DefinitionDraft, _ newer: HomeDocument) -> some View {
        Section {
            Text("The saved version changed after you started editing. Compare both copies, then choose which one to keep editing.")
            DefinitionText(label: "Saved version \(newer.headSeq)", text: newer.body)
            DefinitionText(label: "Your draft", text: draft.text)
            Button("Keep editing my draft") { model.keepDraft() }
            Button("Discard mine and use saved version", role: .destructive) { model.reset(to: newer) }
        } header: { Text("Review changes") }
    }

    @ViewBuilder private func preview(_ value: HomePreview) -> some View {
        Section {
            WidgetPreview(value: value.projection, selection: $previewSelection, simulate: model.simulate)
        } footer: {
            Text("Live preview against current data. Trying a control won’t save changes.")
        }
        Section("Uses") {
            ForEach(value.access.reads, id: \.self) { AccessRule(rule: $0) }
        }
        Section("Can change") {
            if value.access.writes.isEmpty { Text("Read only") }
            ForEach(value.access.writes, id: \.self) { AccessRule(rule: $0) }
        }
    }
}

struct DefinitionText: View {
    let label: LocalizedStringKey
    let text: String

    var body: some View {
        DisclosureGroup(label) {
            if text.isEmpty { Text("No Home Screen widget") }
            else { Text(verbatim: text).font(.caption.monospaced()).textSelection(.enabled) }
        }
    }
}
