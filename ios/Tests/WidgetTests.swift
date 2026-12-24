import AppIntents
import SwiftUI
import WidgetKit
import XCTest
@testable import Jigsmith

private actor Remote: WidgetTransport {
    let current: HomeProjection
    let result: HomeProjection
    var problem: MobileError?
    var commands: [HomeCommand] = []
    var reads = 0
    var checks = [String]()
    var unknown = false
    private var beforeReply: (@Sendable () throws -> Void)?

    func duringFetch(_ body: @escaping @Sendable () throws -> Void) {
        beforeReply = body
    }

    init(_ current: HomeProjection, _ result: HomeProjection) {
        self.current = current
        self.result = result
    }

    func fail(_ error: MobileError, unknown: Bool = false) {
        problem = error
        self.unknown = unknown
    }

    func picker() async throws -> BindingList { BindingList(bindings: []) }

    func send(_ request: WidgetRequest, to binding: String, zone: String) async throws -> WidgetReply {
        switch request {
        case .projection:
            reads += 1
            try await Task.sleep(for: .milliseconds(15))
            try beforeReply?()
            if let problem { throw problem }
            return WidgetReply(projection: current)
        case .action(let command):
            commands.append(command)
            if let problem {
                self.problem = nil
                throw problem
            }
            return confirmed(command.operationId)
        case .check(let id):
            checks.append(id)
            if unknown {
                return WidgetReply(projection: current, receipt: .init(operationId: id, status: "unknown", committedGeneration: 0))
            }
            return confirmed(id)
        }
    }

    private func confirmed(_ id: String) -> WidgetReply {
        // The operation committed at revision 23. A different client has
        // subsequently committed 24, which must win on this device too.
        WidgetReply(projection: result, receipt: .init(operationId: id, status: "applied", committedGeneration: 23))
    }
}

private struct WidgetFixture: Sendable {
    let directory = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
    let enrollment = Enrollment(generation: UUID(), address: "https://unit.test", device: "fixture")
    let binding = HomeBinding(id: UUID().uuidString.lowercased(), title: "Private", accessGeneration: 4, active: true)
    let vault: DeviceVault
    let choice: WidgetCatalog.Choice
    let original: HomeProjection
    let latest: HomeProjection
    let service: WidgetService
    let remote: Remote
    let claim: ActionClaim
    var placement: String { enrollment.placementID(for: choice.id) }

    init() throws {
        vault = try DeviceVault(directory: directory)
        var doc = SharedDocument(enrollment: enrollment)
        try doc.catalog.replace([binding], at: .now)
        choice = try XCTUnwrap(doc.catalog.choices.first)
        try JSONEncoder().encode(doc).write(to: directory.appending(path: "account.json"))
        let now = Date.now.seconds
        func projection(_ generation: Int64, _ count: Double) throws -> HomeProjection {
            let control = HomeControl(op: .increment, label: "+1 glass", actionRef: String(repeating: "a", count: 54),
                                      expires: now + 3600)
            let items = [HomeItem(kind: .metric, unit: "glasses", number: count), HomeItem(kind: .button, control: control)]
            let layouts = Dictionary(uniqueKeysWithValues: HomeSize.allCases.map { ($0.rawValue, items) })
            return try HomeProjection(.init(title: "Private", empty: "No data", status: .ready,
                headSeq: 12, accessGeneration: 4, dataGeneration: generation, stateUpdated: now - 15,
                issuedAt: now, refreshAfter: now + 1800, staleAfter: now + 3600, validUntil: now + 86400,
                zone: "UTC", freshness: String(repeating: generation == 22 ? "a" : "b", count: 64), layouts: layouts))
        }
        original = try projection(22, 3)
        latest = try projection(24, 5)
        remote = Remote(original, latest)
        service = WidgetService(vault: vault, enrollment: enrollment, transport: remote, zone: "UTC", locale: "en_US")
        let control = try XCTUnwrap(original.layouts["small"]?.last?.control)
        claim = try XCTUnwrap(ActionClaim(control, on: original))
    }

    func cleanup() { try? FileManager.default.removeItem(at: directory) }
    func read() throws -> WidgetRecord { try vault.record(enrollment, choice) }
    func cache(_ value: HomeProjection) throws {
        try vault.change(enrollment, choice) { record in
            try record.accept(value, for: choice, now: .now, zone: "UTC", locale: "en_US")
        }
    }
}

@MainActor
final class WidgetTests: XCTestCase {
    func testConfirmedOnlyAfterReceivingAndSavingTheMatchingReceipt() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        try f.cache(f.original)
        let changes = try WidgetChange.choices(in: f.read(), matching: f.original.freshness, at: .now, zone: "UTC")
        XCTAssertEqual(changes.count, 4)
        let change = try XCTUnwrap(changes[.small]?.first)
        XCTAssertEqual(change.label, "+1 glass")
        XCTAssertEqual(change.claim, f.claim)
        let result = await f.service.perform(change.claim, on: f.placement)
        XCTAssertTrue(result)
        let saved = try f.read()
        XCTAssertEqual(saved.projection, f.latest)
        XCTAssertNil(saved.pending)
        XCTAssertTrue(WidgetChange.choices(in: saved, matching: f.original.freshness, at: .now, zone: "UTC").isEmpty)
    }

    func testAppControlsRequireCurrentApprovedChoices() throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        try f.cache(f.original)
        var record = try f.read()
        let version = f.original.freshness
        let stale = Date(epoch: f.original.staleAfter)
        XCTAssertTrue(WidgetChange.choices(in: record, matching: version, at: stale, zone: "UTC").isEmpty)
        XCTAssertTrue(WidgetChange.choices(in: record, matching: version, at: .now, zone: "Europe/Paris").isEmpty)
        record.pending = try f.claim.change(in: f.original, now: .now)
        XCTAssertTrue(WidgetChange.choices(in: record, matching: version, at: .now, zone: "UTC").isEmpty)
        record.pending = nil
        record.failed(.throttled, now: .now, wait: 60)
        XCTAssertTrue(WidgetChange.choices(in: record, matching: version, at: .now, zone: "UTC").isEmpty)
    }

    func testAppChoicesRespectSizeRowsAndInertPreviews() throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        let now = Date.now.seconds
        func row(_ name: String, _ checked: Bool, _ ref: String) -> HomeListRow {
            let control = HomeControl(op: .setBoolean, label: checked ? "Set done off" : "Set done on",
                                      checked: checked, actionRef: String(repeating: ref, count: 54), expires: now + 900)
            return HomeListRow(id: ref, text: name, checked: checked, control: control)
        }
        let first = row("Walk", false, "b")
        let second = row("Read", true, "c")
        let list = HomeItem(kind: .list, rows: [second, first])
        let inert = HomeItem(kind: .button, control: HomeControl(op: .increment, label: "+1", preview: 1))
        let stack = HomeItem(kind: .stack, children: [list, inert], axis: "vertical")
        let sizes: [String: [HomeItem]] = ["small": [.init(kind: .list, rows: [first])], "medium": [inert],
                                           "large": [stack], "extraLarge": [list, list]]
        let version = f.original.freshness
        let projection = try HomeProjection(.init(title: "List", empty: "Empty", status: .ready,
            headSeq: 5, accessGeneration: 4, dataGeneration: 12, stateUpdated: now, issuedAt: now,
            refreshAfter: now + 600, staleAfter: now + 1800, validUntil: now + 7200,
            zone: "UTC", freshness: version, layouts: sizes))
        try f.cache(projection)
        let record = try f.read()
        let choices = WidgetChange.choices(in: record, matching: version, at: .now, zone: "UTC")
        XCTAssertNil(choices[.medium])
        let walk = try XCTUnwrap(first.control?.actionRef)
        let read = try XCTUnwrap(second.control?.actionRef)
        XCTAssertEqual(choices[.small]?.map(\.id), [walk])
        XCTAssertEqual(choices[.large]?.map(\.id), [read, walk])
        XCTAssertEqual(choices[.large], choices[.extraLarge])
        let action = try XCTUnwrap(choices[.large]?.first)
        XCTAssertTrue(action.label.contains("Read"))
        XCTAssertEqual(action.claim.op, .setBoolean)
        XCTAssertTrue(WidgetChange.choices(in: record, matching: version, at: Date(epoch: now + 900), zone: "UTC").isEmpty)
    }

    func testRecoverySurvivesRestartAndUsesNewestValue() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        try f.cache(f.original)
        await f.remote.fail(.uncertain)
        let confirmed = await f.service.perform(f.claim, on: f.placement)
        XCTAssertFalse(confirmed)
        let record = try f.read()
        XCTAssertEqual(record.projection, f.original)
        XCTAssertEqual(record.status, .pending)
        let pending = try XCTUnwrap(record.pending)
        await f.service.perform(f.claim, on: f.placement)
        let other = try DeviceVault(directory: f.directory)
        let restarted = WidgetService(vault: other, enrollment: f.enrollment, transport: f.remote, zone: "UTC")
        await restarted.refresh(f.choice, reason: .manual)
        let commands = await f.remote.commands
        let checks = await f.remote.checks
        XCTAssertEqual(commands, [pending.command])
        XCTAssertEqual(checks, [pending.command.operationId])
        XCTAssertEqual(try f.read().projection, f.latest)
        XCTAssertNil(try f.read().pending)
        XCTAssertThrowsError(try f.cache(f.original))
        XCTAssertEqual(try f.read().projection, f.latest)
    }

    func testUnknownResultUsesSameCommandOnlyInWindow() async throws {
        for stale in [false, true] {
            let f = try WidgetFixture()
            defer { f.cleanup() }
            try f.cache(f.original)
            await f.remote.fail(.unavailable, unknown: true)
            await f.service.perform(f.claim, on: f.placement)
            let command = try XCTUnwrap(f.read().pending?.command)
            if stale {
                try f.vault.change(f.enrollment, f.choice) {
                    $0.pending = PendingChange(command: command, zone: "UTC", expires: Date.now.seconds - 1)
                }
            }
            await f.service.refresh(f.choice, reason: .manual)
            let commands = await f.remote.commands
            XCTAssertEqual(commands, stale ? [command] : [command, command])
            XCTAssertEqual(try f.read().status, stale ? .unknown : nil)
            XCTAssertNil(try f.read().pending)
        }
    }

    func testFailuresKeepOrDiscardAsAppropriate() async throws {
        for (error, status) in [(MobileError.offline, WidgetNotice.failed), (.throttled(120), .throttled),
                                (.paused, .paused), (.conflict, .outOfDate)] {
            let f = try WidgetFixture()
            defer { f.cleanup() }
            try f.cache(f.original)
            await f.remote.fail(error)
            await f.service.perform(f.claim, on: f.placement)
            let record = try f.read()
            XCTAssertEqual(record.status, status)
            XCTAssertNil(record.pending)
            XCTAssertEqual(record.projection, f.original)
            XCTAssertFalse(record.shouldFetch(at: .now, zone: "UTC", locale: "en_US", reason: .timeline))
            if status == .outOfDate {
                await f.service.refresh(f.choice, reason: .manual)
                XCTAssertNil(try f.read().status, "new controls may be used after a confirmed refresh")
            }
            if status == .throttled {
                XCTAssertFalse(record.shouldFetch(at: .now, zone: "UTC", locale: "en_US", reason: .manual))
            }
        }
        for error in [MobileError.missing, .review, .denied] {
            let f = try WidgetFixture()
            defer { f.cleanup() }
            try f.cache(f.original)
            await f.remote.fail(error)
            await f.service.refresh(f.choice, reason: .manual)
            XCTAssertThrowsError(try f.read())
            XCTAssertThrowsError(try f.cache(f.latest))
            XCTAssertTrue(try f.service.catalog.choices.isEmpty)
        }
    }

    func testSlowReplyCannotOverwriteNewerStateOrAnotherEnrollment() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        await f.remote.duringFetch { try f.cache(f.latest) }
        await f.service.refresh(f.choice)
        XCTAssertEqual(try f.read().projection, f.latest)

        let next = Enrollment(generation: UUID(), address: "https://other.test", device: f.enrollment.device)
        let file = f.directory.appending(path: "account.json")
        let clean = try JSONEncoder().encode(SharedDocument(enrollment: next))
        await f.remote.duringFetch { try clean.write(to: file, options: .atomic) }
        await f.service.refresh(f.choice, reason: .manual)
        XCTAssertEqual(try f.vault.current(), next)
        XCTAssertEqual(try Data(contentsOf: file), clean)
        XCTAssertThrowsError(try f.read())
    }

    func testParallelProvidersShareFetch() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        let other = WidgetService(vault: try DeviceVault(directory: f.directory), enrollment: f.enrollment,
                                  transport: f.remote, zone: "UTC", locale: "en_US")
        async let first = f.service.refresh(f.choice)
        async let second = other.refresh(f.choice)
        let reloads = await [first, second]
        XCTAssertEqual(reloads.filter { $0 }.count, 1)
        let reads = await f.remote.reads
        XCTAssertEqual(reads, 1)
        XCTAssertTrue(try f.read().shouldFetch(at: .now, zone: "UTC", locale: "ar", reason: .timeline))
        XCTAssertTrue(try f.read().shouldFetch(at: .now, zone: "Asia/Tokyo", locale: "en_US", reason: .timeline))
        XCTAssertEqual(try f.read().projection, f.original)
    }

    func testReviewDetectsBrowserEditsWithoutReplayingOrRefetching() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        try f.cache(f.original)
        let remote = Remote(f.latest, f.latest)
        let service = WidgetService(vault: f.vault, enrollment: f.enrollment, transport: remote,
                                    zone: "UTC", locale: "en_US")
        await service.refresh(f.choice, reason: .foreground)
        await service.refresh(f.choice, reason: .observed(f.original))
        let priorReads = await remote.reads
        XCTAssertEqual(priorReads, 0)
        let changed = await service.refresh(f.choice, reason: .observed(f.latest))
        XCTAssertTrue(changed)
        XCTAssertEqual(try f.read().projection, f.latest)
        await service.refresh(f.choice, reason: .observed(f.latest))
        await service.refresh(f.choice, reason: .observed(f.original))
        await service.refresh(f.choice, reason: .foreground)
        let reads = await remote.reads
        XCTAssertEqual(reads, 1)
        let commands = await remote.commands
        XCTAssertTrue(commands.isEmpty)

        let uncertain = try WidgetFixture()
        defer { uncertain.cleanup() }
        try uncertain.cache(uncertain.original)
        await uncertain.remote.fail(.uncertain)
        await uncertain.service.perform(uncertain.claim, on: uncertain.placement)
        let pending = try XCTUnwrap(uncertain.read().pending)
        let afterRetry = Date.now.addingTimeInterval(300)
        XCTAssertFalse(try uncertain.read().shouldFetch(at: afterRetry, zone: "UTC", locale: "en_US",
                                                       reason: .observed(uncertain.latest)))
        XCTAssertEqual(try uncertain.read().pending, pending)
    }

    func testSiblingReloadsRespectTheRemoteSchedule() throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        try f.cache(f.original)
        var record = try f.read()
        let later = record.fetched.addingTimeInterval(120)
        XCTAssertFalse(record.shouldFetch(at: later, zone: "UTC", locale: "en_US", reason: .timeline))
        XCTAssertTrue(record.shouldFetch(at: later, zone: "UTC", locale: "en_US", reason: .foreground))
        XCTAssertTrue(record.shouldFetch(at: record.fetched, zone: "UTC", locale: "en_US", reason: .manual))
        let due = Date(epoch: f.original.refreshAfter)
        XCTAssertTrue(record.shouldFetch(at: due, zone: "UTC", locale: "en_US", reason: .timeline))
        record.failed(.offline, now: record.fetched)
        XCTAssertTrue(record.shouldFetch(at: later, zone: "UTC", locale: "en_US", reason: .timeline))
    }

    func testZoneChangeRejectsDisplayedActionBeforeNetwork() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        try f.cache(f.original)
        let moved = WidgetService(vault: f.vault, enrollment: f.enrollment, transport: f.remote,
                                  zone: "Pacific/Auckland", locale: "en_US")
        await moved.perform(f.claim, on: f.placement)
        let requests = await f.remote.commands
        XCTAssertTrue(requests.isEmpty)
        let record = try f.read()
        XCTAssertEqual(record.status, .outOfDate)
        XCTAssertNil(record.pending)
        XCTAssertNil(record.confirmed(at: .now, zone: moved.zone))
    }

    func testTimeAndPrivacyFailClosed() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        try f.cache(f.original)
        let record = try f.read()
        let now = Date(epoch: f.original.issuedAt)
        let plan = WidgetSchedule(record, binding: f.choice.id, now: now, zone: "UTC")
        XCTAssertEqual(plan.reload, now.addingTimeInterval(1800))
        XCTAssertEqual(plan.entries.map(\.date), [now, now.addingTimeInterval(3600), now.addingTimeInterval(86400)])
        guard case .value(_, _, true) = plan.entries[1].display,
              case .unavailable = plan.entries[2].display else { return XCTFail("Missing fallback") }
        XCTAssertNil(record.confirmed(at: now.addingTimeInterval(86400), zone: "UTC"))
        XCTAssertNil(record.confirmed(at: now, zone: "Europe/London"))
        XCTAssertThrowsError(try f.claim.change(in: f.original, now: now.addingTimeInterval(3600)))
        XCTAssertNil(ActionClaim.decode(f.claim.encoded, as: .append))
        XCTAssertNotNil(ActionClaim.decode(f.claim.encoded, as: .increment))
        try f.vault.update(f.enrollment) { $0.catalog.hideDetails = true }
        let selected = ApprovedQuery.entries(try f.service.catalog, in: f.enrollment).items
        XCTAssertFalse(try XCTUnwrap(selected.first).name.contains(f.choice.title))
        await f.service.perform(f.claim, on: f.placement)
        let commands = await f.remote.commands
        XCTAssertTrue(commands.isEmpty)
    }

    func testIdenticalServerBindingCannotCrossAccountsOrOrigins() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        try f.cache(f.original)
        let catalog = try f.service.catalog
        let current = ApprovedQuery.entries(catalog, in: f.enrollment).items
        XCTAssertEqual(current.first?.id, f.placement)
        XCTAssertNotEqual(f.choice.id, f.placement)
        let others = [
            Enrollment(generation: UUID(), address: f.enrollment.address, device: f.enrollment.device),
            Enrollment(generation: f.enrollment.generation, address: "https://other.test", device: f.enrollment.device)
        ]
        for other in others {
            let id = try XCTUnwrap(ApprovedQuery.entries(catalog, in: other).items.first?.id)
            XCTAssertNil(catalog.choice(forPlacement: id, in: f.enrollment))
            await f.service.perform(f.claim, on: id)
        }
        let sent = await f.remote.commands
        XCTAssertTrue(sent.isEmpty)
        XCTAssertEqual(try f.read().projection, f.original)
    }

    func testPickerNamesStayOutOfSavedSelectionsAndPrivateSearch() throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        var catalog = try f.service.catalog
        let results = ApprovedQuery.entries(catalog, in: f.enrollment, matching: "priv")
        let label = try XCTUnwrap(results.sections.first?.description)
        XCTAssertEqual(String(localized: label.title), f.choice.title)
        let widget = try XCTUnwrap(results.items.first)
        XCTAssertEqual(widget.id, f.placement)
        XCTAssertEqual(widget.code, f.placement.prefix(8).uppercased())
        XCTAssertEqual(String(localized: widget.displayRepresentation.title), widget.code)
        let item = try XCTUnwrap(results.sections.first?.items.first)
        XCTAssertEqual(item.description, widget.displayRepresentation)

        catalog.hideDetails = true
        XCTAssertTrue(ApprovedQuery.entries(catalog, in: f.enrollment, matching: "priv").items.isEmpty)
        let hidden = ApprovedQuery.entries(catalog, in: f.enrollment, matching: widget.code.lowercased())
        XCTAssertNil(hidden.sections.first?.description)
        XCTAssertEqual(hidden.items.first?.id, f.placement)
        XCTAssertEqual(hidden.items.first?.name, widget.name)
    }

    func testCatalogNeverReassignsOldPlacements() throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        let old = f.choice
        let first = HomeBinding(id: old.id, title: old.title, accessGeneration: 5, active: true)
        let second = HomeBinding(id: UUID().uuidString, title: old.title, accessGeneration: 1, active: true)
        let paused = HomeBinding(id: UUID().uuidString, title: "Not approved", accessGeneration: 2, active: false)
        try f.cache(f.original)
        try f.vault.update(f.enrollment) { try $0.catalog.replace([first, second, paused], at: .now) }
        XCTAssertThrowsError(try f.cache(f.latest))
        let names = ApprovedQuery.entries(try f.service.catalog, in: f.enrollment).items
        XCTAssertEqual(Set(names.map(\.name)).count, 2)
        XCTAssertEqual(names.map(\.id), [first.id, second.id].map(f.enrollment.placementID))
        try f.service.remove(old)
        XCTAssertEqual(try f.service.catalog.choices.count, 2)
        let current = try XCTUnwrap(f.service.catalog.choice(first.id))
        XCTAssertNil(try f.vault.record(f.enrollment, current).projection)
    }

    func testCatalogSyncCannotRestoreAChoiceRemovedDuringFetch() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        do {
            _ = try await f.service.synchronize {
                try f.service.remove(f.choice)
                return BindingList(bindings: [f.binding])
            }
            XCTFail("Stale catalog replaced a removal")
        } catch MobileError.conflict {
            XCTAssertTrue(try f.service.catalog.choices.isEmpty)
        }
    }

    func testOldDocumentUpgradesAtomicallyAndRejectsFutureData() async throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        let file = f.directory.appending(path: "account.json")
        let raw = try JSONSerialization.jsonObject(with: JSONEncoder().encode(f.enrollment))
        let original = try JSONSerialization.data(withJSONObject: ["schema": 1, "enrollment": raw])
        try original.write(to: file, options: .atomic)
        try Data("{".utf8).write(to: file.appendingPathExtension("partial"))
        XCTAssertEqual(try f.vault.current(), f.enrollment)
        XCTAssertEqual(try Data(contentsOf: file), original)
        _ = try await f.service.synchronize { BindingList(bindings: [f.binding]) }
        XCTAssertEqual(try f.service.catalog.choices, [f.choice])
        try f.vault.update(f.enrollment) { $0.catalog.hideDetails = true }
        XCTAssertTrue(try f.service.catalog.hideDetails)
        let future = try JSONSerialization.data(withJSONObject: ["schema": 3, "enrollment": raw])
        try future.write(to: file, options: .atomic)
        XCTAssertThrowsError(try f.vault.update(f.enrollment) { _ in XCTFail("Future data replaced") })
        XCTAssertEqual(try Data(contentsOf: file), future)
    }

    func testRendererAllFamiliesAndChartBounds() throws {
        let f = try WidgetFixture()
        defer { f.cleanup() }
        for size in HomeSize.allCases {
            let card = HomePanel(value: f.original, size: size).padding(15)
                .frame(width: size.previewSize.width, height: size.previewSize.height)
                .environment(\.layoutDirection, .rightToLeft).dynamicTypeSize(.xxxLarge)
            let image = try XCTUnwrap(ImageRenderer(content: card).uiImage)
            XCTAssertEqual(image.size, size.previewSize)
        }
        for points: [Double] in [[0], [0, 0, 0], [-2, 4, 3], [1e12, -1e12]] {
            for line in [true, false] {
                let rect = CGRect(x: 0, y: 0, width: 80, height: 50)
                let path = HistoryShape(points: points, line: line).path(in: rect)
                XCTAssertFalse(path.isEmpty)
                XCTAssertTrue(rect.insetBy(dx: -1, dy: -1).contains(path.boundingRect))
            }
        }
    }
}
