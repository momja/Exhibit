import XCTest

final class ExhibitUITests: XCTestCase {
    @MainActor
    func testRejectsAPath() {
        let app = XCUIApplication()
        app.launchArguments = ["-ExhibitUITestOnboarding"]
        app.launch()
        let field = app.textFields["server"]
        XCTAssertTrue(field.waitForExistence(timeout: 5))
        field.tap()
        field.typeText("https://example.org/path\n")
        XCTAssertTrue(app.descendants(matching: .any)["connection-error"].waitForExistence(timeout: 5))
    }
}
