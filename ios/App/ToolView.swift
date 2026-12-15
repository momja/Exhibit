import SwiftUI

struct ToolView: View {
    @Environment(LibrarySession.self) private var session
    let tool: Tool
    @State private var preview = LiveReview()
    @State private var problem: String?
    @State private var working = false
    @State private var previewSelection = WidgetPreview.Selection()
    @State private var controlSize = HomeSize.large
    @State private var approval: WidgetReview?
    @State private var removing = false
    @State private var guide = false
    @State private var chat: ChatStart?
    @State private var schedules = ScheduleModel()
    @Environment(\.scenePhase) private var phase
    @Environment(\.accessibilityVoiceOverEnabled) private var voiceOver

    private var useAppControls: Bool { voiceOver || ExhibitHome.useAppControls }
    private var binding: HomeBinding? { session.home?.binding(for: tool.id) }
    private var live: Tool { session.tools.first { $0.id == tool.id } ?? tool }

    private struct ReviewSource: Equatable {
        let tool: Tool
        let edit: UUID?
        let active: Bool
    }

    var body: some View {
        let source = ReviewSource(tool: live, edit: session.edits[live.id], active: phase == .active && chat == nil)
        List {
            if let problem {
                Section {
                    Text(problem).font(.callout)
                    if useAppControls, let binding, binding.active {
                        refreshButton(binding)
                    } else {
                        Button("Try again") { Task { await load() } }
                    }
                }
            }
            if live.hasHomeWidget {
                if let review = preview.value {
                    if useAppControls, problem == nil, !review.review.access.writes.isEmpty,
                       let binding, binding.active, let home = session.home, !home.hideDetails {
                        let freshness = review.projection.freshness
                        WidgetControls(home: home, binding: binding, freshness: freshness, size: $controlSize) { change in
                            Task { await confirm(change, using: home, binding: binding, freshness: freshness) }
                        }
                        .id(freshness)
                        .disabled(working || preview.loading)
                    }
                    Section {
                        WidgetPreview(value: review.projection, selection: $previewSelection) { tap in
                            guard let client = session.client else { throw MobileError.expired }
                            return try await client.review(live, simulation: tap).projection
                        }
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
                                    approval = review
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
                } else if working || preview.loading { ProgressView("Checking widget") }
            }
            Section {
                if let url = destination {
                    Link(destination: url) { Label("Open tool in browser", systemImage: "safari") }
                }
            }
            if live.owned {
                Section("Make changes") {
                    if let client = session.client {
                        NavigationLink {
                            DefinitionView(tool: live, client: client, library: session)
                        } label: {
                            Label(live.hasHomeWidget ? "Edit Home Screen" : "Create Home Screen widget", systemImage: "slider.horizontal.3")
                        }
                        NavigationLink {
                            ToolHistory(tool: live, client: client, library: session)
                        } label: {
                            Label("History", systemImage: "clock.arrow.circlepath")
                        }
                    }
                    Button { chat = ChatStart(tool: live) } label: {
                        Label(live.hasHomeWidget ? "Modify" : "Ask for a widget", systemImage: "bubble.left")
                    }
                    if live.hasHomeWidget {
                        Button { chat = ChatStart(tool: live, repair: true) } label: {
                            Label("Fix with agent", systemImage: "wrench.and.screwdriver")
                        }
                    }
                }
            }
            if let client = session.client {
                ScheduleSection(tool: live, client: client, model: schedules)
            }
            if let binding {
                Section {
                    if binding.active {
                        Button("Pause on this device") {
                            Task { await stop(binding, pause: true) }
                        }
                    }
                    Button("Remove device access", role: .destructive) { removing = true }
                } footer: {
                    Text("Pausing keeps the selection for a later review. Removing access disconnects every copy on this device. Your tool and saved data stay on the server.")
                }
                .confirmationDialog("Remove access for all copies on this device?", isPresented: $removing) {
                    Button("Remove access", role: .destructive) {
                        Task { await stop(binding, pause: false) }
                    }
                }
            }
        }
        .navigationTitle(live.title)
        .navigationBarTitleDisplayMode(.inline)
        .scrollContentBackground(.hidden)
        .background(.paper)
        .task(id: source) {
            if source.active { await load() }
        }
        .task(id: phase) {
            if phase == .active, let client = session.client {
                await schedules.update(live, using: client, library: session)
            }
        }
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.significantTimeChangeNotification)) { _ in
            if source.active { Task { await load() } }
        }
        .sheet(item: $chat) { start in
            if let client = session.client { ChatView(start, client: client, library: session) }
        }
        .refreshable {
            await load()
            if let client = session.client {
                await schedules.update(live, using: client, library: session)
            }
        }
        .overlay {
            if (working || preview.loading) && preview.value != nil {
                ProgressView().padding().background(.regularMaterial, in: Capsule())
            }
        }
        .sheet(item: $approval) { review in
            ReviewAccess(review: review) { outcome in
                guide = outcome == .approved
                Task { await load() }
            }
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
            if let enrollment = session.client?.enrollment {
                let widget = ApprovedWidget(id: enrollment.placementID(for: binding.id))
                Text("\(binding.title) · \(widget.code)").font(.callout).foregroundStyle(.secondary)
            }
            DisclosureGroup("Add to Home Screen", isExpanded: $guide) { InstallationGuide() }
            refreshButton(binding)
        }
    }

    private func refreshButton(_ binding: HomeBinding) -> some View {
        Button("Refresh widget") {
            Task {
                await run {
                    try await session.home?.recover(binding)
                    try await refreshReview()
                }
            }
        }
    }

    private func confirm(_ change: WidgetChange, using home: HomeManager, binding: HomeBinding, freshness: String) async {
        guard phase == .active, home === session.home else { return }
        await run {
            try await home.save(change, for: binding, matching: freshness)
            UIAccessibility.post(notification: .announcement, argument: String(localized: "Change saved."))
            try await refreshReview()
        }
    }

    // Approval, pause and removal invalidate both preview controls and
    // review tokens, even when the tool and its saved data didn't change.
    private func stop(_ binding: HomeBinding, pause: Bool) async {
        await run {
            try await session.home?.stop(binding, pause: pause)
            guide = false
            try await refreshReview()
        }
    }

    private func load() async {
        guard !working else { return }
        problem = nil
        do { try await refreshReview() }
        catch { report(error) }
    }

    private func refreshReview() async throws {
        guard live.hasHomeWidget, let client = session.client else { preview.clear(); return }
        try await preview.refresh(live, using: client, library: session)
    }

    private func run(_ body: () async throws -> Void) async {
        guard !working else { return }
        working = true
        defer { working = false }
        problem = nil
        do { try await body() }
        catch { report(error) }
    }

    private func report(_ error: Error) {
        if error as? MobileError == .expired { session.handle(error) }
        problem = error.localizedDescription
    }
}

struct WidgetPreview: View {
    // The result can disappear while an edit is being validated. Keep
    // the reader's selection in the enclosing screen through that gap.
    struct Selection {
        var size: HomeSize = .small
        var portrait = false

        var dimensions: CGSize {
            if size == .extraLarge && portrait { return CGSize(width: 329, height: 500) }
            return size.previewSize
        }
    }

    let value: HomeProjection
    @Binding var selection: Selection
    var simulate: ((PreviewTap) async throws -> HomeProjection)?

    var body: some View {
        VStack(spacing: 14) {
            Picker("Size", selection: $selection.size) {
                ForEach(HomeSize.allCases, id: \.self) { size in
                    Text(size.label).tag(size)
                }
            }
            .pickerStyle(.segmented)
            #if compiler(>=6.4)
            if #available(iOS 27, *), selection.size == .extraLarge {
                Toggle("Portrait layout", isOn: $selection.portrait).font(.subheadline)
            }
            #endif
            PreviewCanvas(value: value, size: selection.size, dimensions: selection.dimensions, simulate: simulate)
                .id(value.freshness)
        }
        .padding(.vertical, 6)
    }
}

private struct PreviewCanvas: View {
    let value: HomeProjection
    let size: HomeSize
    let dimensions: CGSize
    let simulate: ((PreviewTap) async throws -> HomeProjection)?
    @State private var after: HomeProjection?
    @State private var message: String?
    @State private var trying = false

    private func tryControl(_ control: HomeControl) {
        guard let number = control.preview, let simulate, !trying else { return }
        trying = true
        let tap = PreviewTap(number: number, freshness: value.freshness)
        Task {
            defer { trying = false }
            do {
                after = try await simulate(tap)
                message = String(localized: "Preview only · \(control.label)")
            } catch {
                message = String(localized: "Refresh the preview to try this action again.")
            }
        }
    }

    private var interaction: ((HomeControl) -> Void)? {
        guard after == nil, !trying, simulate != nil else { return nil }
        return { control in tryControl(control) }
    }

    var body: some View {
        VStack(spacing: 14) {
            GeometryReader { area in
                let width = dimensions.width
                let height = dimensions.height
                let scale = min(1, max(0, area.size.width - 4) / width)
                HomePanel(value: after ?? value, size: size, simulate: interaction)
                .padding(15)
                .frame(width: width, height: height)
                .foregroundStyle(.ink)
                .background(.paper, in: RoundedRectangle(cornerRadius: 24, style: .continuous))
                .overlay(RoundedRectangle(cornerRadius: 24).stroke(.secondary.opacity(0.18)))
                .scaleEffect(scale)
                .position(x: area.size.width / 2, y: area.size.height / 2)
            }
            .aspectRatio((dimensions.width + 4) / (dimensions.height + 4), contentMode: .fit)
            .frame(maxWidth: dimensions.width + 4)
            if trying { ProgressView("Trying action") }
            if let message {
                Label(message, systemImage: "eye").font(.footnote).foregroundStyle(.secondary)
            }
            if after != nil {
                Button("Reset preview") {
                    after = nil
                    message = nil
                }
                .buttonStyle(.bordered)
            }
        }
    }
}
