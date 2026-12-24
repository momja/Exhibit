import AuthenticationServices
import CryptoKit

struct AuthorizationRequest: Sendable {
    static let callback = "com.momja.jigsmith:/authorize"
    let api: MobileAPI
    let device: String
    let state = Self.secret()
    private let verifier = Self.secret()

    private static func base64URL(_ data: Data) -> String {
        data.base64EncodedString().replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_").replacingOccurrences(of: "=", with: "")
    }

    private static func secret() -> String {
        SymmetricKey(size: .bits256).withUnsafeBytes { base64URL(Data($0)) }
    }

    var login: URL {
        get throws {
            var fields = api.exchangeFields
            fields["redirect_uri"] = Self.callback
            fields["response_type"] = "code"
            fields["device"] = device
            fields["state"] = state
            fields["code_challenge_method"] = "S256"
            fields["code_challenge"] = Self.base64URL(Data(SHA256.hash(data: Data(verifier.utf8))))
            var parts = URLComponents(url: api.origin.url, resolvingAgainstBaseURL: false)
            parts?.path = "/mobile/authorize"
            parts?.queryItems = fields.map(URLQueryItem.init)
            guard let url = parts?.url else { throw MobileError.badCallback }
            return url
        }
    }

    func exchange(_ callback: URL) throws -> [String: String] {
        guard let parts = URLComponents(url: callback, resolvingAgainstBaseURL: false),
              callback.absoluteString.hasPrefix(Self.callback + "?"),
              parts.fragment == nil, let items = parts.queryItems, items.count == 3,
              items.contains(URLQueryItem(name: "state", value: state)),
              items.contains(URLQueryItem(name: "iss", value: api.origin.address))
        else { throw MobileError.badCallback }
        if items.contains(URLQueryItem(name: "error", value: "access_denied")) { throw MobileError.cancelled }
        guard let code = items.first(where: { $0.name == "code" })?.value,
              code.count == 43, Origin.isIdentifier(code) else { throw MobileError.badCallback }
        var fields = api.exchangeFields
        fields["grant_type"] = "authorization_code"
        fields["redirect_uri"] = Self.callback
        fields["code"] = code
        fields["code_verifier"] = verifier
        return fields
    }
}

/// Fail before opening a browser or exchanging a pairing code if this server
/// cannot provide both the library and the widget format the app understands.
struct MobileDiscovery: Decodable {
    enum Mode: String, Decodable { case browser, pairing, disabled }

    private let issuer: String
    private let resource: String
    private let mode: Mode
    private let `protocol`: Int
    private let homeSchema: Int

    func signInMode(for api: MobileAPI) throws -> Mode {
        guard issuer == api.origin.address, resource == api.resource, self.protocol == 1, homeSchema == 1
        else { throw MobileError.incompatible }
        return mode
    }
}

@MainActor
final class Authentication: NSObject, ASWebAuthenticationPresentationContextProviding {
    private var session: ASWebAuthenticationSession?
    private var anchor: UIWindow?

    func presentationAnchor(for session: ASWebAuthenticationSession) -> ASPresentationAnchor {
        anchor ?? ASPresentationAnchor()
    }

    private func authenticate(_ url: URL, privately: Bool) async throws -> URL {
        guard let window = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene })
            .first(where: { $0.activationState == .foregroundActive })?.keyWindow else { throw MobileError.unavailable }
        anchor = window
        defer { session = nil; anchor = nil }
        return try await withCheckedThrowingContinuation { continuation in
            let completion: ASWebAuthenticationSession.CompletionHandler = { url, error in
                if let url { continuation.resume(returning: url) }
                else { continuation.resume(throwing: MobileError.cancelled) }
            }
            let auth: ASWebAuthenticationSession
            if #available(iOS 17.4, *) {
                auth = ASWebAuthenticationSession(url: url, callback: .customScheme("com.momja.jigsmith"),
                                                  completionHandler: completion)
            } else {
                auth = ASWebAuthenticationSession(url: url, callbackURLScheme: "com.momja.jigsmith",
                                                  completionHandler: completion)
            }
            auth.prefersEphemeralWebBrowserSession = privately
            auth.presentationContextProvider = self
            session = auth
            if !auth.start() { continuation.resume(throwing: MobileError.unavailable) }
        }
    }

    func signIn(to origin: Origin, pairingCode: String, privately: Bool) async throws -> MobileGrant? {
        let api = MobileAPI(origin: origin)
        let discovery: MobileDiscovery
        do { discovery = try await api.request("/capabilities", limit: 4096) }
        catch MobileError.missing { throw MobileError.incompatible }
        let device = UIDevice.current.userInterfaceIdiom == .pad ? "iPad" : "iPhone"
        var fields = api.exchangeFields
        switch try discovery.signInMode(for: api) {
        case .browser:
            let request = AuthorizationRequest(api: api, device: device)
            let response = try await authenticate(request.login, privately: privately)
            fields = try request.exchange(response)
        case .pairing:
            guard !pairingCode.isEmpty else { return nil }
            fields["grant_type"] = "pairing_code"
            fields["device"] = device
            fields["code"] = pairingCode.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        case .disabled: throw MobileError.denied
        }
        do { return try await api.request("/token", method: "POST", body: Wire.encode(fields), limit: 8192) }
        catch MobileError.expired { throw MobileError.invalid(String(localized: "The code is invalid or expired. Start again.")) }
    }
}
