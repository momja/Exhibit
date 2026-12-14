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
        let route = ExhibitRoute.binding("123-safe")
        XCTAssertEqual(ExhibitRoute(url: try XCTUnwrap(route.url)), route)
        for link in ["com.momja.exhibit://widget/a?write=1", "com.momja.exhibit://widget/../id",
                     "com.momja.exhibit://server/new", "https://widget/id",
                     "com.momja.exhibit://widget/%2Fetc", "com.momja.exhibit://u@widget/id"] {
            XCTAssertNil(ExhibitRoute(url: try XCTUnwrap(URL(string: link))), link)
        }
    }
}
