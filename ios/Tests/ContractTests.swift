import SwiftUI
import XCTest
@testable import Jigsmith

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
    private func attach(_ panel: HomePanel, size: CGSize, locale: String, type: DynamicTypeSize,
                        name: String, expectsControl: Bool? = nil) throws {
        let card = panel.padding(15)
            .frame(width: size.width, height: size.height)
            .background(Color.paper)
            .environment(\.locale, Locale(identifier: locale))
            .environment(\.timeZone, .gmt)
            .dynamicTypeSize(type)
        let renderer = ImageRenderer(content: card)
        renderer.scale = 2
        let image = try XCTUnwrap(renderer.uiImage)
        XCTAssertEqual(image.size, size)
        if let expectsControl {
            // Inspect the same frame twice. Disabling buttons changes the pixels
            // only when the chosen layout actually shows an interactive control.
            let disabled = ImageRenderer(content: card.disabled(true))
            disabled.scale = renderer.scale
            let inert = try XCTUnwrap(disabled.uiImage?.pngData())
            let active = try XCTUnwrap(image.pngData())
            XCTAssertEqual(active != inert, expectsControl, "\(name), \(locale)")
        }
        let attachment = XCTAttachment(image: image)
        attachment.name = name + " · " + locale
        attachment.lifetime = .keepAlways
        add(attachment)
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
                try attach(HomePanel(value: projection, size: size), size: size.previewSize, locale: locale,
                           type: type, name: "Denied refresh · " + size.rawValue)
            }
        }
        let bad = String(decoding: data, as: UTF8.self)
            .replacingOccurrences(of: #""last_success": 1797246000"#, with: #""last_success": -1"#)
        XCTAssertThrowsError(try Wire.decode(HomeProjection.self, from: Data(bad.utf8)))
    }

    @MainActor
    func testSaveTimeBesideAControlOnTheSmallestWidget() throws {
        let data = try fixture("water-projection")
        var document = try Wire.decode(HomeProjection.Document.self, from: data)
        for multiple in [false, true] {
            document.source = .init(lastSuccess: document.issuedAt - 3600, failed: true, multiple: multiple)
            let value = try HomeProjection(document)
            let size = CGSize(width: 146, height: 146)
            for locale in ["en_US", "es_ES"] {
                try attach(HomePanel(value: value, size: .small, simulate: { _ in }), size: size,
                           locale: locale, type: .xxxLarge, name: multiple ? "Save time · oldest" : "Save time · single",
                           expectsControl: true)
            }
        }
    }

    @MainActor
    func testCompactAndFullChecklistLayouts() throws {
        let data = try fixture("water-projection")
        let base = try Wire.decode(HomeProjection.Document.self, from: data)
        let tasks = ["Books", "Wallet", "Keys", "Charging cable", "Lunch", "Water", "Raincoat", "Snacks"]
        let rows = tasks.map { text in
            HomeListRow(id: text, text: text, checked: false,
                        control: .init(op: .setBoolean, label: "Set done", checked: false, preview: 1))
        }
        for (family, count) in [(HomeSize.small, 1), (.small, 8), (.large, 6), (.extraLarge, 6)] {
            let list = HomeItem(kind: .list, rows: Array(rows.prefix(count)))
            let layouts = Dictionary(uniqueKeysWithValues: HomeSize.allCases.map { ($0.rawValue, [list]) })
            let value = try HomeProjection(.init(title: "Packing list", empty: "All packed", status: .ready,
                headSeq: 1, accessGeneration: 1, dataGeneration: 1, stateUpdated: base.issuedAt,
                issuedAt: base.issuedAt, refreshAfter: base.refreshAfter, staleAfter: base.staleAfter,
                validUntil: base.validUntil, zone: base.zone, freshness: base.freshness, layouts: layouts))
            let size = family == .small ? CGSize(width: 146, height: 146) : family.previewSize
            try attach(HomePanel(value: value, size: family, simulate: { _ in }), size: size,
                       locale: "en_US", type: .xxxLarge, name: "Checklist · \(count) · " + family.rawValue,
                       expectsControl: count != 8)
        }
    }

    @MainActor
    func testDailyLayoutsAtLargeType() throws {
        let model = try Wire.decode(HomeProjection.self, from: fixture("midnight-projection"))
        for family in HomeSize.allCases {
            let size = family == .small ? CGSize(width: 146, height: 146) : family.previewSize
            try attach(HomePanel(value: model, size: family, simulate: { _ in }), size: size,
                       locale: "en_US", type: .xxxLarge, name: "Daily · " + family.rawValue, expectsControl: true)
        }
    }

    @MainActor
    func testMediumChartAfterARevision() throws {
        let raw = try fixture("midnight-projection")
        let base = try Wire.decode(HomeProjection.self, from: raw)
        let history = try XCTUnwrap(base.layouts["large"]?.first { $0.kind == .chart })
        let button = try XCTUnwrap(base.layouts["small"]?.last)
        let ring = HomeItem(kind: .progress, style: "ring", number: 6, total: 10)
        var layouts = base.layouts
        layouts["medium"] = [ring, history, button]
        let value = try HomeProjection(.init(title: base.title, empty: base.empty, status: .ready,
            headSeq: base.headSeq, accessGeneration: base.accessGeneration, dataGeneration: base.dataGeneration,
            stateUpdated: base.issuedAt, issuedAt: base.issuedAt, refreshAfter: base.refreshAfter,
            staleAfter: base.staleAfter, validUntil: base.validUntil, zone: base.zone, day: base.day,
            freshness: base.freshness, layouts: layouts))
        for type in [DynamicTypeSize.large, .xxxLarge] {
            try attach(HomePanel(value: value, size: .medium, simulate: { _ in }),
                       size: CGSize(width: 311, height: 146), locale: "en_US", type: type,
                       name: "Revised medium · \(type)", expectsControl: true)
        }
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
