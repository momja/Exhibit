import SwiftUI

/// Extract one short, inert line. Neither a review token nor a signed control
/// belongs in a library row. Suppress stale values when the app is foregrounded.
struct LibrarySample: Equatable {
    let text: String
    let until: Date

    init?(_ value: HomeProjection) {
        guard value.status == .ready else { return nil }
        let items = (value.layouts["small"] ?? []).sorted { $0.number != nil && $1.number == nil }
        guard let line = items.compactMap(Self.summary).first else { return nil }
        text = line
        until = Date(epoch: min(value.staleAfter, value.validUntil))
    }

    private static func summary(_ item: HomeItem) -> String? {
        if let measurement = item.metricLabel { return measurement }
        if let row = item.rows?.first { return row.text }
        if let nested = item.children { return nested.compactMap(summary).first }
        return item.text
    }
}

struct LibraryRow: View {
    @Environment(LibrarySession.self) private var session
    let tool: Tool
    let sampleVersion: UUID?
    @State private var sample: LibrarySample?

    var body: some View {
        let home = session.home
        VStack(alignment: .leading, spacing: 6) {
            Text(verbatim: tool.title).font(.headline)
            if !tool.owned {
                Label("Shared with you", systemImage: "person.2").font(.caption).foregroundStyle(.mutedInk)
            }
            if tool.hasHomeWidget {
                Label {
                    if let sample, home?.hideDetails == false, sample.until > .now {
                        Text("Home Screen · \(sample.text)")
                            .lineLimit(2).privacySensitive()
                            .accessibilityLabel("Home Screen, \(sample.text)")
                    } else {
                        Text("Home Screen")
                    }
                } icon: {
                    Image(systemName: "rectangle.grid.2x2")
                }
                .font(.subheadline).foregroundStyle(.mutedInk)
            }
        }
        .padding(.vertical, 6)
        .task(id: sampleVersion) {
            guard sampleVersion != nil, let home else { return }
            sample = nil
            do {
                let result = try await home.sample(tool)
                try Task.checkCancellation()
                sample = result
            } catch MobileError.expired {
                session.handleExpiration(MobileError.expired, from: home.client)
            } catch { /* The title remains navigable for review and recovery. */ }
        }
    }
}
