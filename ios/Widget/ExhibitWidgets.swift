import SwiftUI
import WidgetKit

struct WidgetEntry: TimelineEntry {
    let date: Date
    let preview: Bool
}

struct ExhibitProvider: AppIntentTimelineProvider {
    func placeholder(in context: Context) -> WidgetEntry {
        WidgetEntry(date: .now, preview: true)
    }

    func snapshot(for configuration: WidgetSelection, in context: Context) async -> WidgetEntry {
        WidgetEntry(date: .now, preview: context.isPreview)
    }

    func timeline(for configuration: WidgetSelection, in context: Context) async -> Timeline<WidgetEntry> {
        Timeline(entries: [WidgetEntry(date: .now, preview: false)], policy: .never)
    }
}

@main
struct ExhibitWidgets: Widget {
    var body: some WidgetConfiguration {
        AppIntentConfiguration(kind: "com.momja.Exhibit.home", intent: WidgetSelection.self,
                               provider: ExhibitProvider()) { entry in
            VStack(alignment: .leading, spacing: 8) {
                Image(.exhibitLogo).resizable().scaledToFit()
                    .frame(width: 32, height: 32).accessibilityHidden(true)
                Text("Exhibit").font(.headline)
                Text(entry.preview ? "Your tools at a glance" : "Choose a tool in Edit Widget")
                    .font(.caption).foregroundStyle(.mutedInk)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .foregroundStyle(.ink)
            .containerBackground(.paper, for: .widget)
            .widgetURL(ExhibitRoute.setup.url)
        }
        .configurationDisplayName("Exhibit")
        .description("See and update a tool you choose in Exhibit.")
        .supportedFamilies([.systemSmall, .systemMedium, .systemLarge, .systemExtraLarge])
    }
}
