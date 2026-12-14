import XCTest
@testable import Exhibit

final class ContractTests: XCTestCase {
    private func fixture(_ name: String) throws -> Data {
        try Data(contentsOf: XCTUnwrap(Bundle(for: Self.self).url(forResource: name, withExtension: "json")))
    }

    func testGoProjection() throws {
        let projection = try Wire.decode(HomeProjection.self, from: fixture("water-projection"))
        let layout = try XCTUnwrap(projection.layouts["medium"])
        XCTAssertEqual(layout[0].number, 3)
        XCTAssertEqual(layout[0].total, 8)
        XCTAssertEqual(layout[1].unit, "glasses")
        XCTAssertEqual(layout[2].control?.label, "+1 glass")
        XCTAssertEqual(projection.dataGeneration, 22)
        XCTAssertEqual(try JSONDecoder().decode(HomeProjection.self, from: JSONEncoder().encode(projection)), projection)
    }

    func testIncompatibleProjectionIsNeverActionable() throws {
        XCTAssertThrowsError(try Wire.decode(HomeProjection.self, from: fixture("invalid-projection")))
        let valid = String(decoding: try fixture("water-projection"), as: UTF8.self)
        for (key, replacement) in [
            (#""schema": 1"#, #""schema": 9"#),
            (#""kind": "button""#, #""kind": "html""#),
            (#""total": 8"#, #""total": 0"#),
            (#""expires": 1709211600"#, #""expires": 0"#),
            (#""expires": 1709211600"#, #""expires": 1809211600"#),
            (#""small""#, #""huge""#)
        ] {
            let data = Data(valid.replacingOccurrences(of: key, with: replacement).utf8)
            XCTAssertThrowsError(try Wire.decode(HomeProjection.self, from: data))
        }
    }

    func testLeapDates() {
        XCTAssertNotNil(HomeDate.parse("2024-02-29", zone: "America/New_York"))
        XCTAssertNil(HomeDate.parse("2025-02-29", zone: "America/New_York"))
        XCTAssertNotNil(HomeDate.parse("2024-03-10T08:00:00Z", zone: "UTC"))
    }
}
