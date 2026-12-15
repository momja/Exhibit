import Foundation

struct HomeBinding: Decodable, Sendable, Identifiable, Equatable {
    let id: String
    let title: String
    let accessGeneration: Int64
    let active: Bool
    var artifactId: String?
    var mode: String?
}

struct BindingList: Decodable, Sendable {
    let bindings: [HomeBinding]
}

/// No artifact IDs, account details or unapproved titles cross into the picker.
struct WidgetCatalog: Codable, Sendable {
    struct Choice: Identifiable, Codable, Equatable, Sendable {
        let id: String
        let title: String
        let generation: Int64

        var shortID: String { id.prefix(6).uppercased() }
    }

    private(set) var choices = [Choice]()
    private(set) var version = UUID()
    private(set) var fetched: Date = .distantPast
    var hideDetails = false
    #if DEBUG && targetEnvironment(simulator)
    // Simulator's TZ launch environment applies to the app but isn't
    // inherited by WidgetKit's system host. Keep the test clock consistent.
    var simulatorZone: String?
    #endif

    func choice(_ id: String) -> Choice? { choices.first { $0.id == id } }

    func choice(forPlacement id: String, in enrollment: Enrollment) -> Choice? {
        choices.first { enrollment.placementID(for: $0.id) == id }
    }

    mutating func replace(_ bindings: [HomeBinding], at date: Date) throws {
        guard bindings.count <= 64, Set(bindings.map(\.id)).count == bindings.count,
              bindings.allSatisfy({ UUID(uuidString: $0.id) != nil && $0.accessGeneration > 0 &&
                  (1...56).contains($0.title.count) && $0.artifactId.map(Origin.isIdentifier) != false })
        else { throw MobileError.incompatible }
        let next = bindings.filter(\.active).map { Choice(id: $0.id, title: $0.title, generation: $0.accessGeneration) }
        guard next.allSatisfy({ (choice($0.id)?.generation ?? 0) <= $0.generation })
        else { throw MobileError.conflict }
        choices = next
        version = UUID()
        fetched = date
    }

    mutating func remove(_ choice: Choice) {
        guard self.choice(choice.id)?.generation == choice.generation else { return }
        choices.removeAll { $0.id == choice.id }
        version = UUID()
        fetched = .distantPast
    }
}

struct HomeCommand: Codable, Equatable, Sendable {
    let operationId: String
    let actionRef: String
    let headSeq: Int
    let accessGeneration: Int64
}

struct PendingChange: Codable, Equatable, Sendable {
    let command: HomeCommand
    let zone: String
    let expires: Int64
    var retried = false
}

enum WidgetNotice: String, Codable, Sendable {
    case pending, failed, unknown, outOfDate, throttled, paused, offline, update, locked

    var text: LocalizedStringResource {
        switch self {
        case .pending: "Checking save…"
        case .failed: "Couldn’t save"
        case .unknown: "Save unconfirmed"
        case .outOfDate: "Changed · Refresh"
        case .throttled: "Try again later"
        case .paused: "Writes paused"
        case .offline: "Offline"
        case .update: "Update Exhibit"
        case .locked: "Unlock to refresh"
        }
    }
}

enum RefreshReason: Sendable {
    case timeline, foreground, manual
    case observed(HomeProjection)
}

/// One bounded receipt per binding. A second gesture can never replace an
/// uncertain operation or create a new ID for recovery.
struct WidgetRecord: Codable, Sendable {
    var schema = 1
    private(set) var projection: HomeProjection?
    private(set) var locale = ""
    private(set) var fetched: Date = .distantPast
    private(set) var failures = 0
    private(set) var nextAttempt: Date = .distantPast
    private(set) var retryAfter: Date = .distantPast
    var pending: PendingChange?
    var notice: WidgetNotice?
    var status: WidgetNotice? { pending == nil ? notice : .pending }

    func confirmed(at now: Date, zone: String) -> HomeProjection? {
        guard let value = projection, value.zone == zone,
              value.issuedAt <= now.seconds + 300, now.seconds < value.validUntil,
              now.timeIntervalSince(fetched) < 86400 else { return nil }
        return value
    }

    func shouldFetch(at now: Date, zone: String, locale: String, reason: RefreshReason) -> Bool {
        guard now >= retryAfter else { return false }
        if case .manual = reason { return true }
        if now < nextAttempt { return false }
        // An actual review can reveal a browser change within the foreground
        // reuse window. It must never submit an outstanding operation.
        if case .observed(let latest) = reason {
            guard pending == nil, latest.zone == zone else { return false }
            guard let value = confirmed(at: now, zone: zone) else { return true }
            return latest.headSeq >= value.headSeq && latest.dataGeneration >= value.dataGeneration &&
                latest.issuedAt >= value.issuedAt && latest.freshness != value.freshness
        }
        guard pending == nil, failures == 0, self.locale == locale,
              let value = confirmed(at: now, zone: zone) else { return true }
        // WidgetKit reloads the entire kind after an interaction. A sibling
        // placement with fresh data should not spend a network request.
        if case .foreground = reason { return now.timeIntervalSince(fetched) >= 30 }
        return now.seconds >= value.refreshAfter
    }

    mutating func accept(_ new: HomeProjection, for choice: WidgetCatalog.Choice,
                         now: Date, zone: String, locale: String) throws {
        guard new.accessGeneration == choice.generation, new.zone == zone,
              new.issuedAt <= now.seconds + 300, new.validUntil > now.seconds else { throw MobileError.conflict }
        if let old = projection {
            guard new.accessGeneration == old.accessGeneration, new.headSeq >= old.headSeq,
                  new.dataGeneration >= old.dataGeneration,
                  new.headSeq > old.headSeq || new.dataGeneration > old.dataGeneration || new.issuedAt >= old.issuedAt
            else { throw MobileError.conflict }
        }
        self.locale = locale
        projection = new
        fetched = now
        failures = 0
        nextAttempt = .distantPast
        retryAfter = .distantPast
        switch notice {
        case .offline, .locked, .update, .paused, .throttled, .outOfDate: notice = nil
        default: break // A fetch alone cannot confirm a lost action.
        }
        if new.status == .paused { notice = .paused }
    }

    mutating func failed(_ reason: WidgetNotice, now: Date, wait: Int = 0) {
        failures = min(7, failures + 1)
        if wait > 0 { retryAfter = now.addingTimeInterval(TimeInterval(wait)) }
        let delay = min(1800, (pending == nil ? 60 : 10) << (failures - 1))
        nextAttempt = max(now.addingTimeInterval(TimeInterval(delay)), retryAfter)
        if pending == nil && (reason != .offline || notice == nil) { notice = reason }
    }
}

extension Date {
    var seconds: Int64 { Int64(timeIntervalSince1970) }
    init(epoch: Int64) { self.init(timeIntervalSince1970: TimeInterval(epoch)) }
}
