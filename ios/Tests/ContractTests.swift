import SwiftUI
import XCTest
@testable import Exhibit

final class ContractTests: XCTestCase {
    private func fixture(_ name: String) throws -> Data {
        try Data(contentsOf: XCTUnwrap(Bundle(for: Self.self).url(forResource: name, withExtension: "json")))
    }

    @MainActor
    func testForegroundReviewSupersedesOlderDataAndApprovalRulesStayFixed() async throws {
        let projection = try Wire.decode(HomeProjection.self, from: fixture("water-projection"))
        func snapshot(_ generation: String) -> WidgetReview {
            WidgetReview(projection: projection, review: .init(artifactId: "same", compatible: true,
                sourceRevision: "source", homeWidgetRevision: generation, mode: "private",
                reviewToken: generation, access: .init(reads: [generation], writes: [])))
        }
        let live = LiveReview()
        try await live.refresh { snapshot("first") }
        let sheet = try XCTUnwrap(live.value)
        try await live.refresh {
            XCTAssertTrue(live.loading)
            try await live.refresh { snapshot("after browser edit") }
            return snapshot("previous")
        }
        XCTAssertEqual(sheet.review.access.reads, ["first"])
        XCTAssertEqual(live.value?.review.access.reads, ["after browser edit"])
        try await live.refresh {
            try await live.refresh { snapshot("current") }
            throw MobileError.offline
        }
        XCTAssertEqual(live.value?.review.reviewToken, "current")
        XCTAssertFalse(live.loading)
        do {
            try await live.refresh { throw MobileError.denied }
            XCTFail("A denial must invalidate the current preview")
        } catch MobileError.denied {}
        XCTAssertNil(live.value)
        try await live.refresh {
            live.clear()
            return snapshot("after sign-out")
        }
        XCTAssertNil(live.value)
        XCTAssertFalse(live.loading)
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

    @MainActor
    func testDeniedRefreshKeepsConfirmedValuesAndSaveTimeInEverySize() throws {
        let data = try fixture("scheduled-projection")
        let projection = try Wire.decode(HomeProjection.self, from: data)
        let source = try XCTUnwrap(projection.source)
        XCTAssertEqual(projection.issuedAt - source.lastSuccess, 3600)
        XCTAssertTrue(source.failed)
        XCTAssertFalse(source.multiple)
        for size in HomeSize.allCases {
            let item = try XCTUnwrap(projection.layouts[size.rawValue]?.first)
            XCTAssertEqual(item.number, 42)
            XCTAssertNil(item.control)
            for (locale, type) in [("en_US", DynamicTypeSize.large), ("es_ES", .xxxLarge)] {
                let card = HomePanel(value: projection, size: size).padding(15)
                    .frame(width: size.previewSize.width, height: size.previewSize.height)
                    .background(Color.paper)
                    .environment(\.locale, Locale(identifier: locale))
                    .environment(\.timeZone, .gmt)
                    .dynamicTypeSize(type)
                let renderer = ImageRenderer(content: card)
                renderer.scale = 2
                let image = try XCTUnwrap(renderer.uiImage)
                XCTAssertEqual(image.size, size.previewSize)
                let attachment = XCTAttachment(image: image)
                attachment.name = "Denied refresh · " + size.rawValue + " · " + locale
                attachment.lifetime = .keepAlways
                add(attachment)
            }
        }
        let bad = String(decoding: data, as: UTF8.self)
            .replacingOccurrences(of: #""last_success": 1797246000"#, with: #""last_success": -1"#)
        XCTAssertThrowsError(try Wire.decode(HomeProjection.self, from: Data(bad.utf8)))
    }

    func testMidnightAdvancesDateWithoutInventingTomorrowOrExtendingAccess() throws {
        let data = try fixture("midnight-projection")
        let value = try Wire.decode(HomeProjection.self, from: data)
        let now = Date(epoch: value.issuedAt)
        let boundary = Date(epoch: value.validUntil)
        XCTAssertEqual(value.day, "2025-09-06")
        XCTAssertEqual(boundary.timeIntervalSince(now), 3)
        let choice = WidgetCatalog.Choice(id: UUID().uuidString, title: value.title, generation: value.accessGeneration)
        var record = WidgetRecord()
        try record.accept(value, for: choice, now: now, zone: value.zone, locale: "es_CL")
        func plan(_ date: Date) -> WidgetSchedule {
            WidgetSchedule(record, binding: choice.id, now: date, zone: value.zone)
        }
        let schedule = plan(now)
        XCTAssertEqual(schedule.reload, boundary)
        XCTAssertEqual(schedule.entries.count, 3)
        guard case .newDay(let zone) = schedule.entries[1].display,
              case .unavailable = schedule.entries[2].display else { return XCTFail("Missing midnight fallback") }
        XCTAssertEqual(zone.identifier, value.zone)
        XCTAssertEqual(schedule.entries[1].date, boundary)
        XCTAssertEqual(schedule.entries[2].date.timeIntervalSince(boundary), 23 * 3600)
        XCTAssertNil(record.confirmed(at: boundary, zone: value.zone))
        let control = try XCTUnwrap(value.layouts["small"]?.last?.control)
        let claim = try XCTUnwrap(ActionClaim(control, on: value))
        XCTAssertThrowsError(try claim.change(in: value, now: boundary))
        guard case .newDay = plan(boundary.addingTimeInterval(60)).entries[0].display,
              case .unavailable = plan(boundary.addingTimeInterval(86400)).entries[0].display
        else { return XCTFail("Offline reload kept an old day") }

        for (key, bad) in [("day", "2025-09-07" as Any), ("valid_until", value.validUntil + 1 as Any)] {
            var raw = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
            raw[key] = bad
            XCTAssertThrowsError(try Wire.decode(HomeProjection.self, from: JSONSerialization.data(withJSONObject: raw)))
        }
    }

    func testStoppingScheduleCanClearWarningWithoutAStateWrite() throws {
        let data = try fixture("scheduled-projection")
        let denied = try Wire.decode(HomeProjection.self, from: data)
        let choice = WidgetCatalog.Choice(id: UUID().uuidString, title: denied.title, generation: denied.accessGeneration)
        let now = Date(epoch: denied.issuedAt)
        var record = WidgetRecord()
        try record.accept(denied, for: choice, now: now, zone: "UTC", locale: "en_US")

        var object = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        object["source"] = nil
        object["freshness"] = String(repeating: "e", count: 64)
        let stopped = try Wire.decode(HomeProjection.self, from: JSONSerialization.data(withJSONObject: object))
        XCTAssertTrue(record.shouldFetch(at: now, zone: "UTC", locale: "en_US", reason: .observed(stopped)))
        try record.accept(stopped, for: choice, now: now, zone: "UTC", locale: "en_US")
        XCTAssertNil(record.projection?.source)
        XCTAssertEqual(record.projection?.layouts, denied.layouts)
        XCTAssertFalse(record.shouldFetch(at: now, zone: "UTC", locale: "en_US", reason: .observed(stopped)))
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
