import XCTest
@testable import Jigsmith

final class AuthorizationTests: XCTestCase {
    @MainActor
    func testOnlyExplicitSelfHostingOpensAnEmptyAddressField() async throws {
        let website = try XCTUnwrap(Origin("https://EXAMPLE.org:8443/"))
        let session = LibrarySession(defaultWebsite: website)
        XCTAssertEqual(session.signIn, .standard)
        XCTAssertTrue(session.canSignIn)
        XCTAssertEqual(session.hostedWebsite, website)
        XCTAssertNil(session.customAddress)

        session.needsCode = true
        session.pairingCode = "first"
        session.message = "Try again"
        session.openAdvanced()
        XCTAssertEqual(session.signIn, .advanced)
        XCTAssertNil(session.customAddress)
        XCTAssertFalse(session.needsCode)
        XCTAssertTrue(session.pairingCode.isEmpty)
        XCTAssertNil(session.message)

        session.privateSignIn = true
        session.setSelfHosted(true)
        XCTAssertEqual(session.customAddress, "")
        await session.connect()
        XCTAssertNotNil(session.message)
        session.needsCode = true
        session.pairingCode = "second"
        session.updateServerAddress("https://another.example.org")
        XCTAssertEqual(session.customAddress, "https://another.example.org")
        XCTAssertFalse(session.needsCode)
        XCTAssertTrue(session.pairingCode.isEmpty)
        XCTAssertNil(session.message)
        session.needsCode = true
        session.pairingCode = "third"
        session.setSelfHosted(false)
        XCTAssertTrue(session.privateSignIn)
        XCTAssertNil(session.customAddress)
        XCTAssertFalse(session.needsCode)
        XCTAssertTrue(session.pairingCode.isEmpty)

        session.setSelfHosted(true)
        XCTAssertEqual(session.customAddress, "")
        session.closeAdvanced()
        session.updateServerAddress("https://late-edit.example.org")
        XCTAssertFalse(session.privateSignIn)
        XCTAssertEqual(session.signIn, .standard)
        XCTAssertNil(session.customAddress)
        XCTAssertEqual(session.hostedWebsite, website)
    }

    @MainActor
    func testUnsetWebsiteOffersSelfHostingOnlyUnderAdvanced() async {
        let session = LibrarySession()
        XCTAssertNil(session.customAddress)
        XCTAssertFalse(session.canSignIn)
        await session.connect()
        XCTAssertNil(session.message)
        session.openAdvanced()
        XCTAssertTrue(session.canSignIn)
        XCTAssertEqual(session.customAddress, "")
        session.updateServerAddress("https://example.org/path")
        await session.connect()
        XCTAssertNotNil(session.message)
        session.closeAdvanced()
        XCTAssertNil(session.message)
        XCTAssertNil(session.customAddress)
        XCTAssertFalse(session.canSignIn)
    }

    func testLegacyEnrollmentDecodesWithoutChangingItsWidgetIdentity() throws {
        let id = UUID()
        let address = "https://previous.example.org"
        let json = try JSONEncoder().encode(["generation": id.uuidString, "address": address, "device": "phone"])
        let legacy = try JSONDecoder().decode(Enrollment.self, from: json)
        XCTAssertNil(legacy.selfHosted)
        XCTAssertNil(legacy.customServer(defaultWebsite: Origin(address)))
        XCTAssertEqual(legacy.customServer(defaultWebsite: nil), address)
        for selfHosted in [false, true] {
            let new = Enrollment(generation: id, address: address, device: "phone", selfHosted: selfHosted)
            let data = try JSONEncoder().encode(new)
            XCTAssertEqual(try JSONDecoder().decode(Enrollment.self, from: data), new)
            XCTAssertEqual(legacy.placementID(for: "widget"), new.placementID(for: "widget"))
        }
    }

    @MainActor
    func testChangingTheBuildDefaultPreservesTheEnrolledServerEvenAfterExpiry() throws {
        let draftParent = AuthorDrafts.root.deletingLastPathComponent().standardizedFileURL
        guard draftParent == URL.temporaryDirectory.standardizedFileURL else {
            return XCTFail("Expiration tests require an isolated draft directory")
        }
        let directory = URL.temporaryDirectory.appending(component: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let vault = try DeviceVault(directory: directory)
        let original = try XCTUnwrap(Origin("https://previous.example.org"))
        for selfHosted in [false, true, nil] {
            let account = Enrollment(generation: UUID(), address: original.address, device: "phone", selfHosted: selfHosted)
            let client = DeviceClient(enrollment: account, audience: .app, vault: vault)
            for website in [Origin("https://new.example.org"), nil, original] {
                let session = LibrarySession(home: HomeManager(client), defaultWebsite: website)
                let custom = selfHosted ?? (website != original)
                XCTAssertEqual(session.client?.enrollment, account)
                XCTAssertEqual(session.accountServer, custom ? original.address : nil)
                let chat = ChatModel(ChatStart(), client: client, library: session)
                XCTAssertEqual(chat.serviceName, custom ? original.address : "Jigsmith")
                session.handleExpiration(MobileError.expired, from: client)
                XCTAssertNil(session.client)
                XCTAssertEqual(session.customAddress, custom ? original.address : nil)
                XCTAssertEqual(session.hostedWebsite, custom ? website : original)
                XCTAssertTrue(session.canSignIn)
                XCTAssertNotNil(session.message)
            }
        }
    }

    func testDiscoveryRequiresTheSelectedServerAndBothProtocolVersions() throws {
        let api = MobileAPI(origin: try XCTUnwrap(Origin("https://example.org:8484")))
        let valid: [String: Any] = [
            "issuer": api.origin.address, "resource": api.resource, "mode": "browser",
            "protocol": 1, "home_schema": 1, "writes": false
        ]
        func mode(_ fields: [String: Any]) throws -> MobileDiscovery.Mode {
            let data = try JSONSerialization.data(withJSONObject: fields)
            return try Wire.decode(MobileDiscovery.self, from: data).signInMode(for: api)
        }
        // A write freeze still allows pairing for read-only use.
        XCTAssertEqual(try mode(valid), .browser)
        for expected in [MobileDiscovery.Mode.pairing, .disabled] {
            var response = valid
            response["mode"] = expected.rawValue
            XCTAssertEqual(try mode(response), expected)
        }
        for (key, value) in [
            ("issuer", "https://elsewhere.org"), ("resource", api.resource + "/other"),
            ("protocol", 2), ("home_schema", 2), ("mode", "implicit")
        ] as [(String, Any)] {
            var response = valid
            response[key] = value
            XCTAssertThrowsError(try mode(response))
        }
        XCTAssertThrowsError(try mode(valid.filter { $0.key != "home_schema" }))
    }

    func testBindingAndCallback() throws {
        let origin = try XCTUnwrap(Origin("https://example.org:8484"))
        let request = AuthorizationRequest(api: MobileAPI(origin: origin), device: "iPhone")
        let url = try request.login
        XCTAssertEqual(url.host, "example.org")
        XCTAssertEqual(url.path, "/mobile/authorize")
        let items = try XCTUnwrap(URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems)
        XCTAssertTrue(items.contains(URLQueryItem(name: "code_challenge_method", value: "S256")))
        let callback = "com.momja.jigsmith:/authorize?state=\(request.state)&iss=\(origin.address)&code=" + String(repeating: "a", count: 43)
        let valid = try request.exchange(XCTUnwrap(URL(string: callback)))
        XCTAssertEqual(valid["resource"], origin.address + "/api/mobile/v1")
        XCTAssertEqual(valid["code_verifier"]?.count, 43)
        for invalid in [
            callback + "&state=other", callback + "#fragment", callback + "&next=https://other.com",
            callback.replacingOccurrences(of: origin.address, with: "https://other.com"),
            callback.replacingOccurrences(of: request.state, with: "wrong"),
            callback.replacingOccurrences(of: ":/authorize", with: "://somewhere/authorize")
        ] {
            let url = try XCTUnwrap(URL(string: invalid))
            XCTAssertThrowsError(try request.exchange(url))
        }
    }

    func testOldGenerationCannotWriteOrClearNewEnrollment() throws {
        let directory = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let vault = try DeviceVault(directory: directory)
        let current = Enrollment(generation: UUID(), address: "https://a.test", device: "same")
        let stale = Enrollment(generation: UUID(), address: "https://b.test", device: "same")
        let document = SharedDocument(enrollment: current)
        try JSONEncoder().encode(document).write(to: directory.appending(path: "account.json"))
        try vault.clear(stale)
        XCTAssertThrowsError(try vault.update(stale) { _ in XCTFail("Stale writer admitted") })
        XCTAssertEqual(try vault.current(), current)
        var future = document
        future.schema += 1
        try JSONEncoder().encode(future).write(to: directory.appending(path: "account.json"))
        XCTAssertThrowsError(try vault.update(current) { _ in XCTFail("Newer schema replaced") })
    }
}
