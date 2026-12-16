import Foundation

enum MobileError: LocalizedError, Equatable {
    case incompatible, badCallback, unavailable, expired, denied, missing, conflict, invalid(String)
    case locked, throttled(Int), offline, cancelled, uncertain, review, paused

    var errorDescription: String? {
        switch self {
        case .incompatible: String(localized: "Check the server address or update Exhibit. This app needs mobile protocol 1 and Home Screen schema 1.")
        case .badCallback: String(localized: "Sign-in couldn’t be verified. Connect again.")
        case .unavailable: String(localized: "The server is unavailable. Try again shortly.")
        case .expired: String(localized: "Device access ended. Connect again to review your widgets.")
        case .denied: String(localized: "The server hasn’t allowed this request. Check access in Settings.")
        case .missing: String(localized: "This tool or widget is no longer available. Refresh your library.")
        case .conflict: String(localized: "This changed elsewhere. Refresh before continuing.")
        case .invalid(let detail): detail
        case .locked: String(localized: "Unlock this device to use Exhibit, then try again.")
        case .throttled(let delay): String(localized: "Too many requests. Try again in \(delay) seconds.")
        case .offline: String(localized: "Couldn’t reach Exhibit. Check your connection and server address.")
        case .uncertain: String(localized: "The connection ended before Exhibit could confirm the response. Refresh to check.")
        case .review: String(localized: "Review the current widget and its access before continuing.")
        case .paused: String(localized: "This server is temporarily pausing widget changes.")
        case .cancelled: String(localized: "Sign-in cancelled. You can try again.")
        }
    }
}

struct MobileToken: Codable, Sendable, Equatable {
    let accessToken: String
    let refreshToken: String
    let accessUntil: Int64
    let refreshUntil: Int64

    var expiresSoon: Bool { accessUntil <= Int64(Date.now.timeIntervalSince1970) + 60 }
}

struct MobileGrant: Decodable, Sendable {
    struct Device: Decodable, Sendable { let id: String }
    let device: Device
    let app: MobileToken
    let widget: MobileToken
}

struct EmptyResponse: Decodable, Sendable {}

enum Wire {
    static func decode<T: Decodable>(_ type: T.Type, from data: Data) throws -> T {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(type, from: data)
    }

    static func encode<T: Encodable>(_ value: T) throws -> Data {
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        return try encoder.encode(value)
    }
}

private struct Refusal: Decodable { let error: String }

private final class NoRedirect: NSObject, URLSessionTaskDelegate {
    func urlSession(_ session: URLSession, task: URLSessionTask,
                    willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest) async -> URLRequest? { nil }
}

/// The browser authenticates the user. API traffic is cookie-free, has a
/// single origin and cannot follow even a same-site redirect.
struct MobileAPI: Sendable {
    static let client = "com.momja.Exhibit"
    static let root = "/api/mobile/v1"
    let origin: Origin
    var resource: String { origin.address + Self.root }
    var exchangeFields: [String: String] {
        ["issuer": origin.address, "resource": resource, "client_id": Self.client]
    }

    func refresh(_ token: MobileToken) async throws -> MobileToken {
        var fields = exchangeFields
        fields["grant_type"] = "refresh_token"
        fields["refresh_token"] = token.refreshToken
        return try await request("/token", method: "POST", body: Wire.encode(fields), timeout: 5)
    }

    #if !WIDGET_EXTENSION
    // Sign-out has already cleared local access. If the short-lived bearer
    // expired, finish revoking this grant without restoring anything to disk.
    func revoke(_ token: MobileToken) async throws {
        do {
            let _: EmptyResponse = try await request("/logout", method: "POST", bearer: token.accessToken, timeout: 4)
        } catch MobileError.expired {
            let fresh = try await refresh(token)
            let _: EmptyResponse = try await request("/logout", method: "POST", bearer: fresh.accessToken, timeout: 4)
        }
    }
    #endif

    private static let session = clientSession(resourceLimit: 20)
    private static let interactive = clientSession(resourceLimit: 5)

    private static func clientSession(resourceLimit: TimeInterval) -> URLSession {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.httpShouldSetCookies = false
        configuration.httpCookieStorage = nil
        configuration.urlCredentialStorage = nil
        configuration.urlCache = nil
        configuration.timeoutIntervalForResource = resourceLimit
        return URLSession(configuration: configuration, delegate: NoRedirect(), delegateQueue: nil)
    }

    func request<T: Decodable & Sendable>(
        _ path: String, method: String = "GET", body: Data? = nil, bearer: String? = nil,
        query: [String: String] = [:], timeout: TimeInterval = 12, limit: Int = 256 * 1024
    ) async throws -> T {
        guard path.hasPrefix("/"), !path.contains(".."), !path.contains("%"),
              !path.contains("?"), !path.contains("#"),
              var parts = URLComponents(url: origin.url, resolvingAgainstBaseURL: false)
        else { throw MobileError.incompatible }
        parts.path = Self.root + path
        if !query.isEmpty { parts.queryItems = query.map(URLQueryItem.init) }
        guard let url = parts.url else { throw MobileError.incompatible }
        var request = URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: timeout)
        request.httpMethod = method
        request.httpBody = body
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if let bearer { request.setValue("Bearer " + bearer, forHTTPHeaderField: "Authorization") }
        if body != nil { request.setValue("application/json", forHTTPHeaderField: "Content-Type") }

        do {
            // A slow trickle can reset the per-request idle timeout forever.
            // Bound the whole resource independently on the widget path.
            let session = timeout <= 5 ? Self.interactive : Self.session
            let (bytes, response) = try await session.bytes(for: request)
            defer { bytes.task.cancel() }
            guard let http = response as? HTTPURLResponse, response.url == url else { throw MobileError.incompatible }
            switch http.statusCode {
            case 200...299: break
            case 401: throw MobileError.expired
            case 403 where http.value(forHTTPHeaderField: "Exhibit-Widget-Status") == "paused": throw MobileError.paused
            case 403: throw MobileError.denied
            case 404: throw MobileError.missing
            case 409 where http.value(forHTTPHeaderField: "Exhibit-Widget-Status") == "review": throw MobileError.review
            case 412 where path == "/sessions":
                throw MobileError.invalid(String(localized: "Add an agent key in Exhibit’s web Settings to use chat. Templates work without a key."))
            case 429 where path.hasPrefix("/sessions"):
                throw MobileError.invalid(String(localized: "The agent has reached its allowance or session limit. Check Usage in Exhibit or try again later."))
            case 503 where path.hasPrefix("/sessions"):
                throw MobileError.invalid(String(localized: "Your server’s agent is unavailable. You can still use a template or edit the widget."))
            case 409, 410, 412, 428: throw MobileError.conflict
            case 429: throw MobileError.throttled(max(1, Int(http.value(forHTTPHeaderField: "Retry-After") ?? "") ?? 60))
            case 300...399: throw MobileError.incompatible
            case 422 where path.contains("/home-widget") || path == "/templates":
                var reason = Data()
                for try await byte in bytes {
                    guard reason.count < 8192 else { break }
                    reason.append(byte)
                }
                if let refusal = try? Wire.decode(Refusal.self, from: reason), !refusal.error.isEmpty {
                    throw MobileError.invalid(String(refusal.error.prefix(600)))
                }
                throw MobileError.invalid(String(localized: "Check the widget definition and try again."))
            case 400, 422: throw MobileError.invalid(String(localized: "Check your request and try again."))
            default: throw MobileError.unavailable
            }
            guard response.expectedContentLength <= limit else { throw MobileError.incompatible }
            var data = Data()
            for try await byte in bytes {
                guard data.count < limit else { throw MobileError.incompatible }
                data.append(byte)
            }
            if http.statusCode == 204 { data = Data("{}".utf8) }
            do { return try Wire.decode(T.self, from: data) }
            catch { throw MobileError.incompatible }
        } catch let error as MobileError { throw error }
        catch is CancellationError { throw CancellationError() }
        catch let error as URLError {
            switch error.code {
            case .cannotFindHost, .cannotConnectToHost, .dnsLookupFailed, .notConnectedToInternet,
                 .dataNotAllowed, .internationalRoamingOff, .appTransportSecurityRequiresSecureConnection,
                 .serverCertificateUntrusted, .serverCertificateHasBadDate, .secureConnectionFailed:
                throw MobileError.offline
            default: throw MobileError.uncertain
            }
        }
        catch { throw MobileError.uncertain }
    }
}
