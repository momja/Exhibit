import SwiftUI

/// A preview has no action references. Only an approved projection matching
/// the data on screen can supply choices. Keep sizes separate because a list
/// can have a different selector and different row permissions in each one.
struct WidgetChange: Identifiable, Equatable {
    let label: String
    let claim: ActionClaim
    var id: String { claim.reference }

    static func choices(in record: WidgetRecord, matching freshness: String,
                        at now: Date, zone: String) -> [HomeSize: [Self]] {
        guard record.status == nil, now >= record.retryAfter,
              let value = record.confirmed(at: now, zone: zone),
              value.status == .ready, value.freshness == freshness, now.seconds < value.staleAfter
        else { return [:] }
        var choices = [HomeSize: [Self]]()
        for size in HomeSize.allCases {
            let changes = controls(in: value, size: size, now: now)
            if !changes.isEmpty { choices[size] = changes }
        }
        return choices
    }

    private static func controls(in value: HomeProjection, size: HomeSize, now: Date) -> [Self] {
        var result = [Self]()
        var seen = Set<String>()
        func add(_ control: HomeControl?, row: String? = nil) {
            guard let control, let claim = ActionClaim(control, on: value),
                  claim.expires > now.seconds, seen.insert(claim.reference).inserted else { return }
            let label: String
            if let row, let checked = control.checked {
                label = checked ? String(localized: "Uncheck “\(row)”") : String(localized: "Mark “\(row)” as complete")
            } else {
                label = control.label
            }
            result.append(Self(label: label, claim: claim))
        }
        func visit(_ item: HomeItem) {
            switch item.kind {
            case .button, .toggle: add(item.control)
            case .list:
                for row in item.rows ?? [] { add(row.control, row: row.text) }
            case .stack:
                for child in item.children ?? [] { visit(child) }
            default: break
            }
        }
        for item in value.layouts[size.rawValue] ?? [] { visit(item) }
        return result
    }
}

/// SpringBoard can only navigate here. Choose and confirm a change in the
/// unlocked app, independently of the tappable, non-saving preview below.
struct WidgetControls: View {
    let home: HomeManager
    let binding: HomeBinding
    let freshness: String
    @Binding var size: HomeSize
    let save: (WidgetChange) -> Void
    @State private var options = [HomeSize: [WidgetChange]]()
    @State private var selection: WidgetChange?

    private var sizes: [HomeSize] { HomeSize.allCases.filter { options[$0] != nil } }
    private var showSizes: Bool { sizes.contains { options[$0] != options[size] } }

    var body: some View {
        Section("Widget controls") {
            if options.isEmpty {
                Text("No changes available. Refresh the widget or open the artifact in your browser.")
            } else {
                if binding.mode == "shared" {
                    Text("Everyone who shares this data can see your changes.")
                }
                if showSizes {
                    Picker("Controls for", selection: $size) {
                        ForEach(sizes, id: \.self) { Text($0.label).tag($0) }
                    }
                }
                ForEach(options[size] ?? []) { change in
                    Button { selection = change } label: { Text(verbatim: change.label) }
                        .accessibilityHint("Review this change before saving.")
                }
            }
        }
        .task(id: home.sampleVersion) {
            options = home.changes(for: binding, matching: freshness)
            if options[size] == nil, let first = sizes.first { size = first }
        }
        .alert(Text(verbatim: selection?.label ?? ""), isPresented: confirming, presenting: selection) { change in
            Button("Save change") { save(change) }
            Button("Cancel", role: .cancel) {}
        } message: { _ in
            if binding.mode == "shared" {
                Text("Everyone who shares this data can see your changes.")
            } else {
                Text("This changes your saved data in the artifact and its widgets.")
            }
        }
    }

    private var confirming: Binding<Bool> {
        Binding(get: { selection != nil }, set: { if !$0 { selection = nil } })
    }
}
