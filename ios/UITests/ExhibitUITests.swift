import XCTest

final class ExhibitUITests: XCTestCase {
    @MainActor
    func testFirstLaunchAccessibility() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-ExhibitUITestOnboarding"]
        app.launch()
        XCTAssertTrue(app.buttons["connect"].waitForExistence(timeout: 5))
        try app.performAccessibilityAudit()
    }

    @MainActor
    func testSpanishOnboardingAtLargeType() throws {
        let app = XCUIApplication()
        app.launchArguments = [
            "-ExhibitUITestOnboarding", "-AppleLanguages", "(es)", "-AppleLocale", "es_ES",
            "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryXXXL"
        ]
        app.launch()
        let connect = app.buttons["connect"]
        XCTAssertTrue(connect.waitForExistence(timeout: 5))
        XCTAssertEqual(connect.label, "Conectarse a Exhibit")
        let screen = XCTAttachment(screenshot: app.screenshot())
        screen.name = "First launch in Spanish at large type"
        screen.lifetime = .keepAlways
        add(screen)
        try app.performAccessibilityAudit()
    }

    @MainActor
    func testRejectsAPath() {
        let app = XCUIApplication()
        app.launchArguments = ["-ExhibitUITestOnboarding"]
        app.launch()
        let field = app.textFields["server"]
        XCTAssertTrue(field.waitForExistence(timeout: 5))
        let onboarding = XCTAttachment(screenshot: app.screenshot())
        onboarding.name = "First launch"
        onboarding.lifetime = .keepAlways
        add(onboarding)
        field.tap()
        field.typeText("https://example.org/path\n")
        XCTAssertTrue(app.descendants(matching: .any)["connection-error"].waitForExistence(timeout: 5))
    }
}
