import SwiftUI

struct ReviewAccess: View {
    @Environment(LibrarySession.self) private var session
    @Environment(\.dismiss) private var dismiss
    let review: WidgetReview
    enum Outcome { case approved, invalidated }
    let didFinish: (Outcome) -> Void
    @State private var invalidated: String?
    @State private var working = false
    @State private var problem: String?

    var body: some View {
        NavigationStack {
            Group {
                if let invalidated {
                    ContentUnavailableView {
                        Label("Review no longer valid", systemImage: "arrow.clockwise")
                    } description: {
                        Text(invalidated)
                    } actions: {
                        Button("Back to preview") { dismiss() }
                            .buttonStyle(.borderedProminent)
                    }
                    .accessibilityIdentifier("review-invalidated")
                } else {
                    rules
                }
            }
            .navigationTitle("Review access")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                if invalidated == nil {
                    ToolbarItem(placement: .cancellationAction) {
                        Button("Cancel") { dismiss() }.disabled(working)
                    }
                }
            }
            .interactiveDismissDisabled(working)
        }
    }

    private var rules: some View {
        List {
            Section {
                Text(verbatim: review.projection.title).font(.title2.bold())
                if let account = session.account {
                    Text(account.name)
                    if let server = session.accountServer {
                        Text(verbatim: server).font(.callout).foregroundStyle(.secondary)
                    }
                }
                if review.review.mode == "shared" {
                    Label("Everyone using this shared data can see changes you make.", systemImage: "person.2")
                        .font(.callout.bold())
                } else {
                    Text("Uses your own saved data for this tool.").font(.callout)
                }
            }
            Section("Visible or used to calculate the preview") {
                ForEach(review.review.access.reads, id: \.self) { rule in AccessRule(rule: rule) }
            }
            Section("Changes you can make") {
                if review.review.access.writes.isEmpty { Text("None. This widget is read-only.") }
                ForEach(review.review.access.writes, id: \.self) { rule in AccessRule(rule: rule) }
            }
            Section("On this device") {
                Text("iOS can show widgets while locked, in StandBy and in other system views. Exhibit marks your data as private and requires authentication for changes. Hide all widget details in Settings for more privacy.")
                Text("Allowing this widget doesn’t add a placement, run an agent or connect an external service.")
            }.font(.callout)
            if let problem { Text(problem).font(.callout).accessibilityIdentifier("approval-error") }
            Section {
                Button {
                    Task { await approve() }
                } label: {
                    if working { ProgressView("Allowing widget") }
                    else { Text("Allow on this device").fontWeight(.semibold) }
                }
                .accessibilityIdentifier("allow-widget")
                .disabled(working)
            }
        }
    }

    private func approve() async {
        guard let home = session.home, invalidated == nil, !working else { return }
        working = true
        defer { working = false }
        do {
            try await home.approve(review)
            guard session.home === home else { return }
            didFinish(.approved)
            dismiss()
        } catch {
            guard session.home === home else { return }
            switch error as? MobileError {
            case .expired: session.handleExpiration(error, from: home.client)
            case .review, .missing, .denied:
                // The rejected rules must never become approvable again.
                // Refresh behind the sheet and require a new explicit review.
                invalidated = error.localizedDescription
                didFinish(.invalidated)
            default: problem = error.localizedDescription
            }
        }
    }
}

/// The server supplies the precise canonical selector and operation. Summarize
/// common fields, preserving the complete rule for review even on newer servers.
struct AccessRule: View {
    let rule: String

    nonisolated static func split(_ rule: String) -> (String, String) {
        let separators = [" = {", " · {"].compactMap { rule.range(of: $0) }
        guard let first = separators.min(by: { $0.lowerBound < $1.lowerBound }) else { return (rule, "") }
        return (String(rule[..<first.lowerBound]), String(rule[rule.index(before: first.upperBound)...]))
    }

    struct Selection: Decodable {
        // Preserve the difference between a literal string and a number or
        // boolean. Quote strings so an embedded separator stays part of it.
        private struct Constant: Decodable {
            let text: String

            init(from decoder: Decoder) throws {
                let value = try decoder.singleValueContainer()
                if let string = try? value.decode(String.self) { text = string.debugDescription }
                else if let flag = try? value.decode(Bool.self) { text = String(flag) }
                else { text = try String(value.decode(Int.self)) }
            }
        }

        let key: String?
        let path: [String]?
        let field: String?
        let target: String?
        let min: Int?
        let max: Int?
        let limitBy: String?
        let derive: String?
        let left: String?
        let right: String?
        let limit: Int?
        private let `where`: [String: Constant]?
        private let entry: [String: Constant]?

        var location: String {
            let components = [key] + (path ?? []).map { $0 == "$day" ? String(localized: "Today") : $0 }
            return (components + [field, target, derive, left, right]).compactMap { $0 }.joined(separator: " › ")
        }

        var filter: String? { describe(self.where) }
        var addedFields: String? { describe(entry) }

        private func describe(_ fields: [String: Constant]?) -> String? {
            fields?.sorted { $0.key < $1.key }
                .map { "\($0.key) = \($0.value.text)" }.joined(separator: ", ")
        }
    }

    var body: some View {
        let (title, raw) = Self.split(rule)
        let spec = try? JSONDecoder().decode(Selection.self, from: Data(raw.utf8))
        DisclosureGroup {
            Text(verbatim: rule).font(.caption.monospaced()).textSelection(.enabled)
        } label: {
            VStack(alignment: .leading, spacing: 4) {
                Text(verbatim: title).font(.subheadline.weight(.semibold))
                if let spec {
                    if !spec.location.isEmpty {
                        Text(verbatim: spec.location).font(.caption).foregroundStyle(.secondary)
                    }
                    if let filter = spec.filter { Text("Matches \(filter)").font(.caption) }
                    if let fields = spec.addedFields {
                        Text("Adds \(fields)").font(.caption)
                        if let limit = spec.limit { Text("Entry limit · \(limit)").font(.caption) }
                    }
                    if let limit = spec.limitBy {
                        Text("Cannot exceed the value of “\(limit)”.").font(.caption)
                    }
                    if let min = spec.min, let max = spec.max {
                        Text("Range \(min) to \(max)").font(.caption)
                    }
                }
            }
        }
    }
}
