import UIKit

final class JigsmithDelegate: NSObject, UIApplicationDelegate {
    func application(_ application: UIApplication, configurationForConnecting session: UISceneSession,
                     options: UIScene.ConnectionOptions) -> UISceneConfiguration {
        let configuration = UISceneConfiguration(name: nil, sessionRole: session.role)
        if session.role == .windowApplication {
            configuration.delegateClass = WindowPrivacy.self
        }
        return configuration
    }
}

/// UIKit can reuse a background snapshot on a later cold launch, even
/// after a switch of accounts. Cover the whole window synchronously,
/// including any presented sheet, without replacing the view or its draft.
final class WindowPrivacy: NSObject, UIWindowSceneDelegate {
    private var covers = [UIView]()

    func sceneDidEnterBackground(_ scene: UIScene) {
        guard let scene = scene as? UIWindowScene else { return }
        for window in scene.windows where !window.isHidden && window.windowLevel == .normal {
            cover(window)
        }
    }

    func sceneWillEnterForeground(_ scene: UIScene) { uncover() }
    func sceneDidDisconnect(_ scene: UIScene) { uncover() }

    func cover(_ window: UIView) {
        guard !covers.contains(where: { $0.superview === window }) else { return }
        let surface = UIImageView(image: UIImage(resource: .jigsmithLogo))
        surface.contentMode = .center
        surface.backgroundColor = UIColor(resource: .paper)
        surface.frame = window.bounds
        surface.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        surface.accessibilityViewIsModal = true
        window.addSubview(surface)
        covers.append(surface)
    }

    func uncover() {
        for surface in covers { surface.removeFromSuperview() }
        covers.removeAll()
    }
}
