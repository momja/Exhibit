import Foundation
import Observation

struct ChatStart: Identifiable {
    let id = UUID()
    var tool: Tool?
    var conversation: Conversation?
    var repair = false

    var key: String {
        if let tool { return "modify/" + tool.id + "/" + (conversation?.id ?? "current") }
        return "create"
    }

    var title: String {
        if repair { return String(localized: "Fix with agent") }
        if let tool { return tool.title }
        return String(localized: "New artifact")
    }
}

struct ChatDraft: Codable {
    var message = ""
    var stream: ChatStream?
    var submitted: ChatRequest?

    mutating func acknowledge(_ requestID: String) {
        guard let sent = submitted, sent.requestId == requestID else { return }
        if sent.message == message { message = "" }
        submitted = nil
    }
}

@Observable @MainActor
final class ChatModel {
    let start: ChatStart
    private let library: LibrarySession
    private let client: DeviceClient
    private let file: AuthorDrafts
    // Authorization stays in this presentation. Reopening a saved chat
    // can fetch its history but sharing new text requires another decision.
    enum Submission {
        case message(String)
        case response(Questions, [ChatAnswer]?, String?)
    }

    private var approved = false
    var awaitingApproval: Submission?
    var serviceName: String { client.enrollment.customServer(defaultWebsite: library.defaultWebsite) ?? "Jigsmith" }
    private var draft = ChatDraft()
    private var opened = false
    private var active = false
    @ObservationIgnored private var observer: Task<Void, Never>?
    @ObservationIgnored private var writer: Task<Void, Never>?
    private(set) var update: ChatUpdate?
    private let preview = LiveReview()
    var review: WidgetReview? { preview.value }
    private(set) var result: Tool?
    private(set) var availability: AgentStatus?
    private(set) var problem: String?
    private(set) var busy = false
    private(set) var reconnecting = false

    init(_ start: ChatStart, client: DeviceClient, library: LibrarySession) {
        self.start = start
        self.library = library
        self.client = client
        file = AuthorDrafts(client, key: "chat/" + start.key)
    }

    var message: String {
        get { draft.message }
        set {
            draft.message = newValue
            writer?.cancel()
            writer = Task {
                try? await Task.sleep(for: .milliseconds(300))
                if !Task.isCancelled { persist() }
            }
        }
    }

    var uncertain: Bool { draft.submitted != nil && !busy }
    var running: Bool { update?.running == true }
    var canSend: Bool {
        !busy && !reconnecting && !uncertain && !running && availability == .ready &&
        !message.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && message.utf8.count <= 16_384
    }

    func enter() async {
        active = true
        if !opened {
            opened = true
            do {
                if let stored = try file.load(ChatDraft.self) { draft = stored }
                if start.repair && draft.message.isEmpty {
                    draft.message = String(localized: "Check my Home Screen widget against this artifact’s current source and saved data. Repair any errors and preserve my history. Explain any change in access.")
                }
            } catch { fail(error) }
        }
        await reconnect()
    }

    func leave() {
        active = false
        observer?.cancel()
        writer?.cancel()
        if opened { persist() }
    }

    private func persist() {
        if draft.stream == nil && draft.message.isEmpty && draft.submitted == nil {
            file.remove()
            return
        }
        do { try file.save(draft) }
        catch { problem = String(localized: "Couldn’t save the draft on this device. Unlock it and try again.") }
    }

    func reconnect() async {
        guard !busy, !reconnecting else { return }
        reconnecting = true
        defer { reconnecting = false }
        observer?.cancel()
        problem = nil
        do {
            if let stream = draft.stream {
                let snapshot = try await client.updates(stream, after: 0)
                // A web or widget edit can change data without advancing this chat.
                let unchanged = update?.saved == snapshot.saved && review != nil
                try await install(snapshot, for: stream)
                if unchanged { await refreshReview() }
                observe(stream)
            }
            availability = try await client.chatStatus()
        } catch {
            if error as? MobileError == .missing, draft.stream != nil {
                draft.stream = nil
                update = nil
                preview.clear()
                result = nil
                persist()
                problem = String(localized: "This chat has ended. Check the artifact and its history before sending a new message.")
                availability = try? await client.chatStatus()
            } else { fail(error) }
        }
    }

    func allow(_ submission: Submission) async {
        guard active, library.client?.enrollment == client.enrollment else { return }
        approved = true
        switch submission {
        case .message(let value):
            if message == value { await send() }
        case .response(let question, let choices, let redirect):
            if update?.pending?.id == question.id && update?.pending?.revision == question.revision {
                await answer(question, choices: choices, redirect: redirect)
            }
        }
    }

    func send() async {
        guard canSend else { return }
        guard approved else { awaitingApproval = .message(message); return }
        let request = ChatRequest(message: message)
        busy = true
        defer { busy = false }
        problem = nil
        do {
            if draft.stream == nil {
                let snapshot = try await client.begin(start.tool, continuing: start.conversation)
                let stream = ChatStream(snapshot)
                draft.stream = stream
                persist()
                try await install(snapshot, for: stream)
                if snapshot.running { observe(stream); return }
            }
            guard let stream = draft.stream else { return }
            draft.submitted = request
            // Persist the identifier before sending. A killed client recovers
            // with a GET and never retries a possibly billable operation.
            try file.save(draft)
            try await client.submit(request, to: stream)
            draft.acknowledge(request.requestId)
            persist()
            observe(stream, force: true)
        } catch {
            if case MobileError.invalid = error {
                draft.submitted = nil
                persist()
            }
            fail(error)
            if let stream = draft.stream { observe(stream, force: true) }
        }
    }

    func discardUnconfirmed() {
        draft.submitted = nil
        persist()
    }

    func answer(_ prompt: Questions, choices: [ChatAnswer]? = nil, redirect: String? = nil) async {
        guard !busy, let stream = draft.stream else { return }
        guard approved else { awaitingApproval = .response(prompt, choices, redirect); return }
        busy = true
        defer { busy = false }
        problem = nil
        do {
            try await client.respond(prompt, in: stream, answers: choices, message: redirect)
            if redirect != nil { message = "" }
        } catch { fail(error) }
        observe(stream, force: true)
    }

    func stop() async {
        guard let stream = draft.stream, !busy else { return }
        busy = true
        defer { busy = false }
        do {
            try await client.stop(stream)
            observe(stream, force: true)
        } catch { fail(error) }
    }

    func finish() {
        guard !busy, !running, !uncertain else { leave(); return }
        let previous = draft.stream
        draft.stream = nil
        leave()
        if let previous {
            Task { [client] in try? await client.stop(previous, close: true) }
        }
    }

    private func observe(_ stream: ChatStream, force: Bool = false) {
        observer?.cancel()
        guard active, force || running else { return }
        observer = Task {
            var since = force ? 0 : update?.revision ?? 0
            do {
                repeat {
                    let snapshot = try await client.updates(stream, after: since)
                    try Task.checkCancellation()
                    try await install(snapshot, for: stream)
                    since = snapshot.revision
                    if !snapshot.running { return }
                    // Coalesce short delta bursts while still surfacing live text.
                    try await Task.sleep(for: .milliseconds(120))
                } while active && !Task.isCancelled
            } catch {
                if !Task.isCancelled { fail(error) }
            }
        }
    }

    private func install(_ incoming: ChatUpdate, for stream: ChatStream) async throws {
        guard draft.stream == stream else { return }
        let incoming = try incoming.checked(for: stream, tool: start.tool)
        if let update, ChatStream(update) == stream, incoming.revision < update.revision { return }
        let old = update
        update = incoming
        if draft.submitted?.requestId == incoming.lastRequest {
            draft.acknowledge(incoming.lastRequest)
            persist()
            problem = nil
        }
        guard !incoming.artifactId.isEmpty, incoming.saved > 0,
              incoming.saved != old?.saved || (review == nil && incoming.homeSaved > 0)
        else { return }
        await library.didEdit(incoming.artifactId, using: client)
        guard draft.stream == stream, update?.saved == incoming.saved,
              let tool = library.tools.first(where: { $0.id == incoming.artifactId })
        else { return }
        result = tool
        preview.clear()
        try await loadReview()
    }

    func refreshReview() async {
        do { try await loadReview() }
        catch { fail(error) }
    }

    private func loadReview() async throws {
        guard let tool = result, tool.hasHomeWidget, draft.stream != nil else { return }
        try await preview.refresh(tool, using: client, library: library)
    }

    private func fail(_ error: Error) {
        if error is CancellationError { return }
        library.handleExpiration(error, from: client)
        problem = error.localizedDescription
    }
}
