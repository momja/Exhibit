# Preparing a Jigsmith iOS release

The [Simulator run](Testing.md) and an unsigned archive exercise the build.
Use separate evidence for signing, behavior on a real device and the review
of the particular service you plan to ship. Keep product archives, logs,
profiles and reviewer accounts outside Git. No step here publishes a build.

For a build with a [default sign-in website](README.md#default-sign-in-website),
check the app’s `JigsmithWebsiteURL` in the finished product and verify that
the site supports mobile sign-in. Only the manual GitHub Actions workflow
supplies the setting. A local archive supports self-hosted sign-in under
**Advanced**. Pick a configured build for hosted sign-in checks.

## Sign both products

1. Use a team that can provision App Groups and Keychain Sharing. Register
   the app ID, its `.Widgets` extension and one App Group. Use explicit
   identifiers and a common App ID prefix. Add both products to that group.
   Prepare a profile for each product and install the matching signing
   identity in the build account. Follow Apple's [App Group](https://developer.apple.com/documentation/xcode/configuring-app-groups)
   and [Keychain sharing](https://developer.apple.com/documentation/security/sharing-access-to-keychain-items-among-a-collection-of-apps)
   instructions.
2. Set `DEVELOPMENT_TEAM`, `JIGSMITH_BUNDLE_ID` and `JIGSMITH_APP_GROUP` in
   the ignored `ios/Local.xcconfig`. The project derives the extension ID
   and `JIGSMITH_WIDGET_KEYCHAIN`. Preserve them for upgrades. Changing an
   access group can strand credentials. Inspect the two entitlements files
   in `ios/Config`. The foreground app uses its own Keychain group first.
   Its second group ends in `.widgets` and is the extension’s only group.
3. The installed widget kind, the registered mobile client and the URL
   scheme are protocol constants. A bundle override doesn't change them.
   Keep the exact [callback and client](../docs/mobile.md#device-authorization).
   For a separate product with a different scheme, coordinate client and
   server registration and update the link and callback tests together.
   Avoid installing two apps claiming the same scheme on one device.
4. Open `ios/Jigsmith.xcodeproj`, select scheme **Jigsmith** and check
   signing for both targets. Use a fresh build number in `ios/project.yml`
   for a distribution candidate and regenerate with `ios/generate.sh`.
   Confirm version and build numbers agree. Build Release using a generic
   iOS destination. Run the checks again after any re-signing.

```sh
set -eu
umask 077
out="$(mktemp -d)"
archive="$out/Jigsmith.xcarchive"
xcodebuild -project ios/Jigsmith.xcodeproj -scheme Jigsmith -configuration Release \
  -destination 'generic/platform=iOS' -archivePath "$archive" archive
app="$archive/Products/Applications/Jigsmith.app"
for product in "$app" "$app/PlugIns/JigsmithWidgets.appex"; do
  codesign --verify --strict --verbose=2 "$product"
  codesign --display --entitlements - --xml "$product" | plutil -p -
  plutil -p "$product/Info.plist"
  plutil -lint "$product/PrivacyInfo.xcprivacy"
  test -s "$product/Metadata.appintents/extract.actionsdata"
  security cms -D -i "$product/embedded.mobileprovision" | plutil -extract Entitlements xml1 -o - -
done
```

Compare private output locally. Both signed applications must match their
profile, team and App ID prefix. Check the resolved App Group and Keychain
groups above against `JigsmithAppGroup` and `JigsmithWidgetKeychain` in the
built products. Reject unresolved variables, an extension with the app's
private group, unexpected capabilities or `get-task-allow` on a distribution
product. Development signing may allow debugging. Check the deployment
target, phone and tablet families, icons, localizations, extension point
and the configuration plus three action intents in both products. Repeat
on the exported app, accounting for any profile removal during distribution.

## On a device

Use an isolated, reachable HTTPS staging origin and a separate render host.
The [local launcher](Testing.md) listens only on the Mac’s loopback interface.
Use a test account with fictional data. Install a signed build on an iPhone
and an iPad, including iOS 17.0 and the latest supported release. Record the
build, OS, family, time zone, network, lock and power state. Repeat key
checks with the debugger detached.

| Exercise | Expected observation |
|---|---|
| Pair on a clean device, cancel and retry. Test the actual plain, OIDC or hosted login deployment. Try the operator pairing path separately. | Hosted sign-in asks for no address. The browser shows the account, device and permissions, with the verified origin under **Connection details**. Cancellation leaves no grant. A second device starts without approvals. No foreground token is available to the extension. |
| Enter a trusted HTTPS server on the same LAN. Deny Local Network, retry, then allow it in Settings and reconnect. Also try a public origin. | An initial local connection explains the request. Denial leaves setup recoverable. After permission, the app and extension reach the chosen server. No scan, multicast or transport exception is needed. The public origin works without LAN access. |
| Approve a tool, install two sizes and close the app. Change one selection. Tap a real button twice and a toggle once. Tap the background separately. | Each accepted tap produces one receipt and the right browser change. Both copies converge. Only the background opens the matching tool. A second account in the browser cannot acquire the first account’s access. |
| Reboot without unlocking. Try again after the first unlock, with the screen locked and in StandBy. Cancel authentication, then approve. Try **Hide widget details** too. | Locked storage never clears the account or falsely confirms a write. Before first unlock the sharing credential is unavailable. No change occurs without the system’s required local authentication. Check actual redaction for each system setting. Hiding details replaces names, values and controls on reload. |
| Background Jigsmith with Settings open and repeat with a draft. Inspect [app snapshots](Testing.md#app-snapshots), return to each window, then cold launch from a widget after changing accounts. | Only the Jigsmith mark appears in the background preview. The draft remains when resuming the same session. No previous account details flash on launch. |
| Enable VoiceOver with the app closed. Navigate names, count, chart and controls. Follow the [confirmation exercise](Testing.md#voiceover). Try the rotor, turn VoiceOver off and repeat a normal tap. | Old controls never write while VoiceOver runs. Links open the exact tool. The chart speaks values in order. Confirming in the unlocked app updates only the named item once. Cancellation, changed labels or expired approval leave data untouched. Ordinary taps return after refresh. |
| Repeat with Switch Control, large type, tinted and clear appearances, both iPad orientations and a narrow window. | Verify real hit areas, distinct names, contrast and truncation. The resulting change must always match the focused control. |
| Leave multiple widgets installed through a day boundary. Test Low Power Mode, a zone change, a browser update and staggered network outages. Stop a scheduled source and revoke its grant. | Record actual WidgetKit refresh intervals and missed deadlines. The last confirmed value ages. Controls stop at expiry. No stale day writes into the next. A failed schedule keeps its last success visible. No widget request reaches a provider. |
| Trace the extension in Instruments on the smallest device. Alternate repeated taps, slow responses, process termination and unlock. Drop a response after commit. | Record peak physical footprint, request counts, latency and any termination. A pending save reconciles the original ID. Reopening shows the confirmed value. No duplicate, unapproved write or burst of reloads. |
| Upgrade, sign out offline, revoke remotely, delete and reinstall. Try the same tool name on a different server. Restore a device backup. | Names and controls disappear after invalidation and reload. Old placements require a new selection. Drafts, catalog, pending work and credentials don’t migrate to a new device. |

**Device verification required.** With VoiceOver enabled in Simulator
27.2, activating a focused widget control sometimes opened the tool or
did nothing. A two-button test using local counters also changed the
neighboring counter. The test driver could have contributed. Jigsmith
therefore requires explicit in-app confirmation with VoiceOver, even for
a single control. Keep local authentication on the ordinary intents.
Block release for any wrong-target write, a write from a link or an
inaccessible confirmation on a signed device.

## Privacy and distribution review

- The compiled app and extension use Apple frameworks. They include
  [the shared privacy manifest](Shared/PrivacyInfo.xcprivacy). It declares
  account and device identifiers, other user content and product interaction,
  linked for app functionality. No tracking or tracking domains are declared.
  The device identifier concerns the server enrollment. The app doesn't
  collect an advertising identifier. Generate a privacy report from the
  signed archive and compare it with [App Privacy details](https://developer.apple.com/app-store/app-privacy-details/)
  for the intended deployment, including any identity, model, billing,
  diagnostics or connector providers. Classify actual user inputs and
  server retention, including sensitive data where applicable.
- The manifest declares no [required-reason API](https://developer.apple.com/documentation/bundleresources/describing-use-of-required-reason-api)
  uses. The clients use Keychain, protected files, wall-clock dates and
  bounded logging. Recheck both linked binaries and every new dependency
  for file timestamps, available disk space, system uptime, keyboard or
  defaults access. Add the approved reasons for actual use before shipping.
- Foreground credentials use unlocked, device-only Keychain protection.
  Widget credentials use after-first-unlock, device-only protection.
  Shared records use protection until first authentication. App drafts use
  complete protection. Both directories are excluded from backup. The
  widget marks values privacy-sensitive. The app covers its own windows
  [when entering the background](https://developer.apple.com/documentation/uikit/preparing-your-ui-to-run-in-the-background).
  It cannot replace an existing OS snapshot from an earlier build, clear
  a browser preview or control when WidgetKit redraws a placement.
  The app explains [local network access](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy)
  for user-entered servers. It requests no location, push or background
  processing capability.
- Review [App Review Guidelines](https://developer.apple.com/app-store/review/guidelines/)
  2.5.2 and 4.7 with the submitted service. Widgets render a closed set of
  compiled views and operations. Full HTML opens in the external browser.
  The companion also offers chat and access to user-created tools. Assess
  moderation, reporting, blocking, discovery, age controls, consent and
  payments if this offering falls under 1.2, 3.1 or 4.7. Include the
  actual reviewer flow, an accessible test server and a safe demo account.
- For 4.8, check the actual primary login choices and any applicable
  exception. For 5.1.1, publish a service-specific privacy policy in the
  app and store listing before submission. Cover retention, revocation,
  backups and data sharing. **Settings** → **Privacy and account** →
  **Manage account on the web** links to the server’s Settings page.
  Verify [account deletion](https://developer.apple.com/support/offering-account-deletion-in-your-app/)
  from there for each service offering account creation, including hosted
  identity cleanup, confirmation and retry. A session logout preserves the
  account. The legacy mode has an operator instead of personal accounts.
- For 5.1.2, check the disclosure and permission before sending content to
  third-party AI. A chat names the server, describes the content and asks
  for permission. A reopened chat asks again. Confirm the serving provider,
  terms and billing are sufficiently clear for that deployment. Add any
  missing provider-specific disclosure or consent before submission. Check
  that cancelling leaves the text unsent, and that templates, previews and
  widget interactions never bill or start a model.

Record open findings and reviewer instructions separately. Passing the
automated checks alone cannot establish distribution readiness.
