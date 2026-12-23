import AppIntents
import Foundation
import WidgetKit
import UIKit

enum JigsmithHome {
    static let kind = "com.momja.Jigsmith.home"

    static func reload() {
        WidgetCenter.shared.reloadTimelines(ofKind: kind)
    }

    // SpringBoard can activate a neighboring control with VoiceOver on 27.2.
    // Never trust even a previously archived button in this mode. The native
    // tool offers the same approved choices with an explicit confirmation.
    @MainActor static var useAppControls: Bool { UIAccessibility.isVoiceOverRunning }

    @MainActor static func route(_ id: String) -> JigsmithRoute {
        .binding(id, useAppControls ? .tool : .browser)
    }

    static func perform(_ op: HomeOperation, binding: String, action: String) async {
        guard !(await useAppControls) else { reload(); return }
        guard UUID(uuidString: binding) != nil, let claim = ActionClaim.decode(action, as: op),
              let service = try? WidgetService.current() else { return }
        await service.perform(claim, on: binding)
        // The tapped instance reloads automatically. Other instances can
        // show the same binding and must read the new protected record too.
        reload()
    }
}

struct AddWidgetValue: AppIntent {
    static let title: LocalizedStringResource = "Adjust value"
    static let isDiscoverable = false
    static let openAppWhenRun = false
    static let authenticationPolicy: IntentAuthenticationPolicy = .requiresLocalDeviceAuthentication

    @Parameter(title: "Widget") var binding: String
    @Parameter(title: "Action") var action: String

    init() {}
    init(_ id: String, _ claim: ActionClaim) {
        binding = id
        action = claim.encoded
    }

    func perform() async throws -> some IntentResult {
        await JigsmithHome.perform(.increment, binding: binding, action: action)
        return .result()
    }
}

struct RecordWidgetEvent: AppIntent {
    static let title: LocalizedStringResource = "Add entry"
    static let isDiscoverable = false
    static let openAppWhenRun = false
    static let authenticationPolicy: IntentAuthenticationPolicy = .requiresLocalDeviceAuthentication

    @Parameter(title: "Widget") var binding: String
    @Parameter(title: "Action") var action: String

    init() {}
    init(_ id: String, _ claim: ActionClaim) {
        binding = id
        action = claim.encoded
    }

    func perform() async throws -> some IntentResult {
        await JigsmithHome.perform(.append, binding: binding, action: action)
        return .result()
    }
}

struct SetWidgetFlag: AppIntent {
    static let title: LocalizedStringResource = "Update item"
    static let isDiscoverable = false
    static let openAppWhenRun = false
    static let authenticationPolicy: IntentAuthenticationPolicy = .requiresLocalDeviceAuthentication

    @Parameter(title: "Widget") var binding: String
    @Parameter(title: "Action") var action: String

    init() {}
    init(_ id: String, _ claim: ActionClaim) {
        binding = id
        action = claim.encoded
    }

    func perform() async throws -> some IntentResult {
        await JigsmithHome.perform(.setBoolean, binding: binding, action: action)
        return .result()
    }
}
