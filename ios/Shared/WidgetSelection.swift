import AppIntents
import Foundation

struct ApprovedWidget: AppEntity {
    static let typeDisplayRepresentation: TypeDisplayRepresentation = "Jigsmith widget"
    static let defaultQuery = ApprovedQuery()
    let id: String
    var reconnect = false

    var code: String { id.prefix(8).uppercased() }

    var name: String {
        // SpringBoard gives the selected value very little space on iPad mini.
        reconnect ? String(localized: "Reconnect in Jigsmith") : code
    }

    var displayRepresentation: DisplayRepresentation {
        DisplayRepresentation(title: "\(name)")
    }
}

struct ApprovedQuery: EntityStringQuery {
    typealias Result = IntentItemCollection<ApprovedWidget>

    func entities(for identifiers: [String]) async throws -> [ApprovedWidget] {
        let entries = await options().items
        // Never fall through to another binding if this one was removed.
        return identifiers.compactMap { id in
            guard UUID(uuidString: id) != nil else { return nil }
            return entries.first { $0.id == id } ?? ApprovedWidget(id: id, reconnect: true)
        }
    }

    func entities(matching string: String) async throws -> Result { await options(matching: string) }
    func suggestedEntities() async throws -> Result { await options() }

    private func options(matching string: String = "") async -> Result {
        guard let service = try? WidgetService.current(), let catalog = try? await service.choices() else { return .empty }
        return Self.entries(catalog, in: service.enrollment, matching: string)
    }

    // SpringBoard can keep the entity's label on the back of an old
    // placement after sign-out. Only the live picker gets the tool title.
    static func entries(_ catalog: WidgetCatalog, in enrollment: Enrollment, matching search: String = "") -> Result {
        let sections = catalog.choices.compactMap { choice -> IntentItemSection<ApprovedWidget>? in
            let widget = ApprovedWidget(id: enrollment.placementID(for: choice.id))
            let showTitle = !catalog.hideDetails
            guard search.isEmpty || widget.name.localizedStandardContains(search) ||
                (showTitle && choice.title.localizedStandardContains(search)) else { return nil }
            if showTitle { return IntentItemSection("\(choice.title)", items: [widget]) }
            return IntentItemSection(items: [IntentItem(widget)])
        }
        return Result(sections: sections)
    }
}

struct WidgetSelection: WidgetConfigurationIntent {
    static let title: LocalizedStringResource = "Choose an artifact"
    static let description = IntentDescription("Select a widget you allowed on this device in Jigsmith.")

    @Parameter(title: "Artifact")
    var tool: ApprovedWidget?
}
