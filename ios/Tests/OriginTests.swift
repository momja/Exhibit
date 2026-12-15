import XCTest
@testable import Exhibit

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
        for destination in [ExhibitRoute.Destination.browser, .tool] {
            let route = ExhibitRoute.binding(id, destination)
            let url = try XCTUnwrap(route.url)
            XCTAssertEqual(ExhibitRoute(url: url), route)
            for invalid in [url.absoluteString + "?write=1", url.absoluteString + "#action",
                            url.absoluteString + "/", "com.momja.exhibit://u@\(destination.rawValue)/\(id)",
                            "https://\(destination.rawValue)/\(id)", "com.momja.exhibit://\(destination.rawValue)/../\(id)"] {
                XCTAssertNil(ExhibitRoute(url: try XCTUnwrap(URL(string: invalid))), invalid)
            }
        }
        XCTAssertNil(ExhibitRoute.binding("invalid", .tool).url)
        XCTAssertEqual(ExhibitRoute(url: try XCTUnwrap(ExhibitRoute.setup.url)), .setup)
        for link in ["com.momja.exhibit://widget/a?write=1", "com.momja.exhibit://widget/../id",
                     "com.momja.exhibit://server/new", "https://widget/id",
                     "com.momja.exhibit://widget/%2Fetc", "com.momja.exhibit://u@widget/id"] {
            XCTAssertNil(ExhibitRoute(url: try XCTUnwrap(URL(string: link))), link)
        }
    }
}
