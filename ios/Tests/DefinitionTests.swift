import XCTest
@testable import Jigsmith

final class DefinitionTests: XCTestCase {
    private func version(_ n: Int, _ body: String, _ source: String = "same", compatible: Bool = true) -> HomeDocument {
        HomeDocument(body: body, homeWidgetRevision: "\(n)", sourceRevision: source, headSeq: n, compatible: compatible)
    }

    func testResumingDraftRequiresReviewAcrossSourceChanges() {
        let first = version(1, "first")
        var edit = DefinitionDraft(base: first, text: "unsaved")
        XCTAssertTrue(edit.changed)
        let second = version(2, "second")
        XCTAssertTrue(edit.conflicts(with: second))
        edit.keepDraft(over: second)
        XCTAssertFalse(edit.requiresCheck)
        XCTAssertEqual(edit.text, "unsaved")
        let third = version(2, "second", "different")
        XCTAssertTrue(edit.conflicts(with: third))
        edit.keepDraft(over: third)
        XCTAssertTrue(edit.requiresCheck)
        XCTAssertFalse(edit.conflicts(with: third))
        XCTAssertEqual(edit.text, "unsaved")
    }

    func testWidgetOnlyRestoreNeedsSameCompatibleSourceAndDefinition() {
        let previous = version(1, "earlier")
        XCTAssertTrue(VersionPair(now: version(2, ""), past: previous).canReplaceWidget)
        XCTAssertFalse(VersionPair(now: version(2, "later", "new-source"), past: previous).canReplaceWidget)
        XCTAssertFalse(VersionPair(now: version(2, "later", compatible: false), past: previous).canReplaceWidget)
        XCTAssertFalse(VersionPair(now: version(2, "later"), past: version(1, "")).canReplaceWidget)
        XCTAssertFalse(VersionPair(now: version(2, "earlier"), past: previous).canReplaceWidget)
    }

    func testRestoringUncheckedJSONKeepsItsExactTextUntilValidated() throws {
        let raw = #"{"title":"first","title":"second","components":{}}"#
        let base = version(1, #"{"title":"first","components":{}}"#)
        let draft = DefinitionDraft(base: base, text: raw)
        let restored = try JSONDecoder().decode(DefinitionDraft.self, from: JSONEncoder().encode(draft))
        XCTAssertNil(restored.resumedFields)
        XCTAssertEqual(restored.text, raw)
        let checked = DefinitionDraft(base: base, text: #"{"title":"edited","components":{}}"#,
                                      hasAppearanceFields: true)
        let fields = try XCTUnwrap(checked.resumedFields)
        XCTAssertEqual(fields[try XCTUnwrap(fields.fields.first)], "edited")
    }

    func testAppearanceEditsLeaveOtherFieldsAndActionsAlone() throws {
        let original = #"{"schema":1,"title":"Daily","components":{"show":{"kind":"text","label":"Goal"},"line":{"kind":"chart","style":"bar"},"go":{"kind":"button","label":"Untrusted","action":"add"}},"actions":{"add":{"op":"increment","by":2}}}"#
        var fields = try XCTUnwrap(DesignFields(original))
        XCTAssertFalse(fields.fields.contains { $0.component == "go" })
        for field in fields.fields {
            if field.component == "line" { fields[field] = "line" }
            if field.component == "show" { fields[field] = "Title with \"quotes\"" }
        }
        let data = try fields.encoded()
        let result = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(data.utf8)) as? [String: Any])
        let actions = try XCTUnwrap(result["actions"] as? [String: [String: Any]])
        XCTAssertEqual(actions["add"]?["by"] as? Int, 2)
        let components = try XCTUnwrap(result["components"] as? [String: [String: String]])
        XCTAssertEqual(components["line"]?["style"], "line")
        XCTAssertEqual(components["show"]?["label"], "Title with \"quotes\"")
        XCTAssertEqual(components["go"]?["action"], "add")
    }

    func testReviewCannotBeTruncatedByDelimiterInValue() {
        let raw = #"{"entry":{"memo":" = { · {value}}"}}"#
        for prefix in ["Show key = ", "+5 amount · "] {
            let (title, body) = AccessRule.split(prefix + raw)
            XCTAssertEqual(title, String(prefix.dropLast(3)))
            XCTAssertEqual(body, raw)
        }
    }

    func testReviewShowsTheActualRecordFilterAndAppendConstants() throws {
        func details(_ raw: String) throws -> AccessRule.Selection {
            try JSONDecoder().decode(AccessRule.Selection.self, from: Data(raw.utf8))
        }
        let selection = try details(#"{"key":"shelf","path":["books"],"field":"read","where":{"status":"reading","current":true}}"#)
        XCTAssertEqual(selection.location, "shelf › books › read")
        XCTAssertEqual(selection.filter, #"current = true, status = "reading""#)
        XCTAssertNil(selection.addedFields)

        let append = try details(#"{"op":"append","target":"events","entry":{"label":"true, x = 3","amount":5},"limit":40}"#)
        XCTAssertEqual(append.addedFields, #"amount = 5, label = "true, x = 3""#)
        XCTAssertEqual(append.limit, 40)
        XCTAssertNil(append.filter)
        XCTAssertThrowsError(try details(#"{"where":{"future":{"unknown":1}}}"#))
    }
}
