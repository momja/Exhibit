import AppIntents
import Foundation

struct ApprovedWidget: AppEntity {
    static let typeDisplayRepresentation: TypeDisplayRepresentation = "Exhibit widget"
    static let defaultQuery = ApprovedQuery()
    let id: String
    let name: String

    var displayRepresentation: DisplayRepresentation {
        DisplayRepresentation(title: "\(name)")
    }
}

struct ApprovedQuery: EntityStringQuery {
    func entities(for identifiers: [String]) async throws -> [ApprovedWidget] {
        try await suggestedEntities().filter { identifiers.contains($0.id) }
    }

    func entities(matching string: String) async throws -> [ApprovedWidget] {
        try await suggestedEntities().filter { $0.name.localizedStandardContains(string) }
    }

    func suggestedEntities() async throws -> [ApprovedWidget] { [] }
}

struct WidgetSelection: WidgetConfigurationIntent {
    static let title: LocalizedStringResource = "Choose a tool"
    static let description = IntentDescription("Select a widget you allowed in Exhibit on this device.")

    @Parameter(title: "Tool")
    var tool: ApprovedWidget?
}
