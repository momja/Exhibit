import SwiftUI

@Observable @MainActor
final class TemplateModel {
    let client: DeviceClient
    private let library: LibrarySession
    private(set) var designs = [Starter]()
    private(set) var busy = false
    private(set) var problem: String?

    init(client: DeviceClient, library: LibrarySession) {
        self.client = client
        self.library = library
    }

    func load() async {
        guard !busy, designs.isEmpty else { return }
        busy = true
        defer { busy = false }
        problem = nil
        do { designs = try await client.designs() }
        catch { report(error) }
    }

    func create(_ options: StarterOptions) async -> Tool? {
        guard !busy else { return nil }
        busy = true
        defer { busy = false }
        problem = nil
        do {
            let tool = try await client.create(options)
            await library.didEdit(tool.id, using: client)
            guard library.client?.enrollment == client.enrollment else { return nil }
            return tool
        } catch {
            report(error)
            return nil
        }
    }

    private func report(_ error: Error) {
        if error is CancellationError { return }
        if error as? MobileError == .expired { library.handle(error) }
        problem = error.localizedDescription
    }
}

struct TemplateList: View {
    @State private var model: TemplateModel
    let didCreate: (Tool) -> Void

    init(client: DeviceClient, library: LibrarySession, didCreate: @escaping (Tool) -> Void) {
        _model = State(initialValue: TemplateModel(client: client, library: library))
        self.didCreate = didCreate
    }

    var body: some View {
        List {
            if model.designs.isEmpty {
                if let problem = model.problem {
                    Text(problem)
                    Button("Try again") { Task { await model.load() } }
                } else { ProgressView("Loading templates") }
            }
            ForEach(model.designs) { design in
                NavigationLink {
                    TemplateSetup(model: model, design: design, didCreate: didCreate)
                } label: {
                    VStack(alignment: .leading, spacing: 6) {
                        Text(verbatim: design.title).font(.headline)
                        Text(verbatim: design.summary).font(.callout).foregroundStyle(.mutedInk)
                    }.padding(.vertical, 6)
                }
            }.listRowBackground(Color.panel)
        }
        .navigationTitle("Templates")
        .scrollContentBackground(.hidden).background(.paper)
        .task { await model.load() }
    }
}

private struct TemplateSetup: View {
    let model: TemplateModel
    let design: Starter
    let didCreate: (Tool) -> Void
    @State private var options: StarterOptions

    init(model: TemplateModel, design: Starter, didCreate: @escaping (Tool) -> Void) {
        self.model = model
        self.design = design
        self.didCreate = didCreate
        _options = State(initialValue: StarterOptions(design))
    }

    var body: some View {
        Form {
            Section {
                TextField("Title", text: $options.title)
                if let goal = options.goal {
                    Stepper("Daily goal · \(goal)", value: Binding(
                        get: { options.goal ?? goal }, set: { options.goal = $0 }
                    ), in: 1...100)
                }
                if !design.styles.isEmpty {
                    Picker("Style", selection: $options.style) {
                        ForEach(design.styles, id: \.self) { style in
                            Text(verbatim: DesignFields.styleName(style)).tag(Optional(style))
                        }
                    }
                    .pickerStyle(.segmented)
                }
            } header: {
                Text("Tool and widget")
            } footer: {
                Text("Create both in your library. You can adjust labels, preview each size and review access before installing.")
            }
            if let problem = model.problem { Text(problem).font(.callout) }
            Section {
                Button {
                    Task { if let tool = await model.create(options) { didCreate(tool) } }
                } label: {
                    if model.busy { ProgressView("Creating tool") }
                    else { Label("Create and preview", systemImage: "plus") }
                }
                .disabled(options.title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || options.title.count > 56)
            }
        }
        .disabled(model.busy)
        .interactiveDismissDisabled(model.busy)
        .navigationTitle(design.title)
        .scrollContentBackground(.hidden).background(.paper)
    }
}
