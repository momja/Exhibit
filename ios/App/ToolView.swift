import SwiftUI

struct ToolView: View {
    @Environment(LibrarySession.self) private var session
    let tool: Tool
    @State private var review: WidgetReview?
    @State private var problem: String?
    @State private var working = false
    @State private var reviewing = false
    @State private var removing = false
    @State private var guide = false

    private var binding: HomeBinding? { session.home?.binding(for: tool.id) }
    private var live: Tool { session.tools.first { $0.id == tool.id } ?? tool }

    var body: some View {
        List {
            if let problem {
                Section {
                    Text(problem).font(.callout)
                    Button("Try again") { Task { await load() } }
                }
            }
            if live.hasHomeWidget {
                if let review {
                    Section {
                        WidgetPreview(value: review.projection)
                    } header: {
                        Text("Home Screen")
                    } footer: {
                        Text("Live preview. Trying a control here won’t change your saved data.")
                    }
                    if let binding, binding.active {
                        approved(binding)
                    } else {
                        Section {
                            if review.review.reviewToken != nil {
                                Button {
                                    reviewing = true
                                } label: {
                                    Label("Review access", systemImage: "hand.raised")
                                }
                                .accessibilityIdentifier("review-access")
                            } else {
                                Text(review.review.compatible
                                    ? "Check the tool’s saved data before allowing this widget."
                                    : "The tool has changed. Check its storage format and confirm compatibility before allowing this widget.")
                            }
                        }
                    }
                } else if working { ProgressView("Checking widget") }
            }
            Section {
                if let url = destination {
                    Link(destination: url) { Label("Open tool in browser", systemImage: "safari") }
                }
            }
            if let binding {
                Section {
                    if binding.active {
                        Button("Pause on this device") {
                            Task { await run { try await session.home?.stop(binding, pause: true) } }
                        }
                    }
                    Button("Remove device access", role: .destructive) { removing = true }
                } footer: {
                    Text("Pausing keeps the selection for a later review. Removing access disconnects every copy on this device. Your tool and saved data stay on the server.")
                }
                .confirmationDialog("Remove access for all copies on this device?", isPresented: $removing) {
                    Button("Remove access", role: .destructive) {
                        Task { await run { try await session.home?.stop(binding, pause: false) } }
                    }
                }
            }
        }
        .navigationTitle(live.title)
        .navigationBarTitleDisplayMode(.inline)
        .scrollContentBackground(.hidden)
        .background(.paper)
        .task(id: live) { await load() }
        .refreshable { await load() }
        .overlay { if working && review != nil { ProgressView().padding().background(.regularMaterial, in: Capsule()) } }
        .sheet(isPresented: $reviewing) {
            if let review { ReviewAccess(review: review) { guide = true } }
        }
    }

    private var destination: URL? {
        guard let origin = session.account?.origin else { return nil }
        if let binding, binding.active { return origin.widgetDestination(binding.id) }
        return origin.artifact(tool.id)
    }

    @ViewBuilder private func approved(_ binding: HomeBinding) -> some View {
        Section {
            if let status = session.home?.statuses[binding.id] {
                Label { Text(status.text) } icon: { Image(systemName: "exclamationmark.circle") }
                if status == .pending {
                    Text("Exhibit is checking the original request. Refresh to confirm the result before tapping again.")
                        .font(.callout)
                } else if status == .unknown {
                    Text("Check the latest saved data in the tool before making another change.")
                        .font(.callout)
                }
            }
            Label("Allowed on this device", systemImage: "checkmark.circle")
                .font(.subheadline.weight(.semibold))
            Text("\(binding.title) · \(binding.id.prefix(6).uppercased())")
                .font(.callout).foregroundStyle(.secondary)
            DisclosureGroup("Add to Home Screen", isExpanded: $guide) { InstallationGuide() }
            Button("Refresh widget") {
                Task {
                    await run { try await session.home?.recover(binding) }
                    await load()
                }
            }
        }
    }

    private func load() async {
        guard live.hasHomeWidget, let client = session.client else { return }
        await run { review = try await client.review(live) }
    }

    private func run(_ body: () async throws -> Void) async {
        guard !working else { return }
        working = true
        defer { working = false }
        problem = nil
        do { try await body() }
        catch {
            if error as? MobileError == .expired { session.handle(error) }
            problem = error.localizedDescription
        }
    }
}

struct WidgetPreview: View {
    let value: HomeProjection
    @State private var size: HomeSize = .small
    @State private var simulation: String?

    var body: some View {
        VStack(spacing: 14) {
            Picker("Size", selection: $size) {
                ForEach(HomeSize.allCases, id: \.self) { size in
                    Text(size.label).tag(size)
                }
            }
            .pickerStyle(.segmented)
            GeometryReader { area in
                let width = size.previewSize.width
                let height = size.previewSize.height
                let scale = min(1, (area.size.width - 4) / width)
                HomePanel(value: value, size: size, simulate: { control in
                    simulation = String(localized: "Preview only · \(control.label)")
                })
                .padding(15)
                .frame(width: width, height: height)
                .foregroundStyle(.ink)
                .background(.paper, in: RoundedRectangle(cornerRadius: 24, style: .continuous))
                .overlay(RoundedRectangle(cornerRadius: 24).stroke(.secondary.opacity(0.18)))
                .scaleEffect(scale)
                .position(x: area.size.width / 2, y: area.size.height / 2)
            }
            .frame(maxWidth: size.previewSize.width + 4)
            .aspectRatio((size.previewSize.width + 4) / (size.previewSize.height + 4), contentMode: .fit)
            if let simulation {
                Label(simulation, systemImage: "eye").font(.footnote).foregroundStyle(.secondary)
            }
        }
        .padding(.vertical, 6)
    }
}
