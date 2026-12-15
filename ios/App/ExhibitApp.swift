import SwiftUI
import WidgetKit

@main
struct ExhibitApp: App {
    @UIApplicationDelegateAdaptor(ExhibitDelegate.self) private var delegate
    @State private var session = LibrarySession()
    @Environment(\.scenePhase) private var phase
    @Environment(\.openURL) private var openURL

    var body: some Scene {
        WindowGroup {
            Group {
                if !session.ready {
                    ProgressView("Opening Exhibit")
                } else if session.client == nil {
                    ConnectView()
                } else {
                    LibraryView()
                }
            }
            .environment(session)
            .tint(.ink)
            .task { await session.start() }
            .onOpenURL { url in session.open(url) }
            .onChange(of: session.browserRequest) { _, destination in
                if let destination {
                    session.browserRequest = nil
                    openURL(destination)
                }
            }
            .onChange(of: phase) { _, phase in
                if phase == .active && session.ready { Task { await session.refresh() } }
            }
            .onReceive(NotificationCenter.default.publisher(for: UIAccessibility.voiceOverStatusDidChangeNotification)) { _ in
                ExhibitHome.reload()
            }
            .onReceive(NotificationCenter.default.publisher(for: UIApplication.significantTimeChangeNotification)) { _ in
                if phase == .active && session.ready { Task { await session.refresh() } }
                ExhibitHome.reload()
            }
        }
    }
}

struct Account: Equatable {
    let origin: Origin
    let name: String
}

struct Tool: Identifiable, Hashable, Decodable, Sendable {
    let id: String
    let title: String
    let role: String
    let hasHomeWidget: Bool
}

private struct LibraryPage: Decodable {
    let account: String
    let tools: [Tool]
    let next: String
}

@Observable @MainActor
final class LibrarySession {
    private(set) var account: Account?
    private(set) var home: HomeManager?
    var client: DeviceClient? { home?.client }
    var browserRequest: URL?
    private var pendingLink: (id: String, destination: ExhibitRoute.Destination)?
    private(set) var tools: [Tool] = []
    var path: [Tool] = []
    private(set) var edits: [String: UUID] = [:]
    var address = ""
    var message: String?
    var busy = false
    var ready = false
    var privateSignIn = false
    var needsCode = false
    var pairingCode = ""
    private let authentication = Authentication()
    private var generation = UUID()
    private var active: Task<Void, Never>?

    init(home: HomeManager? = nil) {
        self.home = home
        ready = home != nil
    }

    private func resume(_ enrollment: Enrollment?, in vault: DeviceVault) {
        AuthorDrafts.purge(except: enrollment)
        home = enrollment.map { HomeManager(DeviceClient(enrollment: $0, audience: .app, vault: vault)) }
    }

    func start() async {
        guard !ready else { return }
        #if DEBUG
        // Hosted unit tests and the signed-out UI test must not touch an
        // existing enrollment, including by starting a real network request.
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil ||
            ProcessInfo.processInfo.arguments.contains("-ExhibitUITestOnboarding") {
            ready = true
            return
        }
        #endif
        do {
            let vault = try DeviceVault()
            try resume(vault.restore(), in: vault)
        } catch { message = error.localizedDescription }
        ready = true
        await refresh()
    }

    func connect() async {
        guard !busy, client == nil else { return }
        guard let origin = Origin(address) else {
            message = String(localized: "Enter an HTTPS address without a path, like https://exhibit.example.com.")
            return
        }
        message = nil
        busy = true
        defer { busy = false }
        do {
            guard let grant = try await authentication.signIn(to: origin, pairingCode: pairingCode, privately: privateSignIn) else {
                needsCode = true
                return
            }
            let vault = try DeviceVault()
            let enrollment = try vault.install(origin: origin, grant: grant)
            resume(enrollment, in: vault)
            needsCode = false
            pairingCode = ""
            privateSignIn = false
            address = ""
            busy = false
            await refresh()
        } catch MobileError.invalid(let detail) {
            pairingCode = ""
            message = detail
        } catch MobileError.offline {
            message = String(localized: "Couldn’t reach Exhibit. Check the address and your connection. For a local server, allow Local Network access in Settings.")
        } catch { message = error.localizedDescription }
    }

    func refresh(editedTool: String? = nil) async {
        guard let client, !busy else { return }
        busy = true
        let expected = generation
        active = Task {
            defer { if generation == expected { busy = false } }
            do {
                var cursor = ""
                var library: [Tool] = []
                var name = ""
                repeat {
                    let page: LibraryPage = try await client.request("/library", query: ["after": cursor])
                    guard page.next.isEmpty || page.next > cursor,
                          page.tools.allSatisfy({ Origin.isIdentifier($0.id) }) else { throw MobileError.incompatible }
                    try Task.checkCancellation()
                    library += page.tools
                    cursor = page.next
                    name = page.account
                } while !cursor.isEmpty
                guard generation == expected else { return }
                account = Account(origin: try client.enrollment.api.origin, name: name)
                tools = library.sorted { $0.title.localizedStandardCompare($1.title) == .orderedAscending }
                if let current = path.last, !tools.contains(where: { $0.id == current.id }) { path = [] }
                message = nil
                if let home, try await home.sync(), generation == expected {
                    resolveLink(using: home)
                    await home.refreshVisible(editedTool: editedTool)
                    guard try client.vault.current() == client.enrollment else { throw MobileError.expired }
                    // Handle a link that arrived during the foreground fetch.
                    if generation == expected { resolveLink(using: home) }
                } else if pendingLink != nil {
                    message = home?.syncError
                }
            } catch {
                guard generation == expected else { return }
                handleExpiration(error, from: client)
                message = error.localizedDescription
            }
        }
        await active?.value
    }

    func didEdit(_ id: String, using source: DeviceClient) async {
        guard source.enrollment == client?.enrollment else { return }
        if busy { await active?.value }
        guard source.enrollment == client?.enrollment else { return }
        await refresh(editedTool: id)
        guard source.enrollment == client?.enrollment else { return }
        edits[id] = UUID()
    }

    private func reset() {
        AuthorDrafts.purge()
        generation = UUID()
        active?.cancel()
        home = nil
        account = nil
        pendingLink = nil
        browserRequest = nil
        path = []
        tools = []
        edits = [:]
        busy = false
        needsCode = false
        pairingCode = ""
        WidgetCenter.shared.reloadAllTimelines()
    }

    func signOut() async {
        guard let client else { return }
        let enrollment = client.enrollment
        // Capture the revocation credential before invalidating the namespace.
        let token = try? client.vault.readTokenForLogout(enrollment)
        do { try client.vault.clear(enrollment) }
        catch { message = error.localizedDescription; return }
        reset()
        let expected = generation
        message = String(localized: "Signed out on this device. If offline, revoke it in Settings on your server.")
        do {
            guard let token else { return }
            try await enrollment.api.revoke(token)
            if generation == expected && self.client == nil { message = nil }
        } catch { /* Keep the remote revocation instructions visible. */ }
    }

    func open(_ url: URL) {
        guard let route = ExhibitRoute(url: url) else { return }
        switch route {
        case .setup:
            path = []
            pendingLink = nil
        case .binding(let id, let destination):
            pendingLink = (id, destination)
            if ready && client != nil { Task { await refresh() } }
        }
    }

    // A dismissed sheet can finish after another account has signed in.
    // Only the enrollment that made the request can end its own session.
    func handleExpiration(_ error: Error, from source: DeviceClient) {
        guard error as? MobileError == .expired, client?.enrollment == source.enrollment else { return }
        address = source.enrollment.address
        reset()
        message = error.localizedDescription
    }

    private func resolveLink(using home: HomeManager) {
        guard let (id, destination) = pendingLink else { return }
        pendingLink = nil
        guard let enrollment = client?.enrollment,
              let binding = home.bindings.first(where: { enrollment.placementID(for: $0.id) == id }),
              let tool = tools.first(where: { $0.id == binding.artifactId }) else {
            path = []
            message = String(localized: "That widget is no longer available. Review your tools or change the selection in Edit Widget.")
            return
        }
        path = [tool]
        // A system setting may have changed while both processes were gone.
        // A cached arrow always opens this tool. Redraw only on a mismatch.
        let appControls = ExhibitHome.useAppControls
        if (destination == .tool) != appControls { ExhibitHome.reload() }
        if destination == .browser && !appControls && binding.active && home.statuses[binding.id] == nil && !home.hideDetails {
            browserRequest = account?.origin.widgetDestination(binding.id)
        }
    }
}
