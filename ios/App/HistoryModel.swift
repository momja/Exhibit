import Foundation
import Observation

struct VersionPair {
    let now: HomeDocument
    let past: HomeDocument
    var sourceChanged: Bool { now.sourceRevision != past.sourceRevision }
    var widgetChanged: Bool { now.body != past.body }
    var canReplaceWidget: Bool {
        widgetChanged && !sourceChanged && past.compatible && now.compatible && !past.body.isEmpty
    }
}

/// These are all ordinary, inert library reads. Starting or continuing a
/// conversation is deferred until the composer sends its first message.
@Observable @MainActor
final class HistoryModel {
    let tool: Tool
    let client: DeviceClient
    let library: LibrarySession
    private(set) var versions = [ToolVersion]()
    private(set) var conversations = [Conversation]()
    private(set) var comparison: VersionPair?
    private(set) var lines = [ChatLine]()
    private(set) var loading = false
    private(set) var restoring = false
    private(set) var problem: String?

    init(tool: Tool, client: DeviceClient, library: LibrarySession) {
        self.tool = tool
        self.client = client
        self.library = library
    }

    func refresh() async {
        await read {
            async let timeline = client.history(tool)
            async let history = client.conversations(tool)
            versions = try await timeline
            conversations = try await history
        }
    }

    func compare(_ version: ToolVersion) async {
        comparison = nil
        await read {
            async let now = client.document(tool)
            async let past = client.document(tool, version: version.seq)
            comparison = try await VersionPair(now: now, past: past)
        }
    }

    func open(_ chat: Conversation) async {
        lines = []
        await read { lines = try await client.transcript(chat, tool: tool) }
    }

    func restore(widgetOnly: Bool) async -> Bool {
        guard let pair = comparison, pair.now.headSeq != pair.past.headSeq, !loading, !restoring else { return false }
        restoring = true
        defer { restoring = false }
        do {
            if widgetOnly {
                guard pair.canReplaceWidget else { return false }
                _ = try await client.change(tool, edit: HomeEdit(pair.past.body, over: pair.now))
            } else {
                try await client.restore(tool, to: pair.past.headSeq, comparing: pair.now.headSeq)
            }
            await library.didEdit(tool.id, using: client)
            return true
        } catch {
            comparison = nil
            report(error)
            return false
        }
    }

    private func read(_ work: () async throws -> Void) async {
        guard !restoring else { return }
        problem = nil
        loading = true
        defer { loading = false }
        do { try await work() }
        catch { report(error) }
    }

    private func report(_ error: Error) {
        if error is CancellationError { return }
        if error as? MobileError == .expired && library.client?.enrollment == client.enrollment { library.handle(error) }
        problem = error.localizedDescription
    }
}
