import Foundation
import OSLog

/// Only fixed event names and bounded elapsed times may leave the widget
/// service. A server error, command, binding or display value is never logged.
enum WidgetDiagnostics {
    enum Event: String {
        case refresh, local, reconcile, retry, stale, paused, offline, locked
        case throttled, denied, invalid, incompatible, expired, uncertain
    }

    private static let log = Logger(subsystem: "com.momja.Jigsmith", category: "HomeScreen")

    static func report(_ event: Event, since start: Date? = nil, saved: Date? = nil) {
        let now = Date()
        let elapsed = start.map { Int(max(0, min(60, now.timeIntervalSince($0))) * 1000) } ?? -1
        let age = saved.map { Int(max(0, min(86400, now.timeIntervalSince($0)))) } ?? -1
        log.debug("event=\(event.rawValue, privacy: .public) elapsed_ms=\(elapsed, privacy: .public) cache_s=\(age, privacy: .public)")
    }

    static func failure(_ error: Error) {
        let event: Event = switch error as? MobileError {
        case .expired: .expired
        case .denied, .review, .missing: .denied
        case .conflict: .stale
        case .throttled: .throttled
        case .locked: .locked
        case .paused: .paused
        case .offline, .unavailable: .offline
        case .incompatible: .incompatible
        case .invalid: .invalid
        default: .uncertain
        }
        report(event)
    }
}
