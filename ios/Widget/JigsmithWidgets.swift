import SwiftUI
import WidgetKit

struct JigsmithProvider: AppIntentTimelineProvider {
    func placeholder(in context: Context) -> WidgetEntry { WidgetEntry(.sample) }

    func snapshot(for configuration: WidgetSelection, in context: Context) async -> WidgetEntry {
        WidgetEntry(.sample)
    }

    func timeline(for configuration: WidgetSelection, in context: Context) async -> Timeline<WidgetEntry> {
        let plan = await WidgetSchedule.load(configuration.tool?.id)
        return Timeline(entries: plan.entries, policy: plan.reload.map(TimelineReloadPolicy.after) ?? .never)
    }
}

private struct JigsmithWidgetView: View {
    let entry: WidgetEntry
    @Environment(\.widgetFamily) private var family
    @Environment(\.showsWidgetContainerBackground) private var showsBackground
    @Environment(\.widgetRenderingMode) private var mode

    private var size: HomeSize {
        #if compiler(>=6.4)
        if #available(iOS 27, *), family == .systemExtraLargePortrait { return .extraLarge }
        #endif
        return switch family {
        case .systemMedium: .medium
        case .systemLarge: .large
        case .systemExtraLarge: .extraLarge
        default: .small
        }
    }

    private var route: JigsmithRoute { entry.binding.map(JigsmithHome.route) ?? .setup }

    var body: some View {
        content
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .leading)
            .foregroundStyle(mode == .fullColor && showsBackground ? Color.ink : Color.primary)
            .containerBackground(.paper, for: .widget)
            .widgetURL(route.url)
    }

    @ViewBuilder private var content: some View {
        switch entry.display {
        case .sample:
            HomeExample(size: size)
        case .choose:
            hint("Choose an artifact", message: "Allow one in Jigsmith, then use Edit Widget.")
        case .reconnect:
            hint("Open Jigsmith", message: "Reconnect or review this widget.")
        case .hidden:
            hint("Details hidden", message: "Open Jigsmith to view this artifact.")
        case .unavailable:
            hint("No recent data", message: "Open Jigsmith to refresh.")
        case .newDay(let zone):
            hint("\(entry.date, style: .date)", message: "Open Jigsmith to load today’s data.")
                .environment(\.timeZone, zone)
        case .value(let value, let notice, let stale):
            HomePanel(value: value, size: size, binding: entry.binding, notice: notice, stale: stale)
                .privacySensitive()
        }
    }

    private func hint(_ title: LocalizedStringKey, message: LocalizedStringKey) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            WidgetMark(side: 22)
            Text(title).font(.headline).lineLimit(2)
            Text(message).font(.caption).lineLimit(4)
                .foregroundStyle(mode == .fullColor && showsBackground ? Color.mutedInk : Color.primary)
        }
        .minimumScaleFactor(0.8)
    }
}

@main
struct JigsmithWidgets: Widget {
    private var families: [WidgetFamily] {
        var sizes: [WidgetFamily] = [.systemSmall, .systemMedium, .systemLarge, .systemExtraLarge]
        #if compiler(>=6.4)
        if #available(iOS 27, *) { sizes.append(.systemExtraLargePortrait) }
        #endif
        return sizes
    }

    var body: some WidgetConfiguration {
        AppIntentConfiguration(kind: JigsmithHome.kind, intent: WidgetSelection.self,
                               provider: JigsmithProvider()) { entry in
            JigsmithWidgetView(entry: entry)
        }
        .configurationDisplayName("Jigsmith")
        .description("See and update an artifact you choose in Jigsmith.")
        .supportedFamilies(families)
    }
}
