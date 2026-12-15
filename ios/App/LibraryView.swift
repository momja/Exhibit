import SwiftUI

struct LibraryView: View {
    @Environment(LibrarySession.self) private var session
    @State private var query = ""
    @State private var showingSettings = false
    @State private var chat: ChatStart?

    private var results: [Tool] {
        session.tools.filter { query.isEmpty || $0.title.localizedStandardContains(query) }
    }

    var body: some View {
        @Bindable var session = session
        NavigationStack(path: $session.path) {
            List(results) { tool in
                NavigationLink(value: tool) {
                    LibraryRow(tool: tool)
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
                ToolbarItem(placement: .topBarLeading) {
                    Button("New tool", systemImage: "plus") { chat = ChatStart() }
                        .accessibilityIdentifier("new-tool")
                }
                ToolbarItem(placement: .topBarTrailing) {
                    Button("Settings", systemImage: "gearshape") { showingSettings = true }
                }
            }
            .sheet(isPresented: $showingSettings) { SettingsView() }
            .sheet(item: $chat) { start in
                if let client = session.client { ChatView(start, client: client, library: session) }
            }
        }
    }
}

struct InstallationGuide: View {
    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Open a tool and review access to allow its widget on this device.")
            Text("Touch and hold an empty spot on the Home Screen. Tap Edit, then Add Widget, or tap +. Search for Exhibit and choose a size.")
            Text("Touch and hold the widget, choose Edit Widget, then select a tool. Each copy can show a different tool.")
            Text("To remove one copy, touch and hold it and choose Remove Widget. Other copies and schedules continue working.")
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
                        NavigationLink("Privacy and account") { PrivacyDetails(account: account) }
                    }
                }
                if let home = session.home {
                    Section {
                        Toggle("Hide widget details", isOn: Binding(get: { home.hideDetails }, set: home.setPrivacy))
                        if let warning = home.syncError { Text(warning).font(.callout) }
                    } footer: {
                        Text("Use neutral names in Edit Widget and hide all data and controls, even when unlocked. iOS can keep the current view until the next reload.")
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

private struct PrivacyDetails: View {
    let account: Account

    var body: some View {
        Form {
            Section {
                Text(account.name)
                Text(account.origin.address).foregroundStyle(.secondary)
                Text("Your server stores your library, saved data, chat history and device access. Ask its operator about data retention, backups and any services it uses.")
                Link("Manage account on the web", destination: account.origin.url.appending(path: "settings"))
            } header: { Text("Your server") } footer: {
                Text("Confirm the signed-in account in your browser. Use Delete account in web Settings if your server supports it. For a server without accounts, contact its operator.")
            }
            Section("On this device") {
                Text("The app keeps access tokens in Keychain and saves drafts and widget data in protected files. Sign out to remove this app’s local data. Website sign-in is separate.")
                Text("iOS may show widgets while locked. Hide widget details in Settings to replace content and names after the next reload.")
            }
            Section("Agent and widgets") {
                Text("When you allow a chat, your server may send messages, chat history, tool contents and saved data to its AI provider. Ask the operator which provider it uses before sharing sensitive information.")
                Text("Templates and widget actions don’t call an AI model. The widget reads approved values and sends actions to Exhibit. Server schedules can refresh connected data even without a placement.")
            }
        }
        .navigationTitle("Privacy and account")
        .navigationBarTitleDisplayMode(.inline)
    }
}
