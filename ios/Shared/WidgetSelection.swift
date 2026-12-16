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
        let entries = try await suggestedEntities()
        // Never fall through to another binding if this one was removed.
        return identifiers.compactMap { id in
            guard UUID(uuidString: id) != nil else { return nil }
            return entries.first { $0.id == id } ?? ApprovedWidget(id: id, name: String(localized: "Reconnect in Exhibit"))
        }
    }

    func entities(matching string: String) async throws -> [ApprovedWidget] {
        try await suggestedEntities().filter { $0.name.localizedStandardContains(string) }
    }

    func suggestedEntities() async throws -> [ApprovedWidget] {
        guard let catalog = try? await WidgetService.current().choices() else { return [] }
        return Self.entries(catalog)
    }

    static func entries(_ catalog: WidgetCatalog) -> [ApprovedWidget] {
        let counts = Dictionary(grouping: catalog.choices, by: \.title)
        return catalog.choices.map { choice in
            let label = catalog.hideDetails ? String(localized: "Widget") : choice.title
            let suffix = catalog.hideDetails || counts[choice.title]?.count != 1 ? " · " + choice.shortID : ""
            return ApprovedWidget(id: choice.id, name: label + suffix)
        }
    }
}

struct WidgetSelection: WidgetConfigurationIntent {
    static let title: LocalizedStringResource = "Choose a tool"
    static let description = IntentDescription("Select a widget you allowed in Exhibit on this device.")

    @Parameter(title: "Tool")
    var tool: ApprovedWidget?
}
