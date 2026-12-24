# Jigsmith on iPhone and iPad

Jigsmith connects to your existing library. A Home Screen widget reads the
same saved data as its tool in the browser. Use **Settings** in the app to
check which account you’re using. For a local build see the
[Simulator guide](Testing.md) and [signing and release checks](Release.md).

## Connect to your library

1. Tap **Sign in to Jigsmith**. Continue in the system browser.
2. Check the account, device and permissions before connecting. If you
   need a different account, cancel, open **Advanced**, turn on **Use
   another account** and sign in again.
3. Open a tool in **Library**. Use **Open tool in browser** for the full
   interactive experience. Website sign-in is separate. If the browser
   asks, use the same account.

### Self-hosted accounts

Open **Advanced** and turn on **Use a self-hosted server**. In builds
that only support self-hosting, **Advanced** goes straight to the address
field. Enter the HTTPS site root, leaving out paths, queries and fragments.
Tap **Sign in to Jigsmith**. For a site on your local network, allow Local
Network access when iOS asks. Jigsmith doesn’t scan for servers.

Expand **Connection details** on the confirmation page to verify the
address. On a server without login, ask the operator for a short-lived
[pairing code](../docs/mobile.md). **Back** clears the address and any
code. After you sign in, **Settings** shows your self-hosted address.

## Make a widget

- **With chat** use **+** in the Library. Try “Make me a water tracker with
  a goal of eight glasses and a one-tap button. Show today on my Home
  Screen.” Read the sharing notice before **Allow and send**. Jigsmith
  may send your chat, tool and saved data to its AI provider. Charges may
  apply. **Hide** leaves a running turn alone. Use **Stop** to interrupt it.
- **Without an AI key** use **+** → **Choose a template**. Choose Water,
  Checklist, Reading or Run Log. Pick a name and any options, then
  **Create and preview**. This creates the full tool and its widget.
- **For an existing tool you own** use **Ask for a widget**. Specify what
  to show and what a tap should change. Or choose **Create Home Screen
  widget** and check the suggested fields against the tool. A layout on
  its own can’t teach an existing tool a different way to save data.
  On the web use the editor’s **Home Screen** section. The gallery tile
  is separate.
- Choose a size. Try a control in the preview to see what it would do.
  **Reset preview** returns to saved values. Previews never save taps.
  Verify the units, relevant item, date and account before allowing access.
  A shared tool may update data for everyone. If you only have viewing
  access to the definition, ask the owner for design changes.

## Put a tool on the Home Screen

1. Launch the app at least once. Connect to the right library on each
   iPhone and iPad. Device approvals are separate.
2. Open a tool with **Home Screen** in your Library. Check the sizes and tap
   **Review access**. Check which rows match, what each button saves and
   any limits. Expand a field to inspect the exact rule. Changes to shared
   data are visible to other users. Tapping **Allow on this device** lets
   this device request those values and actions.
3. Touch and hold an empty area on the Home Screen. Use **Edit** → **Add
   Widget**, or **+** on earlier versions. Search for Jigsmith and swipe left
   to the size you want. Tap **Add Widget**. Tap the new placement while
   arranging icons, or hold it later and choose **Edit Widget**. Tap **Choose**
   next to Tool. Match the eight-character code under **Allowed on this
   device** in the chat result or tool screen. The picker shows names too
   unless you hide widget details. iOS can keep this code on the back of
   the widget. Each placement has its own selection.
   Supported iPads offer extra large. On iOS 27, look for the
   [portrait size](https://developer.apple.com/documentation/widgetkit/widgetfamily/systemextralargeportrait)
   on iPhone. Both use the same extra-large layout. Select **Portrait layout**
   under **Extra large** to check the tall version on current devices.
4. Tap the background to open the tool. Sign in to the same account in
   the browser if prompted. Jigsmith checks the current browser
   account and device before redirecting to the tool. A control performs
   just its displayed action. Some changes require unlocking. With
   VoiceOver, follow [the confirmation steps](#using-voiceover).
5. To keep a placement but turn off access use **Pause on this device**.
   Review it again to resume. **Remove device access** invalidates every copy
   of that binding. **Remove Widget** in iOS removes just that placement.
   Neither deletes the tool, its data or its schedules.

In Settings, **Hide widget details** suppresses all values and actions and
removes names from the picker and its search results. Match the code
on the tool screen. Without this setting iOS controls when it redacts private
content, including in StandBy. Existing system snapshots and picker labels
may remain until reloaded. A signed-in phone can display sensitive material.

## Using VoiceOver

Activate a control marked with an arrow to open the tool in Jigsmith.
Under **Widget controls**, choose a size if the choices differ by size.
Select the change, listen to its name, then choose **Save change** or
**Cancel**. Check the updated value. Controls in the separate **Home
Screen** preview only simulate changes. To open the full tool, choose
**Open tool in browser**.

If you just turned VoiceOver on, an old control may refresh without
saving. Activate the refreshed link, or open the tool in Jigsmith.
If you just turned VoiceOver off, an arrow may still open Jigsmith once
before the ordinary controls return.

## Change or undo a widget

Open its tool in **Library**. Use **Modify** and ask “Make the goal ten
and show this week. Keep the existing data.” Or use **Edit Home Screen**
to change labels and appearance. **Check and preview** reads current
data. **Save** updates the definition used by existing placements. When
a change affects what’s visible or writable, review it again. If a
different editor saved first, compare both copies before continuing.
**Keep editing my draft** preserves your work. Reconcile the changes
before saving again.

Use **History** to read conversations or compare versions. Continuing a
conversation uses today’s tool and saved data. **Restore widget only**
is available for compatible versions and preserves your data. **Restore
entire version** also replaces the tool, gallery tile and your saved data,
including shared data where applicable. Restoring cannot reinstate revoked
access. To remove just the definition, use **Edit Home Screen** → **Delete
Home Screen definition**. All devices lose access to that widget. The
tool, tile, data and schedules remain.

For connected tools, check **Your scheduled sources** for the last
successful save or a failed attempt. The widget shows the local date and
time of a confirmed save. With multiple sources it shows the oldest one.
A refresh failure keeps that time and the last saved values visible.
**Manage sources on the web** opens
the controls in Jigsmith. **Stop schedule** stops that job for your account
and keeps saved values. A widget cannot contact a provider, run an agent,
send a message or make purchases. Use the full tool for external actions.

## If something goes wrong

- **Can’t connect.** Check your network and check for app updates.
  Retry in Library when connected. After expiry or revocation, sign in
  again and review access.
- **Self-hosted sign-in failed.** Check the HTTPS certificate and site
  address. For a local server, check **Settings** → **Privacy & Security**
  → **Local Network** on the device. Ask the operator to verify
  [server support](../docs/mobile.md) if the app reports an incompatible site.
- **Missing in Edit Widget.** Check the account, open the tool
  and allow it on this device. If you signed out, reinstalled or switched
  accounts, choose the tool again. Removing and adding a placement can
  help iOS refresh the picker. For a missing tool check sharing with its
  owner. Only approved tools can appear in this picker.
- **Review no longer valid.** Tap **Back to preview**. Check the new
  preview and review the access rules again. If the tool disappeared,
  refresh the Library and check sharing with the owner.
- **This layout doesn’t fit.** Try a larger widget or open the tool in
  Jigsmith. Use **Modify** to ask for fewer items in that size. For a
  checklist, try showing just the next task in the small widget. Check
  the new layout in the preview before returning to the Home Screen.
- **The control or value looks wrong.** Open the tool, use **Refresh
  widget** and compare with the browser. Check that the saved data and
  definition match. Correct the definition or use **Fix with agent** when
  available. For an uncertain save, check the result before tapping again.
- **Chat is unavailable.** Follow the status in **New tool**. Configure
  access or check allowance on the web, then **Check again**. Templates
  work without the agent. If delivery is unconfirmed, use **Check delivery**
  and inspect history before resending. A repeat can incur a second charge.
- **A VoiceOver choice is missing or has changed.** Check **Allowed on
  this device** and **Hide widget details**, then use **Refresh widget**.
  Review the new label and saved value before confirming a change.

**Settings** → **Sign out** clears local data and disconnects this
installation. If offline or if a device is lost, revoke it in web
Settings too. Signing out leaves the website session and account intact.
Use **Settings** → **Privacy and account** → **Manage account on the web**.
Confirm the browser account before using **Delete account** on servers
that offer it. For servers without accounts, contact the operator.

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
check earlier, with a 30-second window for reusing recent results. A live
preview that sees a newer version can prompt that widget to fetch it sooner.
A fallback marks the display out of date and disables controls at one hour.
A later entry hides the value by 24 hours, earlier for credential expiry or a daily
cutoff. At a daily cutoff, a precomputed entry shows the new date without
any private data or actions while waiting for a fresh projection. WidgetKit
controls delivery and can delay updates. There is no timer,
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

## For developers

Open `Jigsmith.xcodeproj` with Xcode and run **Jigsmith** on an iOS 17 or
newer simulator. The shared scheme builds the embedded **JigsmithWidgets**
extension and has a test plan for the model and UI suites.

The project is checked in. Changing file membership requires
[XcodeGen 2.44.1](https://github.com/yonaskolb/XcodeGen/releases/tag/2.44.1)
and `ios/generate.sh`. Edit `project.yml` and regenerate in the same commit.
Build products, simulator captures and test results belong outside the checkout.
The icon and logo follow the [brand guide](../docs/brand/BRANDING.md). Paper,
ink and panel colors follow `web/gallery/tokens.css`.

Override `JIGSMITH_BUNDLE_ID`, `JIGSMITH_APP_GROUP` and `DEVELOPMENT_TEAM`
in the ignored `ios/Local.xcconfig` or in a build invocation. Register a
separate extension ID ending in `.Widgets`. Both profiles need the same App
Group and the shared `.widgets` Keychain group. Only the app gets the
foreground Keychain group. Simulator signing does not verify a distribution
profile. Keep credentials and provisioning files out of source control.

### Default sign-in website

In GitHub, open **Settings → Secrets and variables → Actions → New
repository secret**. Name it `JIGSMITH_WEBSITE_URL` and enter the HTTPS
origin of the [mobile-enabled Jigsmith server](../docs/mobile.md), such
as `https://jigsmith.example.org`. An explicit port is fine. Use the app
website, leaving out credentials, paths, queries, fragments and tokens.
The sign-in screen keeps this address out of view. iOS can show the
domain during browser authentication, and anyone with the installed app
or the download can read the URL from its Info.plist.

Run **Actions → iOS → Run workflow** on a trusted branch. Only manual
runs read the secret. Select the Release Simulator app option to keep
the `Jigsmith-Simulator` download for seven days. Extract the ZIP and drag
`Jigsmith.app` onto a running Simulator. The device archive is unsigned.
This workflow does not publish an app or deploy the server.

With the secret unset, **Advanced** offers self-hosted sign-in only.
Local builds and pull request checks use that same behavior. A malformed
setting stops the manual build. Changing or removing the secret takes
effect in the next build. Existing devices keep using the site they
signed into until sign-out. An expired session offers to reconnect to
the original site and keeps hosted sign-in free of address fields.
