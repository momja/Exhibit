import Foundation
import Observation

/// Only build controls from a document the server has validated. Raw edits
/// stay byte-for-byte intact until that check (including duplicate JSON keys).
struct DesignFields {
    struct Field: Identifiable {
        let component: String?
        let key: String
        let name: String
        var choices: [String] = []
        var id: String { (component ?? "") + "/" + key }
    }

    static func styleName(_ value: String) -> String {
        switch value {
        case "bar": String(localized: "Bar")
        case "line": String(localized: "Line")
        case "ring": String(localized: "Ring")
        default: value
        }
    }

    private var object: [String: Any]
    let fields: [Field]

    init?(_ validated: String) {
        guard let doc = try? JSONSerialization.jsonObject(with: Data(validated.utf8)) as? [String: Any],
              let components = doc["components"] as? [String: [String: Any]] else { return nil }
        object = doc
        var result = [
            Field(component: nil, key: "title", name: String(localized: "Widget title")),
            Field(component: nil, key: "empty", name: String(localized: "Empty message"))
        ]
        let counts = Dictionary(grouping: components.values, by: { $0["kind"] as? String }).mapValues(\.count)
        for id in components.keys.sorted() {
            guard let block = components[id], let kind = block["kind"] as? String else { continue }
            if kind == "text" && block["label"] != nil {
                let name = counts[kind] == 1 ? String(localized: "Label") : String(localized: "Label · \(id)")
                result.append(Field(component: id, key: "label", name: name))
            } else if kind == "chart" || kind == "progress" {
                let choices = kind == "chart" ? ["bar", "line"] : ["bar", "ring"]
                let title = kind == "chart" ? String(localized: "Chart style") : String(localized: "Progress style")
                let name = counts[kind] == 1 ? title : "\(title) · \(id)"
                result.append(Field(component: id, key: "style", name: name, choices: choices))
            }
        }
        fields = result
    }

    subscript(field: Field) -> String {
        get {
            if let id = field.component {
                let blocks = object["components"] as? [String: [String: Any]]
                return blocks?[id]?[field.key] as? String ?? field.choices.first ?? ""
            }
            return object[field.key] as? String ?? ""
        }
        set {
            if let id = field.component {
                var blocks = object["components"] as? [String: [String: Any]]
                blocks?[id]?[field.key] = newValue
                object["components"] = blocks
            } else {
                object[field.key] = newValue
            }
        }
    }

    func encoded() throws -> String {
        let bytes = try JSONSerialization.data(withJSONObject: object, options: [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes])
        return String(decoding: bytes, as: UTF8.self)
    }
}

struct DefinitionDraft: Codable {
    var base: HomeDocument
    var text: String
    var requiresCheck = false
    // Older drafts and raw text may contain duplicate keys. Don't parse and
    // re-encode them as appearance fields before explicit server validation.
    var hasAppearanceFields: Bool?

    var resumedFields: DesignFields? {
        hasAppearanceFields == true || !changed ? DesignFields(text) : nil
    }

    var changed: Bool { text != base.body || requiresCheck }

    func conflicts(with other: HomeDocument) -> Bool {
        base.homeWidgetRevision != other.homeWidgetRevision || base.sourceRevision != other.sourceRevision
    }

    mutating func keepDraft(over other: HomeDocument) {
        requiresCheck = requiresCheck || base.sourceRevision != other.sourceRevision
        base = other
    }
}

@Observable @MainActor
final class DefinitionEditor {
    let tool: Tool
    private let client: DeviceClient
    private let library: LibrarySession
    private let file: AuthorDrafts
    private(set) var draft: DefinitionDraft?
    private(set) var newer: HomeDocument?
    private(set) var fields: DesignFields?
    private(set) var preview: HomePreview?
    private(set) var starters = [Starter]()
    private(set) var working = false
    private(set) var problem: String?
    private(set) var complete = false
    @ObservationIgnored private var writer: Task<Void, Never>?

    init(_ tool: Tool, client: DeviceClient, library: LibrarySession) {
        self.tool = tool
        self.client = client
        self.library = library
        file = AuthorDrafts(client, key: "definition/" + tool.id)
    }

    var text: String { draft?.text ?? "" }
    var needsConfirmation: Bool { draft?.base.compatible == false || draft?.requiresCheck == true }
    var canSave: Bool {
        !working && newer == nil && preview != nil && (draft?.changed == true || needsConfirmation)
    }

    func load() async {
        await run {
            let latest = try await client.document(tool)
            if draft == nil { draft = try file.load(DefinitionDraft.self) }
            if let draft, draft.changed, draft.text != latest.body {
                // An unsent draft stays local until the user asks to preview it.
                fields = draft.resumedFields
                if draft.conflicts(with: latest) { newer = latest }
            } else { reset(to: latest) }
            if latest.body.isEmpty { starters = try await client.designs() }
            if draft?.changed == false, !text.isEmpty { try await validate() }
        }
    }

    func change(_ field: DesignFields.Field, to value: String) {
        guard !working, var design = fields else { return }
        design[field] = value
        do {
            replace(with: try design.encoded())
            draft?.hasAppearanceFields = true
            fields = design
        } catch { report(error) }
    }

    func replace(with text: String) {
        guard !working, var edit = draft, edit.text != text else { return }
        edit.text = text
        edit.hasAppearanceFields = nil
        draft = edit
        fields = nil
        preview = nil
        problem = nil
        writer?.cancel()
        writer = Task {
            try? await Task.sleep(for: .milliseconds(250))
            if !Task.isCancelled { persist() }
        }
    }

    func persist() {
        writer?.cancel()
        guard !complete, let draft else { return }
        if !draft.changed { file.remove(); return }
        do { try file.save(draft) }
        catch { problem = String(localized: "Unlock this device to save the draft locally.") }
    }

    func reset(to doc: HomeDocument) {
        draft = DefinitionDraft(base: doc, text: doc.body)
        fields = DesignFields(doc.body)
        preview = nil
        newer = nil
        problem = nil
        persist()
    }

    func keepDraft() {
        guard let newer else { return }
        draft?.keepDraft(over: newer)
        self.newer = nil
        preview = nil
        problem = nil
        persist()
    }

    func check() async {
        await run { try await validate() }
    }

    private func validate() async throws {
        guard let draft else { return }
        do {
            preview = try await client.preview(tool, edit: HomeEdit(draft.text, over: draft.base))
            fields = DesignFields(draft.text)
            self.draft?.hasAppearanceFields = fields != nil
        } catch {
            preview = nil
            throw error
        }
    }

    func simulate(_ tap: PreviewTap) async throws -> HomeProjection {
        guard let draft, preview?.projection.freshness == tap.freshness else { throw MobileError.conflict }
        return try await client.preview(tool, edit: HomeEdit(draft.text, over: draft.base), tap: tap).projection
    }

    func save(remove: Bool = false, confirmed: Bool = false) async {
        guard let draft, newer == nil, remove || (canSave && (!needsConfirmation || confirmed)) else { return }
        await run {
            let edit = HomeEdit(remove ? "" : draft.text, over: draft.base, confirm: confirmed)
            _ = try await client.change(tool, edit: edit, removing: remove)
            writer?.cancel()
            file.remove()
            self.draft = nil
            await library.didEdit(tool.id, using: client)
            complete = true
        }
    }

    private func run(_ work: () async throws -> Void) async {
        guard !working else { return }
        working = true
        defer { working = false }
        problem = nil
        do { try await work() }
        catch {
            if error as? MobileError == .conflict {
                preview = nil
                do { newer = try await client.document(tool) }
                catch { report(error); return }
            }
            report(error)
        }
    }

    private func report(_ error: Error) {
        if error is CancellationError { return }
        if error as? MobileError == .expired, library.client?.enrollment == client.enrollment { library.handle(error) }
        problem = error.localizedDescription
    }
}
