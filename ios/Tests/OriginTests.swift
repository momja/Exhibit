import XCTest
@testable import Jigsmith

final class OriginTests: XCTestCase {
    func testCanonicalOrigin() {
        XCTAssertEqual(Origin(" HTTPS://EXAMPLE.org:443/ ")?.address, "https://example.org")
        XCTAssertEqual(Origin("https://localhost:8123")?.artifact("ab-2")?.absoluteString,
                       "https://localhost:8123/artifacts/ab-2")
        for invalid in ["http://example.org", "https://host:0", "https://host:65536",
                        "https://user@host", "https://host/path", "https://host/#",
                        "https://host?query", "https://host/%2F", "https://host:"] {
            XCTAssertNil(Origin(invalid), invalid)
        }
    }

    func testOpaqueNavigationOnly() throws {
        let id = UUID().uuidString.lowercased()
        for destination in [JigsmithRoute.Destination.browser, .tool] {
            let route = JigsmithRoute.binding(id, destination)
            let url = try XCTUnwrap(route.url)
            XCTAssertEqual(JigsmithRoute(url: url), route)
            for invalid in [url.absoluteString + "?write=1", url.absoluteString + "#action",
                            url.absoluteString + "/", "com.momja.jigsmith://u@\(destination.rawValue)/\(id)",
                            "https://\(destination.rawValue)/\(id)", "com.momja.jigsmith://\(destination.rawValue)/../\(id)"] {
                XCTAssertNil(JigsmithRoute(url: try XCTUnwrap(URL(string: invalid))), invalid)
            }
        }
        XCTAssertNil(JigsmithRoute.binding("invalid", .tool).url)
        XCTAssertEqual(JigsmithRoute(url: try XCTUnwrap(JigsmithRoute.setup.url)), .setup)
        for link in ["com.momja.jigsmith://widget/a?write=1", "com.momja.jigsmith://widget/../id",
                     "com.momja.jigsmith://server/new", "https://widget/id",
                     "com.momja.jigsmith://widget/%2Fetc", "com.momja.jigsmith://u@widget/id"] {
            XCTAssertNil(JigsmithRoute(url: try XCTUnwrap(URL(string: link))), link)
        }
    }
}
