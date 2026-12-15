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
