import Foundation
import Observation

struct WidgetReview: Decodable, Sendable, Identifiable {
    var id: String { review.artifactId }

    struct Details: Decodable, Sendable {
        struct Access: Decodable, Sendable {
            let reads: [String]
            let writes: [String]
        }
        let artifactId: String
        let compatible: Bool
        let sourceRevision: String
        let homeWidgetRevision: String
        let mode: String
        let reviewToken: String?
        let access: Access
    }
    let projection: HomeProjection
    let review: Details
}

/// A browser handoff or returning to the app can start a new review while
/// the previous one is still in flight. Only the newest request may replace
/// the preview or invalidate its controls. The approval sheet holds its own
/// immutable snapshot of the rules the user actually read.
@Observable @MainActor
final class LiveReview {
    private(set) var value: WidgetReview?
    private var request: UUID?
    var loading: Bool { request != nil }

    func clear() {
        request = nil
        value = nil
    }

    func refresh(_ tool: Tool, using client: DeviceClient, library: LibrarySession) async throws {
        try await refresh { try await client.review(tool) }
        guard let value, !Task.isCancelled, library.client?.enrollment == client.enrollment else { return }
        await library.home?.observe(value)
    }

    func refresh(_ fetch: () async throws -> WidgetReview) async throws {
        let id = UUID()
        request = id
        defer { if request == id { request = nil } }
        do {
            let next = try await fetch()
            guard request == id, !Task.isCancelled else { return }
            value = next
        } catch {
            guard request == id, !Task.isCancelled else { return }
            value = nil
            throw error
        }
    }
}

/// Preview taps never contain a binding, operation ID or signed reference.
struct PreviewTap: Sendable {
    let number: Int
    let freshness: String

    static func query(_ tap: Self?) -> [String: String] {
        var values = ["zone": TimeZone.current.identifier]
        if let tap {
            values["simulate"] = String(tap.number)
            values["freshness"] = tap.freshness
        }
        return values
    }
}

extension DeviceClient {
    var widgets: WidgetService { WidgetService(vault: vault, enrollment: enrollment) }

    func review(_ tool: Tool, simulation: PreviewTap? = nil) async throws -> WidgetReview {
        let result: WidgetReview = try await request("/library/" + tool.id + "/review",
            query: PreviewTap.query(simulation))
        guard result.review.artifactId == tool.id else { throw MobileError.incompatible }
        return result
    }
}

@Observable @MainActor
final class HomeManager {
    private(set) var bindings = [HomeBinding]()
    private(set) var sampleVersion = UUID()
    private(set) var hideDetails = false
    private(set) var statuses = [String: WidgetNotice]()
    private(set) var syncError: String?
    private let client: DeviceClient

    init(_ client: DeviceClient) {
        self.client = client
        hideDetails = (try? client.widgets.catalog.hideDetails) ?? false
    }

    func binding(for id: String) -> HomeBinding? {
        bindings.first { $0.artifactId == id }
    }

    func sample(_ tool: Tool) async throws -> LibrarySample? {
        guard !hideDetails, tool.hasHomeWidget else { return nil }
        if let binding = binding(for: tool.id) {
            guard binding.active, let choice = try client.widgets.catalog.choice(binding.id),
                  let value = try client.vault.record(client.enrollment, choice)
                    .confirmed(at: .now, zone: TimeZone.current.identifier), value.staleAfter > Date.now.seconds
            else { return nil }
            return LibrarySample(value)
        }
        // List creates only visible rows. Skip transient views while scrolling.
        try await Task.sleep(for: .milliseconds(240))
        let preview = try await client.review(tool)
        return LibrarySample(preview.projection)
    }

    func setPrivacy(_ hidden: Bool) {
        do {
            try client.vault.update(client.enrollment) { $0.catalog.hideDetails = hidden }
            hideDetails = hidden
            sampleVersion = UUID()
            syncError = nil
            ExhibitHome.reload()
        } catch { syncError = error.localizedDescription }
    }

    @discardableResult
    func sync(reloadChanges: Bool = true) async throws -> Bool {
        let client = self.client
        do {
            let service = client.widgets
            let old = try service.catalog.choices
            bindings = try await service.synchronize { try await client.request("/bindings") }
            syncError = nil
            readStatuses()
            if reloadChanges, try service.catalog.choices != old { ExhibitHome.reload() }
            return true
        } catch MobileError.expired { throw MobileError.expired }
        catch {
            WidgetDiagnostics.failure(error)
            syncError = error.localizedDescription
            return false
        }
    }

    // A review is inert. If it reveals newer saved data, let the existing
    // approved widget fetch its own signed projection with its own credential.
    func observe(_ review: WidgetReview) async {
        let service = client.widgets
        guard !hideDetails, let binding = binding(for: review.review.artifactId), binding.active,
              let choice = try? service.catalog.choice(binding.id),
              choice.generation == review.projection.accessGeneration,
              await service.refresh(choice, reason: .observed(review.projection)) else { return }
        readStatuses()
        ExhibitHome.reload()
    }

    func refreshVisible(editedTool: String?) async {
        let service = client.widgets
        guard let catalog = try? service.catalog, !catalog.hideDetails else { return }
        // Fetch an edited tool once even when its cached value is still fresh.
        // Then reconcile pending operations before routine foreground work.
        let edited = editedTool.flatMap { binding(for: $0)?.id }
        func priority(_ id: String) -> Int {
            if id == edited { return 0 }
            return statuses[id] == .pending ? 1 : 2
        }
        let choices = catalog.choices.sorted { priority($0.id) < priority($1.id) }
        let changed = await withTaskGroup(of: Bool.self, returning: Bool.self) { group in
            for choice in choices.prefix(4) {
                group.addTask {
                    await service.refresh(choice, reason: choice.id == edited ? .manual : .foreground)
                }
            }
            var result = false
            for await update in group where update { result = true }
            return result
        }
        readStatuses()
        if changed { ExhibitHome.reload() }
    }

    private func readStatuses() {
        var current = [String: WidgetNotice]()
        guard let catalog = try? client.widgets.catalog else { statuses = [:]; return }
        for choice in catalog.choices {
            if let status = try? client.vault.record(client.enrollment, choice).status {
                current[choice.id] = status
            }
        }
        statuses = current
        sampleVersion = UUID()
    }

    func approve(_ review: WidgetReview) async throws {
        struct Response: Decodable { let binding: HomeBinding }
        guard let token = review.review.reviewToken, review.projection.zone == TimeZone.current.identifier
        else { throw MobileError.review }
        let response: Response = try await client.request("/bindings", method: "POST",
            body: Wire.encode(["artifact_id": review.review.artifactId, "review_token": token]),
            query: ["zone": review.projection.zone])
        guard response.binding.active, response.binding.artifactId == review.review.artifactId,
              try await sync(reloadChanges: false), let choice = try client.widgets.catalog.choice(response.binding.id)
        else { throw MobileError.review }
        await client.widgets.refresh(choice, reason: .manual)
        readStatuses()
        ExhibitHome.reload()
    }

    func stop(_ binding: HomeBinding, pause: Bool) async throws {
        guard UUID(uuidString: binding.id) != nil else { throw MobileError.missing }
        let _: EmptyResponse = try await client.request("/bindings/" + binding.id + (pause ? "/pause" : ""),
            method: pause ? "POST" : "DELETE")
        if let choice = try client.widgets.catalog.choice(binding.id) {
            try client.widgets.remove(choice)
        }
        bindings.removeAll { $0.id == binding.id }
        statuses[binding.id] = nil
        ExhibitHome.reload()
        try await sync(reloadChanges: false)
    }

    func changes(for binding: HomeBinding, matching freshness: String) -> [HomeSize: [WidgetChange]] {
        guard binding.active, !hideDetails, bindings.contains(binding),
              let catalog = try? client.widgets.catalog, !catalog.hideDetails,
              let choice = catalog.choice(binding.id), choice.generation == binding.accessGeneration,
              let record = try? client.vault.record(client.enrollment, choice) else { return [:] }
        return WidgetChange.choices(in: record, matching: freshness, at: .now, zone: client.widgets.zone)
    }

    func save(_ change: WidgetChange, for binding: HomeBinding, matching freshness: String) async throws {
        try client.vault.requireUnlocked(client.enrollment)
        guard changes(for: binding, matching: freshness).values.contains(where: { $0.contains(change) })
        else { throw MobileError.conflict }
        let placement = client.enrollment.placementID(for: binding.id)
        let confirmed = await client.widgets.perform(change.claim, on: placement)
        readStatuses()
        ExhibitHome.reload()
        guard try client.vault.current() == client.enrollment else { throw MobileError.expired }
        guard confirmed else {
            if let status = statuses[binding.id] {
                if status == .outOfDate { throw MobileError.conflict }
                throw MobileError.invalid(String(localized: status.text))
            }
            throw MobileError.review
        }
    }

    func recover(_ binding: HomeBinding) async throws {
        guard let choice = try client.widgets.catalog.choice(binding.id) else { throw MobileError.review }
        try client.vault.change(client.enrollment, choice) { record in
            if record.pending == nil && Date.now >= record.retryAfter { record.notice = nil }
        }
        await client.widgets.refresh(choice, reason: .manual)
        readStatuses()
        ExhibitHome.reload()
        guard try client.widgets.catalog.choice(binding.id) != nil else { throw MobileError.review }
    }
}
