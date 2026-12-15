import SwiftUI

struct ToolHistory: View {
    @State private var model: HistoryModel
    @State private var chat: ChatStart?

    init(tool: Tool, client: DeviceClient, library: LibrarySession) {
        _model = State(initialValue: HistoryModel(tool: tool, client: client, library: library))
    }

    var body: some View {
        List {
            HistoryStatus(model: model) { await model.refresh() }
            Section {
                Button("Continue with current version") { chat = ChatStart(tool: model.tool) }
            } footer: { Text("Opening history won’t start the agent. Sending a message may use your allowance.") }
            Section("Versions") {
                ForEach(model.versions) { version in
                    NavigationLink {
                        VersionDetail(model: model, version: version)
                    } label: {
                        VStack(alignment: .leading, spacing: 5) {
                            if version.current { Text("Version \(version.seq) · Current").bold() }
                            else { Text("Version \(version.seq)").bold() }
                            Text(verbatim: version.message.isEmpty ? version.origin : version.message)
                                .font(.callout).lineLimit(3)
                            if let date = HomeDate.parse(version.createdAt, zone: "UTC") {
                                Text(date, format: .dateTime.year().month().day().hour().minute())
                                    .font(.caption).foregroundStyle(.mutedInk)
                            }
                        }
                    }
                }
            }
            Section("Conversations") {
                if model.conversations.isEmpty && !model.loading { Text("No saved conversations") }
                ForEach(model.conversations) { item in
                    NavigationLink {
                        ConversationHistory(model: model, item: item)
                    } label: {
                        VStack(alignment: .leading, spacing: 4) {
                            Text(verbatim: item.title.isEmpty ? String(localized: "Untitled conversation") : item.title)
                            if item.versionSeq > 0 { Text("Version \(item.versionSeq)").font(.caption).foregroundStyle(.mutedInk) }
                        }
                    }
                }
            }
        }
        .navigationTitle("History")
        .scrollContentBackground(.hidden).background(.paper)
        .task { await model.refresh() }
        .refreshable { await model.refresh() }
        .sheet(item: $chat) { ChatView($0, client: model.client, library: model.library) }
    }
}

private struct HistoryStatus: View {
    let model: HistoryModel
    let retry: () async -> Void

    var body: some View {
        if model.loading || model.restoring { ProgressView() }
        if let problem = model.problem {
            Text(verbatim: problem)
            Button("Refresh") { Task { await retry() } }
        }
    }
}

private struct VersionDetail: View {
    @Environment(\.dismiss) private var dismiss
    let model: HistoryModel
    let version: ToolVersion
    @State private var restoring = false
    @State private var onlyWidget = false

    var body: some View {
        List {
            HistoryStatus(model: model) { await model.compare(version) }
            if let pair = model.comparison, pair.past.headSeq == version.seq {
                Section("Compared with version \(pair.now.headSeq)") {
                    Label(pair.widgetChanged ? "Different Home Screen definition" : "Same Home Screen definition",
                          systemImage: "rectangle.grid.2x2")
                    Label(pair.sourceChanged ? "Different tool source" : "Same tool source", systemImage: "doc.text")
                    DefinitionText(label: "Version \(version.seq)", text: pair.past.body)
                    if pair.widgetChanged { DefinitionText(label: "Current definition", text: pair.now.body) }
                }
                if pair.now.headSeq != pair.past.headSeq {
                    Section {
                        if pair.canReplaceWidget {
                            Button("Restore widget only") { onlyWidget = true }
                                .confirmationDialog("Use this definition with today’s data?", isPresented: $onlyWidget) {
                                    Button("Restore widget only") { restore(widgetOnly: true) }
                                } message: {
                                    Text("The tool, gallery tile and saved data stay as they are. Changes in access require a new review.")
                                }
                        }
                        Button("Restore entire version", role: .destructive) { restoring = true }
                            .confirmationDialog("Restore version \(version.seq)?", isPresented: $restoring) {
                                Button("Restore entire version", role: .destructive) { restore(widgetOnly: false) }
                            } message: {
                                Text("This replaces the tool, gallery tile, Home Screen definition and your saved data with that version. It can affect everyone using shared data. Your current version stays in history. Review device access again.")
                            }
                    } footer: {
                        if pair.sourceChanged {
                            Text("The source has changed. Check the widget against the current tool in the editor before reusing it.")
                        } else {
                            Text("Restoring creates a new version. It never restores revoked access.")
                        }
                    }
                }
            }
        }
        .disabled(model.restoring)
        .navigationTitle("Version \(version.seq)")
        .scrollContentBackground(.hidden).background(.paper)
        .task { await model.compare(version) }
    }

    private func restore(widgetOnly: Bool) {
        Task {
            if await model.restore(widgetOnly: widgetOnly) { dismiss() }
        }
    }
}

private struct ConversationHistory: View {
    let model: HistoryModel
    let item: Conversation
    @State private var chat: ChatStart?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                HistoryStatus(model: model) { await model.open(item) }
                ConversationLines(lines: model.lines)
                if !model.loading && model.problem == nil {
                    if item.resumable {
                        Text("Continue using the current version and saved data. This won’t restore an older version.")
                            .font(.callout).foregroundStyle(.mutedInk)
                        Button("Continue this conversation") { chat = ChatStart(tool: model.tool, conversation: item) }
                            .buttonStyle(.borderedProminent)
                    }
                    Button("Start fresh with current version") { chat = ChatStart(tool: model.tool) }
                }
            }
            .frame(maxWidth: 640, alignment: .leading).padding(20)
        }
        .navigationTitle("Conversation")
        .background(.paper)
        .task { await model.open(item) }
        .sheet(item: $chat) { ChatView($0, client: model.client, library: model.library) }
    }
}
