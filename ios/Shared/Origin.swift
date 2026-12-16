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

enum ExhibitRoute: Equatable {
    case binding(String)
    case setup

    init?(url: URL) {
        guard url.scheme == "com.momja.exhibit", url.user == nil, url.password == nil,
              url.query == nil, url.fragment == nil, url.port == nil else { return nil }
        switch url.host {
        case "setup" where url.absoluteString == "com.momja.exhibit://setup":
            self = .setup
        case "widget":
            let id = String(url.path.dropFirst())
            guard Origin.isIdentifier(id), url.absoluteString == "com.momja.exhibit://widget/" + id
            else { return nil }
            self = .binding(id)
        default: return nil
        }
    }

    var url: URL? {
        switch self {
        case .setup: URL(string: "com.momja.exhibit://setup")
        case .binding(let id): Origin.isIdentifier(id) ? URL(string: "com.momja.exhibit://widget/" + id) : nil
        }
    }
}
