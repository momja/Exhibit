import Foundation
import XCTest
@testable import Exhibit

final class AuthoringTests: XCTestCase {
    func testProtectedDraftCannotCrossEnrollmentOrResurrectAfterSignOut() throws {
        let temp = URL.temporaryDirectory.appending(component: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: temp) }
        let shared = temp.appending(component: "shared")
        let root = temp.appending(component: "private")
        let vault = try DeviceVault(directory: shared)
        func enroll() throws -> AuthorDrafts {
            let account = Enrollment(generation: UUID(), address: "https://example.test", device: "same")
            try JSONEncoder().encode(SharedDocument(enrollment: account))
                .write(to: shared.appending(component: "account.json"))
            return AuthorDrafts(DeviceClient(enrollment: account, audience: .app, vault: vault),
                                key: "chat/create", root: root)
        }
        let first = try enroll()
        let request = ChatRequest(message: "An unfinished message")
        try first.save(ChatDraft(message: request.message, submitted: request))
        let draft = try XCTUnwrap(first.load(ChatDraft.self))
        XCTAssertEqual(draft.message, request.message)
        XCTAssertEqual(draft.submitted?.requestId, request.requestId)
        XCTAssertEqual(try root.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup, true)
        let second = try enroll()
        XCTAssertNil(try second.load(ChatDraft.self))
        AuthorDrafts.purge(root: root)
        XCTAssertThrowsError(try first.save(draft))
        XCTAssertThrowsError(try first.load(ChatDraft.self))
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: root.path), [])
    }

    func testLateDeliveryDoesNotClearNewerInput() {
        let sent = ChatRequest(message: "First")
        var draft = ChatDraft(message: "Second", submitted: sent)
        draft.acknowledge("other")
        XCTAssertEqual(draft.submitted?.requestId, sent.requestId)
        draft.acknowledge(sent.requestId)
        XCTAssertNil(draft.submitted)
        XCTAssertEqual(draft.message, "Second")
        draft.submitted = ChatRequest(message: "Second")
        let id = draft.submitted!.requestId
        draft.acknowledge(id)
        XCTAssertEqual(draft.message, "")
    }

    func testForegroundStreamAndConditionalEdits() throws {
        let raw = #"{"session_id":"s1","stream_id":"8794e520-a651-4784-84d1-251161eeb168","artifact_id":"reading","revision":1,"phase":"working","last_request":"","saved":1,"home_saved":1,"messages":[]}"#
        let update = try Wire.decode(ChatUpdate.self, from: Data(raw.utf8)).checked()
        let stream = ChatStream(update)
        XCTAssertTrue(update.running)
        XCTAssertEqual(try stream.path("/events"), "/sessions/s1/events")
        XCTAssertThrowsError(try update.checked(for: stream, tool: Tool(id: "other", title: "", role: "owner", hasHomeWidget: false)))
        for invalid in ["..", "x?y", "secret/"] {
            let data = Data(raw.replacingOccurrences(of: "s1", with: invalid).utf8)
            XCTAssertThrowsError(try Wire.decode(ChatUpdate.self, from: data).checked())
        }
        let other = Data(raw.replacingOccurrences(of: "s1", with: "s2").utf8)
        XCTAssertThrowsError(try Wire.decode(ChatUpdate.self, from: other).checked(for: stream))
        let current = HomeDocument(body: "{}", homeWidgetRevision: "w", sourceRevision: "s", headSeq: 3, compatible: false)
        let data = try Wire.encode(HomeEdit("draft", over: current))
        let edit = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        XCTAssertEqual(edit["expected_source_revision"] as? String, "s")
        XCTAssertEqual(edit["expected_home_widget_revision"] as? String, "w")
        XCTAssertEqual(edit["confirm_source"] as? Bool, false)
    }
}
