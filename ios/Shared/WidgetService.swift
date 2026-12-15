import Foundation

struct ActionClaim: Codable, Sendable, Equatable {
    let op: HomeOperation
    let reference: String
    let expires: Int64
    let head: Int
    let generation: Int64

    init?(_ control: HomeControl, on value: HomeProjection) {
        guard let ref = control.actionRef, let until = control.expires else { return nil }
        op = control.op
        reference = ref
        expires = until
        head = value.headSeq
        generation = value.accessGeneration
    }

    var encoded: String { (try? JSONEncoder().encode(self).base64EncodedString()) ?? "" }

    static func decode(_ input: String, as op: HomeOperation) -> Self? {
        guard input.utf8.count <= 512, let data = Data(base64Encoded: input),
              let claim = try? JSONDecoder().decode(Self.self, from: data),
              claim.op == op, claim.reference.utf8.count == 54 else { return nil }
        return claim
    }

    func change(in value: HomeProjection, now: Date) throws -> PendingChange {
        guard head == value.headSeq, generation == value.accessGeneration, expires > now.seconds,
              expires <= value.validUntil, now.seconds < value.staleAfter,
              value.status == .ready else { throw MobileError.conflict }
        let command = HomeCommand(operationId: UUID().uuidString.lowercased(), actionRef: reference,
                                  headSeq: head, accessGeneration: generation)
        return PendingChange(command: command, zone: value.zone, expires: expires)
    }
}

struct WidgetReply: Decodable, Sendable {
    struct Receipt: Decodable, Sendable {
        let operationId: String
        let status: String
        let committedGeneration: Int64
    }
    let projection: HomeProjection
    var receipt: Receipt?
}

enum WidgetRequest: Sendable {
    case projection, check(String), action(HomeCommand)
}

protocol WidgetTransport: Sendable {
    func picker() async throws -> BindingList
    func send(_ request: WidgetRequest, to binding: String, zone: String) async throws -> WidgetReply
}

extension DeviceClient: WidgetTransport {
    func picker() async throws -> BindingList {
        try await request("/picker", timeout: 3, limit: 32768)
    }

    func send(_ request: WidgetRequest, to binding: String, zone: String) async throws -> WidgetReply {
        guard try vault.widgetZone(for: enrollment) == zone else { throw MobileError.conflict }
        let root = "/bindings/" + binding
        let suffix: String
        var body: Data?
        switch request {
        case .projection: suffix = "/projection"
        case .check(let id): suffix = "/operations/" + id
        case .action(let command):
            suffix = "/actions"
            body = try Wire.encode(command)
        }
        let reply: WidgetReply = try await self.request(root + suffix, method: body == nil ? "GET" : "POST", body: body,
            query: ["zone": zone], timeout: 4, limit: 72 * 1024)
        // A change in flight may already be committed. Keep the original
        // operation pending for receipt lookup in the new time zone.
        guard try vault.widgetZone(for: enrollment) == zone else { throw MobileError.uncertain }
        return reply
    }
}

struct WidgetService: Sendable {
    typealias Choice = WidgetCatalog.Choice

    let vault: DeviceVault
    let enrollment: Enrollment
    let transport: any WidgetTransport
    let zone: String
    let locale: String

    init(vault: DeviceVault, enrollment: Enrollment, transport: (any WidgetTransport)? = nil,
         zone: String = TimeZone.current.identifier, locale: String = Locale.current.identifier) {
        self.vault = vault
        self.enrollment = enrollment
        self.transport = transport ?? DeviceClient(enrollment: enrollment, audience: .widget, vault: vault)
        self.zone = zone
        self.locale = locale
    }

    static func current() throws -> Self {
        let vault = try DeviceVault()
        guard let enrollment = try vault.current() else { throw MobileError.expired }
        return try Self(vault: vault, enrollment: enrollment, zone: vault.widgetZone(for: enrollment))
    }

    var catalog: WidgetCatalog {
        get throws { try vault.read(enrollment) { $0.catalog } }
    }

    func synchronize(_ fetch: @Sendable () async throws -> BindingList) async throws -> [HomeBinding] {
        try await vault.serialized("catalog") { try await replaceCatalog(fetch) }
    }

    private func replaceCatalog(_ fetch: @Sendable () async throws -> BindingList) async throws -> [HomeBinding] {
        let version = try catalog.version
        let bindings = try await fetch().bindings
        try vault.update(enrollment) { doc in
            guard doc.catalog.version == version else { throw MobileError.conflict }
            try doc.catalog.replace(bindings, at: .now)
            #if DEBUG && targetEnvironment(simulator) && !WIDGET_EXTENSION
            doc.catalog.simulatorZone = ProcessInfo.processInfo.environment["TZ"] == nil ? nil : zone
            #endif
        }
        return bindings
    }

    func choices() async throws -> WidgetCatalog {
        guard try vault.pickerAllowed(enrollment) else { throw MobileError.expired }
        let old = try catalog
        if !(0..<60).contains(Date.now.timeIntervalSince(old.fetched)) {
            do {
                try await vault.serialized("catalog") {
                    guard !(0..<60).contains(Date.now.timeIntervalSince(try catalog.fetched)) else { return }
                    _ = try await replaceCatalog { try await transport.picker() }
                }
            } catch {
                WidgetDiagnostics.failure(error)
                // Re-read after any failure. A 401 will already have cleared
                // the vault, and a network fault cannot extend the picker TTL.
                guard (0..<3600).contains(Date.now.timeIntervalSince(try catalog.fetched)) else { throw error }
            }
        }
        return try catalog
    }

    func remove(_ choice: Choice) throws {
        try vault.update(enrollment) { $0.catalog.remove(choice) }
    }

    /// Fetches, writes and reconciliation for one binding share a bounded
    /// cross-process lock. Re-read after acquiring it to coalesce placements.
    /// Compare inside the same lock so only one caller asks WidgetKit to reload.
    @discardableResult
    func refresh(_ choice: Choice, reason: RefreshReason = .timeline) async -> Bool {
        (try? await vault.serialized(choice.id) {
            let record = try vault.record(enrollment, choice)
            guard record.shouldFetch(at: .now, zone: zone, locale: locale, reason: reason) else {
                WidgetDiagnostics.report(.local, saved: record.projection == nil ? nil : record.fetched)
                return false
            }
            if let pending = record.pending {
                WidgetDiagnostics.report(.reconcile, saved: record.fetched)
                await reconcile(pending, for: choice)
            } else {
                let start = Date()
                defer { WidgetDiagnostics.report(.refresh, since: start, saved: record.projection == nil ? nil : record.fetched) }
                do {
                    let reply = try await transport.send(.projection, to: choice.id, zone: zone)
                    try save(reply, for: choice)
                } catch { handle(error, for: choice) }
            }
            let new = try? vault.record(enrollment, choice)
            return record.projection?.freshness != new?.projection?.freshness || record.status != new?.status
        }) ?? false
    }

    /// Only a matching receipt and a protected cache update confirm a change.
    @discardableResult
    func perform(_ claim: ActionClaim, on placement: String) async -> Bool {
        guard let choice = try? catalog.choice(forPlacement: placement, in: enrollment),
              choice.generation == claim.generation else { return false }
        do {
            return try await vault.serialized(choice.id) {
                guard try !catalog.hideDetails else { return false }
                let pending = try vault.change(enrollment, choice) { record -> PendingChange? in
                    guard record.pending == nil, Date.now >= record.retryAfter else { return nil }
                    guard let value = record.confirmed(at: .now, zone: zone) else { throw MobileError.conflict }
                    // Persist before sending even the first byte. If killed now
                    // we check this UUID on the next refresh before any retry.
                    let change = try claim.change(in: value, now: .now)
                    record.pending = change
                    record.notice = nil
                    return change
                }
                guard let pending else { return false }
                return await submit(pending, for: choice)
            }
        } catch {
            handle(error, for: choice, attempted: true)
            return false
        }
    }

    @discardableResult
    private func submit(_ change: PendingChange, for choice: Choice) async -> Bool {
        do {
            let reply = try await transport.send(.action(change.command), to: choice.id, zone: zone)
            try save(reply, for: choice, confirming: change)
            return true
        } catch {
            handle(error, for: choice, attempted: true, submitted: change)
            return false
        }
    }

    private func reconcile(_ change: PendingChange, for choice: Choice) async {
        do {
            let reply = try await transport.send(.check(change.command.operationId), to: choice.id, zone: zone)
            guard reply.receipt?.operationId == change.command.operationId else { throw MobileError.incompatible }
            if reply.receipt?.status == "applied" {
                try save(reply, for: choice, confirming: change)
                return
            }
            guard reply.receipt?.status == "unknown" else { throw MobileError.incompatible }
            try save(reply, for: choice)
            let retry = try vault.change(enrollment, choice) { record -> PendingChange? in
                guard record.pending == change else { return nil }
                guard change.zone == zone, change.expires > Date.now.seconds,
                      change.command.headSeq == reply.projection.headSeq, reply.projection.status == .ready,
                      !change.retried else {
                    record.pending = nil
                    record.notice = .unknown
                    return nil
                }
                var retry = change
                retry.retried = true
                record.pending = retry
                return retry
            }
            if let retry {
                WidgetDiagnostics.report(.retry)
                await submit(retry, for: choice)
            }
        } catch { handle(error, for: choice) }
    }

    private func save(_ reply: WidgetReply, for choice: Choice, confirming change: PendingChange? = nil) throws {
        try vault.change(enrollment, choice) { record in
            if let change {
                guard record.pending == change, let receipt = reply.receipt, receipt.status == "applied",
                      receipt.operationId == change.command.operationId,
                      receipt.committedGeneration <= reply.projection.dataGeneration else { throw MobileError.incompatible }
                record.pending = nil
                record.notice = nil
            }
            try record.accept(reply.projection, for: choice, now: .now, zone: zone, locale: locale)
        }
    }

    private func handle(_ error: Error, for choice: Choice, attempted: Bool = false, submitted: PendingChange? = nil) {
        WidgetDiagnostics.failure(error)
        let issue = error as? MobileError ?? .uncertain
        switch issue {
        case .expired: return // DeviceClient has invalidated the enrollment.
        case .missing, .denied, .review:
            try? remove(choice)
        default:
            try? vault.change(enrollment, choice) { record in
                let reason: WidgetNotice
                var wait = 0
                var definite = true
                switch issue {
                case .conflict: reason = .outOfDate
                case .throttled(let delay): reason = .throttled; wait = delay
                case .paused: reason = .paused
                case .locked: reason = .locked
                case .offline: reason = attempted ? .failed : .offline
                case .invalid: reason = .failed
                case .incompatible: reason = .update; definite = false
                default: reason = .offline; definite = false
                }
                if definite, let submitted, record.pending == submitted { record.pending = nil }
                record.failed(reason, now: .now, wait: wait)
            }
        }
    }
}
