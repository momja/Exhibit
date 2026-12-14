# Exhibit on iPhone and iPad

Open `Exhibit.xcodeproj` with Xcode and run **Exhibit** on an iOS 17 or
newer simulator. The shared scheme builds the embedded **ExhibitWidgets**
extension and has a test plan for the model and UI suites. Launch the app
once before looking for Exhibit in Add Widget.

The project is checked in. Changing file membership requires
[XcodeGen 2.44.1](https://github.com/yonaskolb/XcodeGen/releases/tag/2.44.1)
and `ios/generate.sh`. Edit `project.yml` and regenerate in the same commit.
Build products, simulator captures and test results belong outside the checkout.
The icon and logo are compiled from `internal/api/logo.svg`. Paper, ink and
panel colors follow `web/gallery/tokens.css`.

Override `EXHIBIT_BUNDLE_ID`, `EXHIBIT_APP_GROUP` and `DEVELOPMENT_TEAM`
in the ignored `ios/Local.xcconfig` or in a build invocation. Register a
separate extension ID ending in `.Widgets`. Both profiles need the same App
Group and the shared `.widgets` Keychain group. Only the app gets the
foreground Keychain group. Simulator signing does not verify a distribution
profile. Keep credentials and provisioning files out of source control.
