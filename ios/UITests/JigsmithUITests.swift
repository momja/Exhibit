import XCTest

final class JigsmithUITests: XCTestCase {
    @MainActor
    private func capture(_ name: String, in app: XCUIApplication) {
        let screen = XCTAttachment(screenshot: app.screenshot())
        screen.name = name
        screen.lifetime = .keepAlways
        add(screen)
    }

    @MainActor
    private func assertHostedSignIn(in app: XCUIApplication) {
        XCTAssertTrue(app.buttons["connect"].waitForExistence(timeout: 5))
        XCTAssertTrue(app.buttons["connect"].isEnabled)
        XCTAssertFalse(app.textFields["server"].exists)
        XCTAssertFalse(app.switches["private-sign-in"].exists)
        XCTAssertFalse(app.switches["self-hosted"].exists)
        XCTAssertFalse(app.debugDescription.contains("jigsmith.example.org"))
    }

    @MainActor
    private func auditSelfHosting(in app: XCUIApplication) throws {
        let field = app.textFields["server"]
        XCTAssertTrue(field.waitForExistence(timeout: 5))
        XCTAssertFalse(app.buttons["clear-server"].exists)
        XCTAssertFalse(app.debugDescription.contains("jigsmith.example.org"))
        try app.performAccessibilityAudit()
        // Keep the invalid URL short enough for one line, even at XXXL.
        let height = field.frame.height
        let address = "https://a.test/x"
        field.tap()
        field.typeText(address + "\n")
        let error = app.descendants(matching: .any)["connection-error"]
        XCTAssertTrue(error.waitForExistence(timeout: 5))
        XCTAssertEqual(field.value as? String, address)
        XCTAssertEqual(field.frame.height, height, accuracy: 1, "Go left an extra line in the field")
        try app.performAccessibilityAudit()
        XCTAssertEqual(field.value as? String, address)
        XCTAssertEqual(field.frame.height, height, accuracy: 1, "Address field kept its enlarged height")
    }

    @MainActor
    func testConfiguredWebsiteAndAdvancedOptions() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-JigsmithUITestOnboarding", "-JigsmithUITestWebsite"]
        app.launch()
        assertHostedSignIn(in: app)
        XCTAssertEqual(app.buttons["connect"].label, "Sign in to Jigsmith")
        capture("Hosted sign-in", in: app)
        try app.performAccessibilityAudit()

        app.buttons["advanced"].tap()
        let selfHosted = app.switches["self-hosted"]
        let otherAccount = app.switches["private-sign-in"]
        let server = app.textFields["server"]
        XCTAssertTrue(selfHosted.waitForExistence(timeout: 5))
        XCTAssertFalse(server.exists)
        XCTAssertFalse(app.debugDescription.contains("jigsmith.example.org"))
        capture("Advanced sign-in", in: app)
        try app.performAccessibilityAudit()
        otherAccount.tap()
        XCTAssertEqual(otherAccount.value as? String, "1")
        XCTAssertFalse(server.exists)
        selfHosted.tap()
        XCTAssertTrue(server.waitForExistence(timeout: 5))
        capture("Self-hosted sign-in", in: app)
        try auditSelfHosting(in: app)
        selfHosted.tap()
        XCTAssertFalse(server.exists)
        XCTAssertFalse(app.descendants(matching: .any)["connection-error"].exists)
        XCTAssertEqual(otherAccount.value as? String, "1")

        // Returning to hosted sign-in must also dismiss an active editor.
        selfHosted.tap()
        server.tap()
        server.typeText("https://different.example.org")
        XCTAssertEqual(server.value as? String, "https://different.example.org")
        app.buttons["clear-server"].tap()
        server.typeText("https://another.example.org")
        app.buttons["back"].tap()
        assertHostedSignIn(in: app)
        app.buttons["advanced"].tap()
        XCTAssertEqual(otherAccount.value as? String, "0")
        XCTAssertEqual(selfHosted.value as? String, "0")
        XCTAssertFalse(server.exists)
    }

    @MainActor
    func testConfiguredWebsiteInSpanishAtLargeType() throws {
        let app = XCUIApplication()
        app.launchArguments = [
            "-JigsmithUITestOnboarding", "-JigsmithUITestWebsite", "-AppleLanguages", "(es)",
            "-AppleLocale", "es_ES", "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryXXXL"
        ]
        app.launch()
        assertHostedSignIn(in: app)
        let advanced = app.buttons["advanced"]
        XCTAssertEqual(advanced.label, "Opciones avanzadas")
        XCTAssertEqual(app.buttons["connect"].label, "Iniciar sesión en Jigsmith")
        capture("Hosted sign-in in Spanish at large type", in: app)
        try app.performAccessibilityAudit()
        advanced.tap()
        let back = app.buttons["back"]
        XCTAssertTrue(back.waitForExistence(timeout: 5))
        XCTAssertEqual(back.label, "Volver")
        try app.performAccessibilityAudit()
        app.switches["self-hosted"].tap()
        capture("Self-hosted sign-in in Spanish at large type", in: app)
        try auditSelfHosting(in: app)
    }

    @MainActor
    func testFirstLaunchAccessibility() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-JigsmithUITestOnboarding"]
        app.launch()
        XCTAssertTrue(app.buttons["advanced"].waitForExistence(timeout: 5))
        XCTAssertFalse(app.textFields["server"].exists)
        XCTAssertFalse(app.buttons["connect"].exists)
        capture("No website configured", in: app)
        try app.performAccessibilityAudit()
        app.buttons["advanced"].tap()
        XCTAssertFalse(app.switches["self-hosted"].exists)
        try auditSelfHosting(in: app)
        app.buttons["back"].tap()
        XCTAssertFalse(app.textFields["server"].exists)
        XCTAssertFalse(app.descendants(matching: .any)["connection-error"].exists)
    }

    @MainActor
    func testSpanishOnboardingAtLargeType() throws {
        let app = XCUIApplication()
        app.launchArguments = [
            "-JigsmithUITestOnboarding", "-AppleLanguages", "(es)", "-AppleLocale", "es_ES",
            "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryXXXL"
        ]
        app.launch()
        XCTAssertTrue(app.buttons["advanced"].waitForExistence(timeout: 5))
        XCTAssertFalse(app.textFields["server"].exists)
        try app.performAccessibilityAudit()
        app.buttons["advanced"].tap()
        XCTAssertTrue(app.textFields["server"].waitForExistence(timeout: 5))
        XCTAssertEqual(app.buttons["connect"].label, "Iniciar sesión en Jigsmith")
        capture("Self-hosting only in Spanish at large type", in: app)
        try app.performAccessibilityAudit()
    }
}
