import SwiftUI

@main
struct ExhibitApp: App {
    @State private var session = LibrarySession()

    var body: some Scene {
        WindowGroup {
            Group {
                if session.account == nil {
                    ConnectView()
                } else {
                    LibraryView()
                }
            }
            .environment(session)
            .tint(.ink)
            .onOpenURL { url in session.open(url) }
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

@Observable @MainActor
final class LibrarySession {
    var account: Account?
    var tools: [Tool] = []
    var path: [Tool] = []
    var address = ""
    var message: String?
    var busy = false

    func connect() async {
        guard Origin(address) != nil else {
            message = String(localized: "Enter an HTTPS address without a path, like https://exhibit.example.com.")
            return
        }
        message = String(localized: "This server needs mobile sign-in support.")
    }

    func open(_ url: URL) {
        guard let route = ExhibitRoute(url: url) else { return }
        if case .setup = route { path.removeAll() }
    }
}
