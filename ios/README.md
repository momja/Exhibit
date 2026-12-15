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

## Put a tool on the Home Screen

1. Enter the HTTPS address that you normally visit. Sign in to that server
   and check its account and device name. For a server without login ask the
   operator for a pairing code. See [device authorization](../docs/mobile.md).
2. Open a tool with **Home Screen** in your Library. Check the sizes and tap
   **Review access**. Expand a field to inspect the exact selector. Changes
   to shared data are visible to other users. Tapping **Allow on this device**
   lets this device request those values and actions.
3. Touch and hold an empty area on the Home Screen. Use **Edit** → **Add
   Widget**, or **+** on earlier versions. Search for Exhibit and swipe left
   to the size you want. Tap **Add Widget**. Tap the new placement while
   arranging icons, or hold it later and choose **Edit Widget**. Tap **Choose**
   next to Tool. Pick the approved name. Each placement has its own selection.
   Supported iPads offer extra large. On iOS 27, look for the
   [portrait size](https://developer.apple.com/documentation/widgetkit/widgetfamily/systemextralargeportrait)
   on iPhone. Both use the same extra-large layout. Select **Portrait layout**
   under **Extra large** to check the tall version on current devices.
4. Tap the background to open the tool. Sign in to the same account in
   the browser if prompted. The web server checks the current browser
   account and device before redirecting to the tool. A control performs
   just its displayed action. Some changes require unlocking.
5. To keep a placement but turn off access use **Pause on this device**.
   Review it again to resume. **Remove device access** invalidates every copy
   of that binding. **Remove Widget** in iOS removes just that placement.
   Neither deletes the tool, its data or its schedules.

In Settings, **Hide widget details** suppresses all values and actions and
uses neutral names with a short identifier. Match that identifier on the
tool screen. Without this setting iOS controls when it redacts private
content, including in StandBy. Existing system snapshots and picker labels
may remain until reloaded. A signed-in phone can display sensitive material.

## Freshness and recovery

The app and extension both include the App Intents, parser and SwiftUI views.
The picker sees at most 64 active bindings. A projection contains all four
layouts, no access to the underlying storage strings and no executable code.
The same SwiftUI view renders the preview. The synthetic gallery example
does not read account data.

The App Group directory is excluded from backups and protected until first
unlock. Each enrollment has its own directory. Cache files carry the binding
and access generation in the name. An advisory transaction lock serializes
membership checks and atomic file replacements. The catalog migrates the
original version 1 enrollment in place on the next write. Unknown future
versions fail closed. Separate bounded locks coordinate network work for
one binding and token rotation for one audience. A device change removes
the old namespace. Catalog names expire after one hour without server
contact or earlier credential expiry.

Timeline providers share the confirmed value across placements until its
next requested refresh, usually in 30 minutes. Returning to the app can
check earlier, with a 30-second window for reusing recent results. A fallback
marks the display out of date and disables controls at one hour. The final
entry hides the value by 24 hours, earlier for credential expiry or a daily
cutoff. WidgetKit controls delivery and can delay updates. There is no timer,
persistent socket, paid call or APNs requirement. A time zone change requires
a fresh projection. Foregrounding the app also checks approved content.
Use **Refresh widget** in the tool for a manual check.

A tap persists its operation ID before the request. One outstanding change
per binding is allowed. **Checking save…** keeps the last confirmed value.
Open the tool and refresh to check the original receipt. If it is unknown,
the client can resubmit that same operation once while its reference,
version and zone still match. After expiry check the tool before trying again.
**Couldn’t save** means the change failed. **Changed** calls for refreshing
the widget before deciding whether to act again. A denial discards that
binding. A device revocation clears the enrollment on the next contact.
See [the protocol](../docs/home-widgets.md) for the operation contract.

Apple references for the installed extension include
[configuration](https://developer.apple.com/documentation/widgetkit/making-a-configurable-widget),
[supported views](https://developer.apple.com/documentation/widgetkit/swiftui-views),
[appearances](https://developer.apple.com/documentation/widgetkit/preparing-widgets-for-additional-contexts-and-appearances),
[interactivity](https://developer.apple.com/documentation/widgetkit/adding-interactivity-to-widgets-and-live-activities),
[authentication](https://developer.apple.com/documentation/appintents/intentauthenticationpolicy),
[links](https://developer.apple.com/documentation/widgetkit/linking-to-specific-app-scenes-from-your-widget-or-live-activity),
[timelines](https://developer.apple.com/documentation/widgetkit/keeping-a-widget-up-to-date)
and [networking](https://developer.apple.com/documentation/widgetkit/making-network-requests-in-a-widget-extension).
