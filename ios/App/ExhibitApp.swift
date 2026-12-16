import SwiftUI
import WidgetKit

@main
struct ExhibitApp: App {
    @State private var session = LibrarySession()
    @Environment(\.scenePhase) private var phase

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
            .onChange(of: phase) { _, phase in
                if phase == .active && session.ready { Task { await session.refresh() } }
            }
        }
    }
}

struct Account: Equatable {
    let origin: Origin
    let name: String
}

struct Tool: Identifiable, Hashable, Decodable {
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
    private(set) var client: DeviceClient?
    private(set) var tools: [Tool] = []
    var path: [Tool] = []
    var address = ""
    var message: String?
    var busy = false
    var ready = false
    var needsCode = false
    var pairingCode = ""
    private let authentication = Authentication()
    private var generation = UUID()
    private var active: Task<Void, Never>?

    func start() async {
        guard !ready else { return }
        do {
            let vault = try DeviceVault()
            if let enrollment = try vault.restore() {
                client = DeviceClient(enrollment: enrollment, audience: .app, vault: vault)
            }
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
            guard let grant = try await authentication.signIn(to: origin, pairingCode: pairingCode) else {
                needsCode = true
                return
            }
            let vault = try DeviceVault()
            let enrollment = try vault.install(origin: origin, grant: grant)
            client = DeviceClient(enrollment: enrollment, audience: .app, vault: vault)
            needsCode = false
            pairingCode = ""
            address = ""
            busy = false
            await refresh()
        } catch { message = error.localizedDescription }
    }

    func refresh() async {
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
            } catch {
                guard generation == expected else { return }
                if error as? MobileError == .expired { reset() }
                message = error.localizedDescription
            }
        }
        await active?.value
    }

    private func reset() {
        generation = UUID()
        active?.cancel()
        client = nil
        account = nil
        path = []
        tools = []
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
            let _: EmptyResponse = try await enrollment.api.request("/logout", method: "POST",
                bearer: token.accessToken, timeout: 4)
            if generation == expected && self.client == nil { message = nil }
        } catch { /* Keep the remote revocation instructions visible. */ }
    }

    func open(_ url: URL) {
        guard let route = ExhibitRoute(url: url) else { return }
        if case .setup = route { path.removeAll() }
    }
}
