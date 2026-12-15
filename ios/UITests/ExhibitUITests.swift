import XCTest

final class ExhibitUITests: XCTestCase {
    @MainActor
    private func capture(_ name: String, in app: XCUIApplication) {
        let screen = XCTAttachment(screenshot: app.screenshot())
        screen.name = name
        screen.lifetime = .keepAlways
        add(screen)
    }

    @MainActor
    private func auditAdvancedOptions(in app: XCUIApplication) throws {
        let field = app.textFields["server"]
        let height = field.frame.height
        try app.performAccessibilityAudit()
        XCTAssertEqual(field.value as? String, "https://exhibit.example.org")
        XCTAssertEqual(field.frame.height, height, accuracy: 1, "Address field kept its enlarged height")
    }

    @MainActor
    func testConfiguredWebsiteAndAdvancedOptions() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-ExhibitUITestOnboarding", "-ExhibitUITestWebsite"]
        app.launch()
        let website = app.descendants(matching: .any)["website"]
        let server = app.textFields["server"]
        let otherAccount = app.switches["private-sign-in"]
        XCTAssertTrue(website.waitForExistence(timeout: 5))
        XCTAssertEqual(website.label, "Website")
        XCTAssertEqual(website.value as? String, "https://exhibit.example.org")
        XCTAssertTrue(app.buttons["connect"].isEnabled)
        XCTAssertFalse(server.exists)
        XCTAssertFalse(otherAccount.exists)
        capture("Configured website", in: app)
        try app.performAccessibilityAudit()

        app.buttons["advanced"].tap()
        XCTAssertTrue(server.waitForExistence(timeout: 5))
        XCTAssertEqual(server.value as? String, "https://exhibit.example.org")
        capture("Advanced website settings", in: app)
        try auditAdvancedOptions(in: app)
        otherAccount.tap()
        app.buttons["clear-server"].tap()
        server.typeText("https://example.org/path\n")
        let error = app.descendants(matching: .any)["connection-error"]
        XCTAssertTrue(error.waitForExistence(timeout: 5))
        XCTAssertEqual(server.value as? String, "https://example.org/path")
        app.buttons["use-default"].tap()
        XCTAssertTrue(website.waitForExistence(timeout: 5))
        XCTAssertFalse(error.exists)
        app.buttons["advanced"].tap()
        XCTAssertEqual(server.value as? String, "https://exhibit.example.org")
        XCTAssertEqual(otherAccount.value as? String, "0")

        // Return to the default while the editor still has keyboard focus.
        app.buttons["clear-server"].tap()
        server.typeText("https://different.example.org")
        XCTAssertEqual(server.value as? String, "https://different.example.org")
        app.buttons["use-default"].tap()
        XCTAssertTrue(website.waitForExistence(timeout: 5))
        XCTAssertEqual(website.value as? String, "https://exhibit.example.org")
        XCTAssertFalse(server.exists)
    }

    @MainActor
    func testConfiguredWebsiteInSpanishAtLargeType() throws {
        let app = XCUIApplication()
        app.launchArguments = [
            "-ExhibitUITestOnboarding", "-ExhibitUITestWebsite", "-AppleLanguages", "(es)",
            "-AppleLocale", "es_ES", "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryXXXL"
        ]
        app.launch()
        let advanced = app.buttons["advanced"]
        XCTAssertTrue(advanced.waitForExistence(timeout: 5))
        XCTAssertEqual(advanced.label, "Opciones avanzadas")
        capture("Configured website in Spanish at large type", in: app)
        try app.performAccessibilityAudit()
        advanced.tap()
        let restore = app.buttons["use-default"]
        XCTAssertTrue(restore.waitForExistence(timeout: 5))
        XCTAssertEqual(restore.label, "Usar el sitio web predeterminado")
        try auditAdvancedOptions(in: app)
        capture("Advanced website settings in Spanish at large type", in: app)
    }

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
        capture("First launch in Spanish at large type", in: app)
        try app.performAccessibilityAudit()
    }

    @MainActor
    func testRejectsAPath() {
        let app = XCUIApplication()
        app.launchArguments = ["-ExhibitUITestOnboarding"]
        app.launch()
        let field = app.textFields["server"]
        XCTAssertTrue(field.waitForExistence(timeout: 5))
        XCTAssertFalse(app.buttons["advanced"].exists)
        XCTAssertFalse(app.buttons["use-default"].exists)
        capture("First launch", in: app)
        field.tap()
        field.typeText("https://example.org/path\n")
        XCTAssertTrue(app.descendants(matching: .any)["connection-error"].waitForExistence(timeout: 5))
    }
}
