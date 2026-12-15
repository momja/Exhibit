import Foundation

struct ChatLine: Decodable, Sendable {
    let role: String
    let text: String
    let failed: Bool?
    let questions: AskedQuestions?

    struct AskedQuestions: Decodable, Sendable {
        let questions: [ChatQuestion]
        let answers: [ChatAnswer]?
        let message: String?
        let cancelled: Bool?
    }
}

struct ChatQuestion: Decodable, Sendable, Identifiable {
    struct Option: Decodable, Sendable {
        let label: String
        let description: String?
    }

    let id: String
    let question: String
    let options: [Option]?
    let multiSelect: Bool?
}

struct ChatAnswer: Codable, Sendable {
    let id: String
    var selected: [String]?
    var text: String?

    var description: String { (selected ?? []).joined(separator: ", ") + (text ?? "") }
}

struct Questions: Decodable, Sendable, Identifiable {
    let id: String
    let revision: UInt64
    let questions: [ChatQuestion]
}

struct ChatUpdate: Decodable, Sendable {
    let sessionId: String
    let streamId: String
    let artifactId: String
    let revision: UInt64
    let phase: String
    let lastRequest: String
    let saved: UInt64
    let homeSaved: UInt64
    let messages: [ChatLine]
    let partial: String?
    let pending: Questions?
    let omitted: Bool?
    var running: Bool { ["working", "sending"].contains(phase) || pending != nil }

    var notice: String? {
        switch phase {
        case "failed": String(localized: "The agent couldn’t finish. Check what was saved before trying again.")
        case "blocked": String(localized: "Your server’s usage policy declined this request. Try a different description.")
        case "stopped": String(localized: "Stopped. Saved changes remain available in history.")
        case "allowance": String(localized: "Your server’s agent allowance has been reached. Check Usage in Exhibit.")
        default: nil
        }
    }

    func checked(for stream: ChatStream? = nil, tool: Tool? = nil) throws -> Self {
        guard Origin.isIdentifier(sessionId), UUID(uuidString: streamId) != nil,
              artifactId.isEmpty || Origin.isIdentifier(artifactId),
              tool == nil || artifactId == tool?.id,
              stream == nil || ChatStream(self) == stream,
              ["ready", "working", "sending", "stopped", "blocked", "allowance", "failed"].contains(phase),
              revision > 0, messages.count <= 64,
              pending.map({ (1...4).contains($0.questions.count) }) ?? true
        else { throw MobileError.incompatible }
        return self
    }
}

struct ChatStream: Codable, Equatable, Sendable {
    let session: String
    let stream: String

    init(_ update: ChatUpdate) {
        session = update.sessionId
        stream = update.streamId
    }

    func path(_ suffix: String) throws -> String {
        guard Origin.isIdentifier(session), UUID(uuidString: stream) != nil else { throw MobileError.incompatible }
        return "/sessions/" + session + suffix
    }

    var query: [String: String] { ["stream_id": stream] }
}

struct ChatRequest: Codable, Sendable {
    let requestId: String
    let message: String
    let timeZone: String

    init(message: String) {
        requestId = UUID().uuidString.lowercased()
        self.message = message
        timeZone = TimeZone.current.identifier
    }
}

enum AgentStatus: String, Decodable, Sendable {
    case ready, unavailable, configuration, allowance
    var detail: String? {
        switch self {
        case .ready: nil
        case .configuration: String(localized: "Configure an agent key in Exhibit’s web Settings to use chat.")
        case .allowance: String(localized: "Your agent allowance is used up. Check Usage in Exhibit to see when it resets.")
        case .unavailable: String(localized: "The agent isn’t enabled on this server.")
        }
    }
}

/// Only foreground app targets compile the chat client. A reconnect is a
/// read of a bounded snapshot with a monotonic revision and never a prompt.
extension DeviceClient {
    func chatStatus() async throws -> AgentStatus {
        struct Response: Decodable { let status: AgentStatus }
        let response: Response = try await request("/agent")
        return response.status
    }

    func begin(_ tool: Tool?, continuing conversation: Conversation?) async throws -> ChatUpdate {
        var body = [String: String]()
        if let tool {
            guard tool.owned else { throw MobileError.denied }
            body["artifact_id"] = tool.id
        }
        if let conversation { body["resume_session_id"] = conversation.id }
        let update: ChatUpdate = try await request("/sessions", method: "POST", body: Wire.encode(body), limit: 1024 * 1024)
        return try update.checked(for: nil, tool: tool)
    }

    func updates(_ stream: ChatStream, after revision: UInt64) async throws -> ChatUpdate {
        var query = stream.query
        query["since"] = String(revision)
        let update: ChatUpdate = try await request(stream.path("/events"), query: query, limit: 1024 * 1024)
        return try update.checked(for: stream)
    }

    func submit(_ message: ChatRequest, to stream: ChatStream) async throws {
        struct Response: Decodable { let accepted: Bool }
        let response: Response = try await request(stream.path("/prompt"), method: "POST",
            body: Wire.encode(message), query: stream.query, timeout: 18)
        guard response.accepted else { throw MobileError.uncertain }
    }

    func respond(_ prompt: Questions, in stream: ChatStream, answers: [ChatAnswer]?, message: String?) async throws {
        struct Reply: Encodable {
            let id: String
            let revision: UInt64
            let action: String
            let answers: [ChatAnswer]?
            let message: String?
        }
        let action = answers != nil ? "answer" : message != nil ? "message" : "skip"
        let reply = Reply(id: prompt.id, revision: prompt.revision, action: action, answers: answers, message: message)
        let _: EmptyResponse = try await request(stream.path("/answer"), method: "POST",
            body: Wire.encode(reply), query: stream.query)
    }

    func stop(_ stream: ChatStream, close: Bool = false) async throws {
        let _: EmptyResponse = try await request(stream.path(close ? "" : "/abort"),
            method: close ? "DELETE" : "POST", query: stream.query)
    }
}
