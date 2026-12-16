import Foundation
import WidgetKit

enum HomeDisplay: Sendable {
    case sample, choose, reconnect, hidden, unavailable
    case newDay(TimeZone)
    case value(HomeProjection, notice: WidgetNotice?, stale: Bool)
}

struct WidgetEntry: TimelineEntry, Sendable {
    let date: Date
    let binding: String?
    let display: HomeDisplay

    init(_ display: HomeDisplay, binding: String? = nil, at date: Date = .now) {
        self.date = date
        self.binding = binding
        self.display = display
    }
}

/// A late or denied refresh cannot indefinitely extend an old timeline.
/// The final redacted entry is already installed when the network goes away.
struct WidgetSchedule {
    let entries: [WidgetEntry]
    let reload: Date?

    init(_ state: HomeDisplay, binding: String? = nil, now: Date = .now, retry: Date? = nil) {
        entries = [WidgetEntry(state, binding: binding, at: now)]
        reload = retry
    }

    init(_ record: WidgetRecord, binding: String, now: Date, zone: String) {
        guard let value = record.confirmed(at: now, zone: zone) else {
            entries = Self.fallback(record.projection, binding: binding, zone: zone, at: now)
            reload = max(now.addingTimeInterval(300), record.nextAttempt)
            return
        }
        let stale = Date(epoch: value.staleAfter)
        let end = Date(epoch: value.validUntil)
        var result = [WidgetEntry(.value(value, notice: record.status, stale: now >= stale), binding: binding, at: now)]
        if now < stale && stale < end {
            result.append(WidgetEntry(.value(value, notice: record.status, stale: true), binding: binding, at: stale))
        }
        result += Self.fallback(value, binding: binding, zone: zone, at: end)
        entries = result
        let target = record.failures > 0 || record.pending != nil
            ? max(now.addingTimeInterval(60), record.nextAttempt)
            : max(now.addingTimeInterval(300), Date(epoch: value.refreshAfter))
        reload = max(record.retryAfter, min(end, target))
    }

    // A midnight entry can safely advance the date without guessing the new
    // day's saved values. Never carry the previous day's controls into it.
    private static func fallback(_ value: HomeProjection?, binding: String, zone: String, at date: Date) -> [WidgetEntry] {
        if let value, value.day != nil, value.zone == zone, let timeZone = TimeZone(identifier: zone) {
            var calendar = Calendar(identifier: .gregorian)
            calendar.timeZone = timeZone
            if let day = calendar.dateInterval(of: .day, for: date), day.start.seconds == value.validUntil {
                return [WidgetEntry(.newDay(timeZone), binding: binding, at: date),
                        WidgetEntry(.unavailable, binding: binding, at: day.end)]
            }
        }
        return [WidgetEntry(.unavailable, binding: binding, at: date)]
    }

    static func load(_ id: String?) async -> WidgetSchedule {
        guard let id, UUID(uuidString: id) != nil else { return WidgetSchedule(.choose) }
        let retry = Date.now.addingTimeInterval(900)
        do {
            let service = try WidgetService.current()
            let before = try service.catalog
            guard !before.hideDetails else { return WidgetSchedule(.hidden, binding: id) }
            guard let choice = before.choice(forPlacement: id, in: service.enrollment) else {
                return WidgetSchedule(.reconnect, retry: retry)
            }
            await service.refresh(choice)
            let after = try service.catalog
            guard !after.hideDetails else { return WidgetSchedule(.hidden, binding: id) }
            guard after.choice(choice.id)?.generation == choice.generation else { return WidgetSchedule(.reconnect, retry: retry) }
            let record = try service.vault.record(service.enrollment, choice)
            return WidgetSchedule(record, binding: id, now: .now, zone: service.zone)
        } catch MobileError.expired { return WidgetSchedule(.reconnect) }
        catch { return WidgetSchedule(.unavailable, retry: retry) }
    }
}
