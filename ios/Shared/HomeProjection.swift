import Foundation

enum HomeSize: String, Codable, Sendable, CaseIterable {
    case small, medium, large, extraLarge
}

enum HomeOperation: String, Codable, Sendable {
    case increment, setBoolean, append
}

struct HomeControl: Codable, Sendable, Equatable {
    let op: HomeOperation
    let label: String
    var checked: Bool?
    var preview: Int?
    var actionRef: String?
    var expires: Int64?

    func validate(in document: HomeProjection.Document) throws {
        guard !label.isEmpty, label.count <= 160, (op == .setBoolean) == (checked != nil),
              (actionRef == nil) == (expires == nil) else { throw MobileError.incompatible }
        if let preview, !(1...512).contains(preview) || actionRef != nil { throw MobileError.incompatible }
        if let actionRef, let expires {
            guard actionRef.utf8.count == 54, actionRef.utf8.allSatisfy(Self.validByte),
                  expires > document.issuedAt, expires <= min(document.validUntil, document.issuedAt + 3600)
            else { throw MobileError.incompatible }
        }
    }

    private static func validByte(_ byte: UInt8) -> Bool {
        switch byte {
        case 45, 48...57, 65...90, 95, 97...122: true
        default: false
        }
    }
}

struct HomeListRow: Codable, Sendable, Equatable, Identifiable {
    let id: String
    let text: String
    var checked: Bool?
    var control: HomeControl?
}

/// The device receives an expanded, acyclic tree. It has no evaluator,
/// selectors or storage coordinates. A control without a reference is inert.
struct HomeItem: Codable, Sendable, Equatable {
    enum Kind: String, Codable, Sendable {
        case text, metric, symbol, date, countdown, progress, chart, list, stack, space, button, toggle
    }

    let kind: Kind
    var text: String?
    var unit: String?
    var style: String?
    var emphasis: String?
    var description: String?
    var symbol: String?
    var number: Double?
    var total: Double?
    var digits: Int?
    var points: [Double]?
    var rows: [HomeListRow]?
    var control: HomeControl?
    var children: [HomeItem]?
    var axis: String?
    var spacing: Int?

    /// Use the same full measurement in VoiceOver and the library.
    var metricLabel: String? {
        guard let number else { return nil }
        let precision = FloatingPointFormatStyle<Double>.Configuration.Precision.fractionLength(digits ?? 0)
        if unit == "%", total == nil { return (number / 100).formatted(.percent.precision(precision)) }
        let amount = number.formatted(.number.precision(precision))
        let measured = total.map { String(localized: "\(amount) of \($0.formatted())") } ?? amount
        return [measured, unit].compactMap { $0 }.joined(separator: unit == "%" ? "" : " ")
    }

    func validate(_ document: HomeProjection.Document, depth: Int, budget: inout Int) throws {
        budget -= 1
        guard budget >= 0, depth <= 6, (text?.count ?? 0) <= 256,
              (description?.count ?? 0) <= 120, (unit?.count ?? 0) <= 20,
              (0...4).contains(digits ?? 0), (0...16).contains(spacing ?? 0),
              (kind == .stack) == (children != nil), (kind == .list) == (rows != nil),
              (kind == .chart) == (points != nil),
              (kind == .button || kind == .toggle) == (control != nil),
              [nil, "normal", "strong", "secondary"].contains(emphasis)
        else { throw MobileError.incompatible }

        switch kind {
        case .metric, .progress:
            guard let number, abs(number) <= 1e12 else { throw MobileError.incompatible }
            if let total, !(total > 0 && total <= 1e12) { throw MobileError.incompatible }
            if kind == .progress {
                guard let total, total > 0, total <= 1e12, [nil, "bar", "ring"].contains(style)
                else { throw MobileError.incompatible }
            }
        case .chart:
            guard let points, (1...32).contains(points.count), points.allSatisfy({ abs($0) <= 1e12 }),
                  [nil, "bar", "line"].contains(style) else { throw MobileError.incompatible }
        case .button, .toggle:
            guard let control, (kind == .toggle) == (control.op == .setBoolean)
            else { throw MobileError.incompatible }
            try control.validate(in: document)
        case .list:
            guard let rows, (1...8).contains(rows.count), Set(rows.map(\.id)).count == rows.count
            else { throw MobileError.incompatible }
            for row in rows {
                guard (1...80).contains(row.id.count), row.text.count <= 256 else { throw MobileError.incompatible }
                if let control = row.control {
                    guard control.op == .setBoolean, row.checked == control.checked
                    else { throw MobileError.incompatible }
                    try control.validate(in: document)
                }
            }
        case .text:
            guard text?.isEmpty == false else { throw MobileError.incompatible }
        case .date, .countdown:
            guard let text, HomeDate.parse(text, zone: document.zone) != nil,
                  kind == .date || text.hasSuffix("Z") else { throw MobileError.incompatible }
        case .symbol:
            guard let symbol, (1...64).contains(symbol.count) else { throw MobileError.incompatible }
        case .stack:
            guard axis == "vertical" || axis == "horizontal", let children, (1...8).contains(children.count)
            else { throw MobileError.incompatible }
            for item in children { try item.validate(document, depth: depth + 1, budget: &budget) }
        case .space: break
        }
    }
}

enum HomeDate {
    static func parse(_ value: String, zone: String) -> Date? {
        if value.hasSuffix("Z") {
            return (try? Date.ISO8601FormatStyle().parse(value)) ??
                (try? Date.ISO8601FormatStyle(includingFractionalSeconds: true).parse(value))
        }
        guard value.count == 10, let timeZone = TimeZone(identifier: zone) else { return nil }
        let format = DateFormatter()
        format.calendar = Calendar(identifier: .gregorian)
        format.locale = Locale(identifier: "en_US_POSIX")
        format.timeZone = timeZone
        format.dateFormat = "yyyy-MM-dd"
        guard let date = format.date(from: value), format.string(from: date) == value else { return nil }
        return date
    }
}

/// Both HTTP and protected local storage decode through this boundary. Even
/// a nested receipt or timeline entry cannot carry an unchecked representation.
@dynamicMemberLookup
struct HomeProjection: Codable, Sendable, Equatable {
    enum Status: String, Codable, Sendable { case ready, empty, repair, paused }
    struct Source: Codable, Sendable, Equatable {
        let lastSuccess: Int64
        let failed: Bool
        let multiple: Bool
    }

    struct Document: Codable, Sendable, Equatable {
        var schema = 1
        let title: String
        let empty: String
        let status: Status
        let headSeq: Int
        let accessGeneration: Int64
        let dataGeneration: Int64
        let stateUpdated: Int64
        var source: Source?
        let issuedAt: Int64
        let refreshAfter: Int64
        let staleAfter: Int64
        let validUntil: Int64
        let zone: String
        var day: String?
        let freshness: String
        let layouts: [String: [HomeItem]]
    }

    private let document: Document
    subscript<T>(dynamicMember key: KeyPath<Document, T>) -> T { document[keyPath: key] }

    init(from decoder: Decoder) throws {
        try self.init(Document(from: decoder))
    }

    func encode(to encoder: Encoder) throws {
        try document.encode(to: encoder)
    }

    init(_ doc: Document) throws {
        guard doc.schema == 1, (1...56).contains(doc.title.count), (1...120).contains(doc.empty.count),
              doc.headSeq > 0, doc.dataGeneration >= 0, doc.accessGeneration >= 0,
              (0...253402300799).contains(doc.issuedAt),
              (0...(doc.issuedAt + 300)).contains(doc.stateUpdated),
              (0...(doc.issuedAt + 300)).contains(doc.source?.lastSuccess ?? 0),
              doc.issuedAt <= doc.refreshAfter, doc.refreshAfter <= doc.staleAfter,
              doc.staleAfter <= doc.validUntil, doc.validUntil <= doc.issuedAt + 86400,
              doc.freshness.utf8.count == 64, TimeZone(identifier: doc.zone) != nil,
              try JSONEncoder().encode(doc).count <= 65536
        else { throw MobileError.incompatible }
        if let day = doc.day {
            guard day.count == 10, let local = HomeDate.parse(day, zone: doc.zone),
                  let timeZone = TimeZone(identifier: doc.zone) else { throw MobileError.incompatible }
            var calendar = Calendar(identifier: .gregorian)
            calendar.timeZone = timeZone
            guard let interval = calendar.dateInterval(of: .day, for: local),
                  interval.start.seconds <= doc.issuedAt, doc.issuedAt < interval.end.seconds,
                  doc.validUntil <= interval.end.seconds else { throw MobileError.incompatible }
        }
        let families = Set(HomeSize.allCases.map(\.rawValue))
        guard Set(doc.layouts.keys) == families || (doc.status != .ready && doc.layouts.isEmpty)
        else { throw MobileError.incompatible }
        for layout in doc.layouts.values {
            guard layout.count <= 12 else { throw MobileError.incompatible }
            var budget = 32
            for item in layout { try item.validate(doc, depth: 1, budget: &budget) }
        }
        document = doc
    }
}
