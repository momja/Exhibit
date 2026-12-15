import XCTest
@testable import Exhibit

final class AuthorizationTests: XCTestCase {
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
        let callback = "com.momja.exhibit:/authorize?state=\(request.state)&iss=\(origin.address)&code=" + String(repeating: "a", count: 43)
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
