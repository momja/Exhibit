import SwiftUI

struct LibraryView: View {
    @Environment(LibrarySession.self) private var session
    @State private var query = ""
    @State private var showingSettings = false

    private var results: [Tool] {
        session.tools.filter { query.isEmpty || $0.title.localizedStandardContains(query) }
    }

    var body: some View {
        @Bindable var session = session
        NavigationStack(path: $session.path) {
            List(results) { tool in
                NavigationLink(value: tool) {
                    VStack(alignment: .leading, spacing: 6) {
                        Text(tool.title).font(.headline)
                        if tool.hasHomeWidget {
                            Label("Home Screen", systemImage: "rectangle.grid.2x2")
                                .font(.caption).foregroundStyle(.mutedInk)
                        }
                    }.padding(.vertical, 6)
                }
                .listRowBackground(Color.panel)
            }
            .scrollContentBackground(.hidden)
            .background(.paper)
            .navigationTitle("Library")
            .refreshable { await session.refresh() }
            .safeAreaInset(edge: .top) {
                if let message = session.message {
                    HStack {
                        Text(message).font(.callout)
                        Button("Retry") { Task { await session.refresh() } }
                    }.padding().background(.panel)
                }
            }
            .searchable(text: $query, prompt: "Search tools")
            .overlay {
                if session.busy && results.isEmpty {
                    ProgressView("Loading library")
                } else if results.isEmpty {
                    if query.isEmpty {
                        ContentUnavailableView("No tools yet", systemImage: "square.grid.2x2")
                    } else {
                        ContentUnavailableView.search(text: query)
                    }
                }
            }
            .navigationDestination(for: Tool.self) { tool in ToolView(tool: tool) }
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("Settings", systemImage: "gearshape") { showingSettings = true }
                }
            }
            .sheet(isPresented: $showingSettings) { SettingsView() }
        }
    }
}

struct ToolView: View {
    @Environment(LibrarySession.self) private var session
    let tool: Tool

    var body: some View {
        List {
            if let url = session.account?.origin.artifact(tool.id) {
                Link(destination: url) {
                    Label("Open tool in browser", systemImage: "safari")
                }
            }
            Section("Home Screen") { InstallationGuide() }
        }
        .navigationTitle(tool.title)
    }
}

struct InstallationGuide: View {
    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Allow a widget on this device first.")
            Text("Touch and hold an empty spot on the Home Screen. Tap Edit, then Add Widget, or tap +. Search for Exhibit and choose a size.")
            Text("Touch and hold the widget, choose Edit Widget, then select a tool. Each copy can show a different tool.")
        }
        .font(.callout).padding(.vertical, 6)
    }
}

struct SettingsView: View {
    @Environment(LibrarySession.self) private var session
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            Form {
                if let account = session.account {
                    Section("Connected account") {
                        Text(account.name)
                        Text(account.origin.address).foregroundStyle(.secondary)
                    }
                }
                Section("Add a widget") { InstallationGuide() }
                Section {
                    Button("Sign out", role: .destructive) {
                        Task { await session.signOut() }
                    }
                } footer: {
                    Text("This clears local data and disconnects this device’s widgets. If you’re offline, also revoke the device in Settings on the web.")
                }
            }
            .navigationTitle("Settings")
            .toolbar { Button("Done") { dismiss() } }
        }
    }
}
