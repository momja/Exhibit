import XCTest
@testable import Exhibit

final class AuthorizationTests: XCTestCase {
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
