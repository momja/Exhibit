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
        // The editor or tool already requests its own preview while covering the list.
        let sampleVersion = chat == nil && session.path.isEmpty ? session.home?.sampleVersion : nil
        NavigationStack(path: $session.path) {
            List {
                if let message = session.message {
                    Section { recovery(message) }
                        .listRowBackground(Color.panel)
                }
                ForEach(results) { tool in
                    NavigationLink(value: tool) {
                        LibraryRow(tool: tool, sampleVersion: sampleVersion)
                    }
                    .listRowBackground(Color.panel)
                }
            }
            .scrollContentBackground(.hidden)
            .background(.paper)
            .navigationTitle("Library")
            .refreshable { await session.refresh() }
            .searchable(text: $query, prompt: "Search artifacts")
            .overlay {
                if session.message == nil && results.isEmpty {
                    emptyLibrary
                }
            }
            .navigationDestination(for: Tool.self) { tool in
                if let home = session.home { ToolView(tool: tool, home: home) }
            }
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button("New artifact", systemImage: "plus") { chat = ChatStart() }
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

    private func recovery(_ message: String) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            if session.account == nil {
                Label("Couldn’t update library", systemImage: "exclamationmark.circle")
                    .font(.headline)
                if let server = session.accountServer {
                    Text(verbatim: server).font(.callout).foregroundStyle(.mutedInk)
                }
            }
            Text(message).font(.callout)
            Button("Retry") { Task { await session.refresh() } }
                .buttonStyle(.bordered)
                .controlSize(.large)
                .disabled(session.busy)
        }
        .fixedSize(horizontal: false, vertical: true)
        .padding(.vertical, 6)
    }

    @ViewBuilder private var emptyLibrary: some View {
        if session.busy {
            ProgressView("Loading library")
        } else if query.isEmpty {
            ContentUnavailableView("No artifacts yet", systemImage: "square.grid.2x2")
        } else {
            ContentUnavailableView.search(text: query)
        }
    }
}

/// Show the same selection as the live WidgetKit picker, including when
/// the user hides tool names or has two tools with the same title.
struct ApprovedInstallation: View {
    let binding: HomeBinding
    let enrollment: Enrollment
    @Binding var expanded: Bool

    var body: some View {
        let widget = ApprovedWidget(id: enrollment.placementID(for: binding.id))
        let code = Text(verbatim: widget.code).monospaced().speechSpellsOutCharacters()
        Label("Allowed on this device", systemImage: "checkmark.shield")
            .font(.subheadline.weight(.semibold))
        Text("\(binding.title) · \(code)")
            .font(.callout).foregroundStyle(.secondary)
            .accessibilityIdentifier("widget-choice")
        DisclosureGroup("Add to Home Screen", isExpanded: $expanded) { InstallationGuide() }
    }
}

private struct InstallationGuide: View {
    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Touch and hold an empty area on the Home Screen. Tap Edit, then Add Widget, or tap +. Search for Jigsmith and choose a size.")
            Text("Touch and hold the widget and choose Edit Widget. Tap Artifact and choose the code shown in Jigsmith under Allowed on this device. Each copy can show a different artifact.")
            Text("To remove one copy, touch and hold it, then choose Remove Widget. Other copies and scheduled refreshes keep working.")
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
                        if let server = session.accountServer {
                            Text(verbatim: server).foregroundStyle(.secondary)
                        }
                        NavigationLink("Privacy and account") {
                            PrivacyDetails(account: account, server: session.accountServer)
                        }
                    }
                } else if session.client != nil {
                    Section("Connected account") {
                        if let server = session.accountServer { Text(verbatim: server) }
                        Text("Reconnect to confirm your account.").font(.callout)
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
                Section("Add a widget") {
                    Text("Open an artifact and review access to allow its widget on this device.")
                        .font(.callout)
                    InstallationGuide()
                }
                Section {
                    Button("Sign out", role: .destructive) {
                        Task { await session.signOut() }
                    }
                } footer: {
                    Text("Signing out deletes local data and disconnects this device’s widgets. If you’re offline, also revoke this device in Settings on the web.")
                }
            }
            .navigationTitle("Settings")
            .toolbar { Button("Done") { dismiss() } }
        }
    }
}

private struct PrivacyDetails: View {
    let account: Account
    let server: String?

    var body: some View {
        Form {
            Section {
                Text(account.name)
                if let server {
                    Text(verbatim: server).foregroundStyle(.secondary)
                    Text("Your server stores your library, saved data, chat history and device access. Ask its operator about data retention, backups and any services it uses.")
                } else {
                    Text("Jigsmith stores your library, saved data, chat history and device access.")
                }
                Link("Manage account on the web", destination: account.origin.url.appending(path: "settings"))
            } header: { Text("Connected account") } footer: {
                if server != nil {
                    Text("Check the signed-in account in your browser. If your server supports it, use Delete account in Settings on the web. If your server has no accounts, contact its operator.")
                } else {
                    Text("Check which account is signed in on the web. To delete it, go to Settings → Delete account.")
                }
            }
            Section("On this device") {
                Text("The app keeps access tokens in Keychain and saves drafts and widget data in protected files. Sign out to remove this app’s local data. Website sign-in is separate.")
                Text("iOS may show widgets while your device is locked. Turn on Hide widget details in Settings to hide names and data after the next reload.")
            }
            Section("Agent and widgets") {
                if server != nil {
                    Text("When you allow a chat, your server may send messages, chat history, artifact contents and saved data to its AI provider. Ask the operator which provider it uses before sharing sensitive information.")
                } else {
                    Text("When you allow a chat, Jigsmith may send messages, chat history, artifact contents and saved data to its AI provider. Check which provider is used before sharing sensitive information.")
                }
                Text("Templates and widget actions don’t call an AI model. The widget reads approved values and sends actions to Jigsmith. Schedules can refresh connected data even without a placement.")
            }
        }
        .navigationTitle("Privacy and account")
        .navigationBarTitleDisplayMode(.inline)
    }
}
