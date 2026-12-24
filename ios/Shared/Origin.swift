import Foundation

/// Origins are the only network destinations accepted from the user. A link or
/// discovery response can never provide a replacement base URL.
struct Origin: Hashable, Sendable {
    let url: URL
    var address: String { url.absoluteString }

    init?(_ input: String) {
        let text = input.trimmingCharacters(in: .whitespacesAndNewlines)
        guard text.utf8.count <= 512, !text.contains("\\"),
              !text.contains("%"), !text.contains(where: { $0.isWhitespace }),
              var parts = URLComponents(string: text, encodingInvalidCharacters: false),
              parts.scheme?.lowercased() == "https",
              parts.user == nil, parts.password == nil,
              parts.path.isEmpty || parts.path == "/",
              parts.query == nil, parts.fragment == nil,
              let host = parts.host?.lowercased(), !host.isEmpty, !host.hasSuffix("."),
              !text.hasSuffix(":"), !text.hasSuffix(":/"),
              (1...65535).contains(parts.port ?? 443) else { return nil }
        parts.scheme = "https"
        parts.host = host
        parts.path = ""
        if parts.port == 443 { parts.port = nil }
        guard let url = parts.url else { return nil }
        self.url = url
    }

    func artifact(_ id: String) -> URL? {
        guard Self.isIdentifier(id) else { return nil }
        return url.appending(path: "artifacts").appending(component: id)
    }

    func widgetDestination(_ binding: String) -> URL? {
        guard UUID(uuidString: binding) != nil else { return nil }
        return url.appending(path: "mobile/open").appending(component: binding)
    }

    static func isIdentifier(_ id: String) -> Bool {
        (1...128).contains(id.utf8.count) && id.utf8.allSatisfy {
            (48...57).contains($0) || (65...90).contains($0) ||
            (97...122).contains($0) || $0 == 45 || $0 == 95
        }
    }
}

enum JigsmithRoute: Equatable {
    enum Destination: String {
        case browser = "widget"
        case tool
    }
    case binding(String, Destination)
    case setup

    init?(url: URL) {
        if url.absoluteString == "com.momja.jigsmith://setup" {
            self = .setup
            return
        }
        guard let host = url.host, let destination = Destination(rawValue: host) else { return nil }
        let route = Self.binding(String(url.path.dropFirst()), destination)
        // An exact round trip also excludes credentials, escaped paths,
        // extra components, query parameters, fragments and other schemes.
        guard route.url?.absoluteString == url.absoluteString else { return nil }
        self = route
    }

    var url: URL? {
        switch self {
        case .setup: return URL(string: "com.momja.jigsmith://setup")
        case .binding(let id, let destination):
            guard UUID(uuidString: id)?.uuidString.lowercased() == id else { return nil }
            return URL(string: "com.momja.jigsmith://" + destination.rawValue + "/" + id)
        }
    }
}
