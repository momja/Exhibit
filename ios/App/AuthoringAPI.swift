import Foundation

struct Starter: Decodable, Identifiable, Sendable {
    let kind: String
    let title: String
    let summary: String
    let goal: Int?
    let styles: [String]
    let body: String
    var id: String { kind }
}

struct StarterOptions: Encodable, Sendable {
    let kind: String
    var title: String
    var goal: Int?
    var style: String?

    init(_ design: Starter) {
        kind = design.kind
        title = design.title
        goal = design.goal
        style = design.styles.first
    }
}

struct HomeDocument: Codable, Sendable, Equatable {
    let body: String
    let homeWidgetRevision: String
    let sourceRevision: String
    let headSeq: Int
    let compatible: Bool
}

struct HomeEdit: Encodable, Sendable {
    let body: String
    let expectedHomeWidgetRevision: String
    let expectedSourceRevision: String
    var confirmSource: Bool

    init(_ body: String, over current: HomeDocument, confirm: Bool = false) {
        self.body = body
        expectedHomeWidgetRevision = current.homeWidgetRevision
        expectedSourceRevision = current.sourceRevision
        confirmSource = confirm
    }
}

struct HomePreview: Decodable, Sendable {
    let projection: HomeProjection
    let access: WidgetReview.Details.Access
}

struct ToolVersion: Decodable, Identifiable, Sendable {
    let seq: Int
    let origin: String
    let message: String
    let homeWidgetRevision: String
    let current: Bool
    let hasState: Bool
    let createdAt: String
    var id: Int { seq }
}

struct Conversation: Decodable, Sendable, Identifiable {
    let sessionId: String
    let title: String
    let versionSeq: Int
    let resumable: Bool
    var id: String { sessionId }
}

extension Tool {
    var owned: Bool { role == "owner" }

    func path(_ resource: String) throws -> String {
        guard owned, Origin.isIdentifier(id) else { throw MobileError.denied }
        return "/library/" + id + "/" + resource
    }
}

extension DeviceClient {
    func designs() async throws -> [Starter] {
        struct Response: Decodable { let templates: [Starter] }
        let response: Response = try await request("/templates", limit: 1024 * 1024)
        return response.templates
    }

    func create(_ options: StarterOptions) async throws -> Tool {
        struct Response: Decodable { let tool: Tool }
        let response: Response = try await request("/templates", method: "POST", body: Wire.encode(options))
        guard response.tool.owned, response.tool.hasHomeWidget, Origin.isIdentifier(response.tool.id)
        else { throw MobileError.incompatible }
        return response.tool
    }

    func document(_ tool: Tool, version: Int? = nil) async throws -> HomeDocument {
        let query = version.map { ["version": String($0)] } ?? [:]
        return try await request(tool.path("home-widget"), query: query, limit: 512 * 1024)
    }

    func preview(_ tool: Tool, edit: HomeEdit, tap: PreviewTap? = nil) async throws -> HomePreview {
        try await request(tool.path("home-widget/preview"), method: "POST",
                          body: Wire.encode(edit), query: PreviewTap.query(tap))
    }

    func change(_ tool: Tool, edit: HomeEdit, removing: Bool = false) async throws -> HomeDocument {
        try await request(tool.path("home-widget"), method: removing ? "DELETE" : "PUT",
                          body: Wire.encode(edit), limit: 512 * 1024)
    }

    func history(_ tool: Tool) async throws -> [ToolVersion] {
        struct Response: Decodable { let versions: [ToolVersion] }
        let response: Response = try await request(tool.path("versions"), limit: 4 * 1024 * 1024)
        return response.versions
    }

    func restore(_ tool: Tool, to version: Int, comparing head: Int) async throws {
        let _: ToolVersion = try await request(tool.path("versions/\(version)/restore"),
            method: "POST", query: ["expected_head": String(head)])
    }

    func conversations(_ tool: Tool) async throws -> [Conversation] {
        struct Response: Decodable { let transcripts: [Conversation]? }
        let response: Response = try await request(tool.path("transcripts"), limit: 2 * 1024 * 1024)
        return (response.transcripts ?? []).filter { Origin.isIdentifier($0.id) }
    }

    func transcript(_ conversation: Conversation, tool: Tool) async throws -> [ChatLine] {
        struct Response: Decodable { let messages: [ChatLine]? }
        guard Origin.isIdentifier(conversation.id) else { throw MobileError.incompatible }
        let response: Response = try await request(tool.path("transcripts/" + conversation.id), limit: 4 * 1024 * 1024)
        return response.messages ?? []
    }
}
