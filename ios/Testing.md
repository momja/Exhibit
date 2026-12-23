# Verify Jigsmith on iPhone and iPad

Run these commands from the repository root. They target disposable local
resources. Don’t feed a real account, a remote database, tokens or a paid
provider to this setup. [For device and release checks](Release.md) use
a separate, signed build.

## New Mac

Install Xcode with the iOS platform, an iOS Simulator runtime, the command
line tools, Go 1.25.7, Node 24 with npm, and Python 3 with venv and pip.
Select the full Xcode installation and finish its first launch. The checked-in
project needs no generator to build. The integration run used macOS 27 on
Apple silicon, Xcode 27.2 (27B52), Swift 6.4.2 and Node 24.24.0. It targets
iOS 17.0 with complete concurrency checks. Repeat on the oldest available
runtime as well as the newest. A deployment target doesn’t exercise the
older runtime.

```sh
set -eu
umask 077
export GOTOOLCHAIN=go1.25.7
xcodebuild -version
xcrun swift --version
xcrun simctl list runtimes available
xcrun simctl list devices available
go version
node --version

mkdir -p /tmp/jigsmith-review
QA="$(mktemp -d /tmp/jigsmith-review/ios.XXXXXX)"
export QA
python3 -m venv "$QA/tools"
"$QA/tools/bin/python" -m pip install 'fonttools[woff]' 'moto[server]==5.1.19'
npm install --prefix "$QA/pi" --ignore-scripts --engine-strict @earendil-works/pi-coding-agent@1.10.0
export PATH="$QA/tools/bin:$QA/pi/node_modules/.bin:$PATH"
export PI_BIN="$(command -v pi)"
pi --version
make build
npm ci --prefix e2e
(cd e2e && npx --no-install playwright install chromium)
export CHROMIUM_TEST_BINARY="$(find "${PLAYWRIGHT_BROWSERS_PATH:-$HOME/Library/Caches/ms-playwright}" \
  -name chrome-headless-shell -type f -path '*/chromium_headless_shell-*/*' | sort | tail -1)"
test -x "$CHROMIUM_TEST_BINARY"
```

Use the Playwright build printed by the install command if several revisions
are present. This uses [Pi 1.10.0 for source installs](../docs/agent.md#pi-runtime-compatibility).
The launcher finds `pi` on `PATH` and runs it with a disposable home.
Only the model endpoint is simulated. The manager, prompts, tools, artifact,
versions, quota checks and save routes are real. Run `-mock-model=false` to
verify keyless behavior with no configured model. The launcher builds its
own environment, so an ambient provider key won’t enable a paid test.

## Build, inspect and install

```sh
ios/verify.py --create iPhone --archive --evidence "$QA/phone"
xcrun xcresulttool get test-results summary --path "$QA/phone/Tests.xcresult"
```

Copy the **Dedicated UDID** printed by the verifier into `UDID`. It creates
a device named `Jigsmith QA …` and prefers iPhone SE (3rd generation). To
select an installed version supply `--runtime 26.0`, for example. Use
`--create iPad` for a second device. It prefers iPad mini (5th then 6th
generation) where supported. Check the printed device type and runtime.
Use `--udid "$UDID"` with a **new**
evidence directory for subsequent builds. Never pass an unrelated device
or the ambiguous value `booted`. `--temporary` removes only a device
created in the same invocation. Reserve that flag for unattended runs.

The verifier builds scheme **Jigsmith**, runs the shared test plan, inspects
both products and installs the app. It checks Simulator entitlements,
App Intents metadata and authentication policy, the extension point, privacy
manifests, deployment target, device families, Spanish resources and the
app's localized Local Network purpose. Test the permission on hardware.
Open the result bundle in Xcode for onboarding and render attachments.
For a real local date change, add `--release-simulator`. After the Debug
tests this builds and installs the Release app with no test bundle or
time-zone override. The verifier checks sharing entitlements for every
architecture in both Simulator products, including universal builds.
`--archive` adds a generic arm64 iOS Release archive **without signing**.
The [macOS workflow](../.github/workflows/ios.yml) uses the same verifier.
See [project generation](README.md#for-developers) before changing targets.

### Check the sign-in website

The UI tests run both setup screens using a fictional website and an
empty setting, including Spanish at large type. They never contact the
configured website. The verifier checks the app's website against its
source plist and checks that the widget has no website setting.

For an installed check, use the [manual iOS build](README.md#default-sign-in-website)
with a disposable website. Check the following on iPhone and iPad.

1. The standard screen offers **Sign in to Jigsmith** with no URL or
   address field, including in VoiceOver. Cancel browser sign-in and
   try again. iOS may show the domain. Verify the account, device and
   permissions on the confirmation page. The verified address appears
   only after expanding **Connection details**.
2. In **Advanced**, **Use another account** works without a server field.
   **Use a self-hosted server** reveals an empty field. Enter a URL with
   a path and press Go. Check the error. **Back** clears the custom
   address, error, private sign-in choice and any pairing code.
3. Sign in using the default. Check that the address stays out of
   Settings, privacy, widget approval and chat consent. Install a build
   with a different or empty default. Confirm the original account and
   library are still active. Sign out and check the new launch screen.
4. Repeat with a self-hosted account. Its address should remain visible
   in Settings. In a build with no website, **Advanced** opens the
   self-hosted form directly.

## Pair and run the installed product

```sh
: "${UDID:?Set this to the dedicated Simulator ID printed above}"
go build -o "$QA/iosserver" ./dev/iosserver
"$QA/iosserver" -udid "$UDID"
```

Wait for **Ready**. Copy the printed run directory and launcher PID into
`RUN_DIR` and `LAUNCHER_PID` in a second terminal. Use the same `QA`,
`PATH` and Node version as above. The test CA is trusted only inside this
Simulator. It expires in one day. Sign in as `iris` with `sample-iris-only`.
Two empty libraries use `sam` and `lee` and the same disposable password
pattern. The five [samples](../dev/samples/README.md) belong to iris.

1. Launch the local build and tap **Advanced**. Enter
   `https://localhost:19443` and tap **Sign in to Jigsmith**. Cancel,
   confirm the address remains and try again. Check the account, device
   and permissions. Expand **Connection details** to verify the server.
   Connect.
2. Open Reading List in Safari. Sign in to the website if requested. Confirm
   the app page and the sandboxed tool both render and the tool reads its
   saved books. The render host is `https://127.0.0.1:19444`. Never turn off
   ATS or install this root on the Mac. Use `-port N` and set
   `JIGSMITH_IOS_PORT=N` in the second shell to move the pair to N and N+1.
3. Use [the pairing and installation guide](README.md#put-a-tool-on-the-home-screen)
   for the human steps. Verify that Add Widget shows a synthetic example
   and Edit Widget lists only active approvals. Terminate Jigsmith after
   setup. A preview or a direct intent invocation cannot verify the tap.

For interactive capture with a device panel, use the `agent-device` path
bound to this QA device. Supply it as `--driver "$DRIVER"` with `--udid` to
the verifier to launch and pause for the steps above. Return to the Home
Screen before pressing Return for a capture. Without a driver, use Simulator
and its screenshot and recording controls. Keep results outside the checkout.

## Browser and Home Screen together

```sh
: "${RUN_DIR:?Use the directory printed by iosserver}"
: "${QA:?Use the same external evidence directory as the build}"
export NODE_EXTRA_CA_CERTS="$RUN_DIR/test-root.pem"
function run_mobile_journey() {
  local proof="$QA/$1"
  mkdir -p "$proof"
  node e2e/mobile.mjs "$RUN_DIR" "$proof" "$1"
}
```

Use Bash or zsh. The harness verifies the leaf against this run’s CA,
pins its public key for an isolated Chromium process, and signs in as iris.
Use the same local day and time zone in Chromium and Jigsmith during
Water. Use one tool of each name per run. Start with clean test data
and perform these journeys in order. Each waiting assertion allows three
or four minutes for action on the real Home Screen.

1. **Water.** In **New tool** ask “Make me a water tracker with a goal of
   eight glasses and a one-tap button.” Allow the turn. Check all sizes,
   simulate a tap and approve. Compare the code under **Allowed on this
   device** in chat, the tool screen and the system picker. Install two
   placements with that code, small and medium.
   Close the app. Start `run_mobile_journey water-watch`. It adds a glass
   yesterday by using the full tool with a fixed browser clock, then opens
   a live tab for today. When it says it’s waiting, record the Home Screen.
   Tap one control, wait for 1/8 in both copies and the browser, then tap
   the other for 2/8. Stop recording. Expect exactly two action POSTs and
   two receipts. The harness saves a browser video and three screenshots.
   Tap the background to reach Water. Return to **Modify**, ask “Make the
   goal ten and show this week.” Confirm 2/10 and the weekly series. Run
   `run_mobile_journey water-revised`. The browser verifies both days and
   adds today’s third glass. Return to the app. The preview and installed
   copies should reflect 3/10 on refresh.
2. **Existing tool.** In Reading List choose **Ask for a widget** and ask
   for a Home Screen page advance. Alternatively, `run_mobile_journey
   contract` installs the same definition with the owner API and checks
   the initial preview. Do either before the first advance. Approve Reading
   List after checking the current book filter and the page limit in
   **Review access**. Edit one placement to use it and verify Water stays selected on
   the other. Run `run_mobile_journey reading-watch`, close Jigsmith and
   advance one page. The live browser must change 142/190 to 143/190 with
   only `b1.read` changed. Check Run Log using the independent expanded-date
   fixture in `TestRunLog` and the malformed, empty, future and DST cases.
3. **Reordering.** Run `run_mobile_journey checklist-create`. Approve
   Weekend tasks and install it. `run_mobile_journey checklist-watch`
   reorders two rows in the browser. Tap **Read a chapter** in the original
   widget. Run `run_mobile_journey checklist-rename`. The original **Plan a
   walk** control must now revert without changing the renamed item. Refresh
   and run `run_mobile_journey checklist-recovered`. Tap **Plan a hike**.
4. **Beyond the templates.** Ask in **New tool** for “A savings goal of
   500 fictional credits with two deposit buttons for 5 and 20 and a
   seven-day trend.” Confirm that **Review access** shows both fixed
   amounts, labels and entry limits. Install a large size. Run `run_mobile_journey
   savings-watch` and make the two entries in order. Inspect 0, 5 and 25,
   two unique events and the seven-day trend. No payment service is involved.
5. **Editing.** `run_mobile_journey editor` creates Desk Water, tests
   keyboard access, inert preview, another writer, comparison and recovery.
   Also open a tool on the phone, select Medium, switch to Safari, make a
   change and switch back immediately. Keep the selected size, see the new
   saved number and simulate once. The simulated value must stay in preview.
6. **Revoke last.** With just one iPhone enrolled on iris, run
   `run_mobile_journey revoke`. This checks web Settings and reloads it
   after revocation. Contact the server again from the phone. Confirm
   reconnect, no reusable picker choice and no further successful writes.
   Connect as sam with **Use another account**. No iris tools or placements
   may follow. Repeat with a new launcher on a second port for origin
   isolation. Test a keyless template on a fresh `-mock-model=false` run.

## VoiceOver

Use a fresh checklist with two different rows and a tracker with one
button. Install both, note the saved values and close Jigsmith.

1. Turn on VoiceOver in **Settings** → **Accessibility**. Optionally
   enable **Caption Panel**. Check the title, values, rows and chart in
   order. Activate a previously displayed toggle. If the old intent runs,
   it must redraw without sending a change. A fresh link should open the
   correct native tool. No link may supply an operation or write.
2. Under **Widget controls**, select a size if offered. Review the row
   name and proposed change. Cancel. Check the open browser and receipt
   count. Try the separate simulated preview too. Neither should save.
3. While a confirmation is visible, rename or change the row from the
   browser. Confirm the old change. Check for a conflict, no false success
   and no additional receipt. Choose **Refresh widget**, listen to the
   current row, then confirm it. Expect one receipt and exactly that
   change in the open browser and the installed widget.
4. Repeat with the tracker and **+1 glass**. Try hiding details and
   pausing access. Neither should leave an active choice. Close Jigsmith
   and turn off VoiceOver. A cached arrow can open Jigsmith once while the
   system redraws. Close Jigsmith again and verify that a fresh direct tap
   saves once with no app launch. Restore any other accessibility settings.

To watch the tracker in one open browser, start a fresh plain login
server with `-mock-model=false`. Sign in as iris. Choose the **Water**
template, keep eight glasses and select the bar. Approve, install and
close Jigsmith before the first save. Run `run_mobile_journey water-confirm`.
Check zero, tap **+1 glass** for one and enable VoiceOver. Cancel once
and verify that the count is still one, then confirm for two. Turn
VoiceOver off and follow step 4 for three. Keep the same local day.
The observer checks the count, chart and exact saved state at each step
and allows 15 minutes between increments. It never reloads or saves.

## App snapshots

With the account sheet open, return to the Home Screen. On iPad, touch
and hold Jigsmith in the Dock and choose **Show All Windows**. On iPhone,
use the app switcher. The preview should show only the Jigsmith mark.
Return to the app and verify that the sheet is still open. Repeat with
a draft, then close the app after backgrounding. Record a cold start
from a widget link. Inspect the transition for previous account data.
After signing out, wait for the widget to reload and repeat. It should
show an unnamed reconnect prompt that opens the connection screen.

## Operator pairing on a legacy server

For a separate loopback-only test, stop the previous launcher and run
`"$QA/iosserver" -legacy-pairing -udid "$UDID"`. This deliberately
enables the [proxy-only mode](../docs/mobile.md#legacy-proxy-only-deployments)
on a temporary server with five samples, no login accounts, no model,
no scheduled provider and no MCP service. Anyone with access to those local
ports has owner access in a browser. Use this test on a trusted Mac only.

Open **Advanced** in the local build, enter the printed server address
and tap **Sign in to Jigsmith**. Expect a code field with no
browser approval or automatic pairing. In another shell at the repository
root, set `RUN_DIR` to the new directory and `APP_ORIGIN` to the exact
printed HTTPS app origin, including its port. Use a private terminal.

```sh
function test_mobile_operator() {
  DATA_DIR="${RUN_DIR:?Use the test directory}" \
    APP_ORIGIN="${APP_ORIGIN:?Use the printed app origin}" \
    MOBILE_LEGACY_PAIRING=1 bin/server mobile "$@"
}
test_mobile_operator code
```

Use `test_mobile_operator cancel` to withdraw a code before entry. Check that
the cancelled code fails and `test_mobile_operator list` stays empty. Issue
a fresh code and connect. Check the five tools and **Server owner** in
Settings. The code expires in five minutes and cannot be used again.
Create and approve a template. Install it, tap a control, then tap its
background. Safari should open that same tool with the saved change.
Use `test_mobile_operator list`, then `test_mobile_operator revoke DEVICE_ID`
with the returned ID. Try the background again. Check that the app shows
the reconnect screen and the widget clears on contact.
Keep the operator output and codes out of captures. End the run with Ctrl-C.

## Optional live scheduled source

The offline regression tests cover refresh and denial with a local provider.
For a real outgoing read, use a new launcher with
`-scheduled-sample -mock-model=false`. Set `RUN_DIR` and
`NODE_EXTRA_CA_CERTS` again. This allows the server to contact
`https://raw.githubusercontent.com`. The harness asks for the account’s
origin approval and relay grant, then schedules a public GET for a pinned
copy of the repository’s reading-list sample. No provider account is needed.

1. Run `run_mobile_journey schedule-create`. Check the browser and pair
   the phone. Open **Shelf report**, review its read-only field, approve
   and choose it on the Home Screen. Expect 142 pages and the local date
   and time of the save. Leave it visible for two minutes. The timestamp
   must stay fixed until the next confirmed save.
2. Run `run_mobile_journey schedule-deny`. It withdraws the tool’s relay
   grant. Reopen the tool, check **Your scheduled sources** and refresh
   the widget. Expect a failed attempt, the same last success and 142 pages.
3. Choose **Stop schedule**, confirm and run `run_mobile_journey
   schedule-stopped`. Check that the source is gone and the value remains.

The harness uses Node 24’s SQLite module to move only the test job’s due
time in the launcher's disposable database. Allow up to 90 seconds per
tick. The real server claims the job and checks the grant. The assertions
require a single uncached provider GET across both attempts and zero model
usage. This test is optional in environments without public network access.

## Failure drills

Use only the printed test directory and launcher PID. Keep the production
binary unchanged. The one-shot markers are consumed by the local TLS proxy.

| Arrange | What to check |
| --- | --- |
| `touch "$RUN_DIR/drop-action"` then use one control | The server commits and the proxy loses that 200 response. The widget must keep the last confirmed value and show uncertainty. Close and reopen Jigsmith. Refresh the tool and check the receipt. One operation, one write, one increment. |
| `touch "$RUN_DIR/delay-projection"` then **Refresh widget** | The next projection response waits six seconds. A timeout retains prior confirmed data and shows failure. No new action. Retry, then check a later refresh. |
| `kill -USR1 "$LAUNCHER_PID"` | Only the child Jigsmith server restarts. Confirm access and history persist. A partially completed sign-in should be restarted. |
| `run_mobile_journey review-change` while Water’s approval sheet is open | Pause access first if already approved. The browser changes the upper limit from 100 to 99 or back. Attempt the original approval. Expect 409, no grant and **Review no longer valid**. Go back to the preview. Review the new limit and explicitly approve it. |
| Web **Settings** → revoke | Older controls and picker entries fail closed after contact. Also check an expired or rotated credential with `TestDeviceAuth` and a disabled account with `TestHomeAuthorizationDuringWrite`. |
| While one editor has an unsaved change, save a different one elsewhere | Reloading the browser data or comparing a definition requires a decision. Check partial navigation, stale events and the original dirty input. |
| Close the launcher after a successful sync | Use an installed control during the outage. Check the last confirmed value, the failure state and local sign-out. Restarting the launcher creates fresh data and a new CA. |

For a date change, build Debug for Simulator only. Set the app launch
environment `TZ` to `America/Los_Angeles`, open Water and record its date
and value. Choose a zone on a different date such as `Pacific/Auckland`
or `Pacific/Kiritimati`. Arm the delay, relaunch with the new `TZ` and
tap the previously displayed control while the new projection is in flight.
Check that the old tap didn’t submit a write for either day. Confirm the
new day, return to the original zone and compare history. Clear the launch
override afterwards. Only Simulator Debug propagates this override to the
separate widget host. The Simulator status bar can still show the Mac’s zone.
`TestCivilTime`, `TestDailyReferencePinsZoneOnSameDate` and
`testZoneChangeRejectsDisplayedActionBeforeNetwork` exercise exact
calendar boundaries and a zone change even on the same date.

### Live midnight

Use a fresh keyless run. For a Release installation, leave the Simulator
and browser on the Mac’s local time zone and wait for local midnight.
Alternatively, use Debug and set the app’s `TZ` to a zone approaching
midnight. Create Water from the daily template, keep 8 as the goal, approve,
install, close Jigsmith and tap once. Confirm 1 of 8. During the last ten
minutes of the same date, use that zone in the second terminal, for example
`TZ=America/Chicago run_mobile_journey water-midnight`. Leave the original
tab open. This check only reads saved state and observes the page.

The browser should roll over to 0 of 8 with yesterday still at 1. The
installed widget may show the new date and ask to open Jigsmith until a fresh
projection arrives. To exercise this fallback, arm `delay-projection` just
before midnight. If the system still shows the old control, try it and verify
there’s no new receipt. Wait for a fresh 0 of 8 or open Water, refresh it and
close the app again. When prompted, tap the new control once. The browser and
server should now have exactly one glass on each day and the server should
have two receipts. Clear the app’s `TZ`. The automated browser test in
[the state suite](../e2e/specs/state.spec.ts) jumps a stale tab over a skipped
midnight. `TestDailyExpiryAcrossOffsetChanges` also covers repeated hours
and a skipped date.

## Regression commands

Run in the first shell environment, without `-short`. Moto is a disposable
S3 emulator. Choose a free loopback port. Neither cloud credentials nor a
running production service are needed. Keep JSON logs private. Some tests
print complete fixtures on failure.

```sh
(
  export JIGSMITH_TEST_S3_REGION=us-east-1
  export JIGSMITH_TEST_S3_ACCESS_KEY_ID=jigsmith-temporary-test
  export JIGSMITH_TEST_S3_SECRET_ACCESS_KEY="$(openssl rand -hex 24)"
  port="$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')"
  export JIGSMITH_TEST_S3_ENDPOINT="http://127.0.0.1:$port"
  moto_server -H 127.0.0.1 -p "$port" >"$QA/moto.log" 2>&1 &
  emulator=$!
  trap 'kill "$emulator" 2>/dev/null || true' EXIT
  curl -fsS --retry 10 --retry-connrefused --retry-delay 1 "$JIGSMITH_TEST_S3_ENDPOINT/" -o /dev/null
  go test -json -count=1 -p 3 ./... > "$QA/go.ndjson"
  go test -race -count=1 -p 2 -run 'Test(Home|Scheduled|Mobile|DeviceAuth|LegacyEnrollment|MCPHome|PiHome|StableRows|Contract|CivilTime|SkippedMidnight|DailyExpiry|DailyHistory|DailyReference|StatePrincipal|StateChange|StateEvents|CompareState|RunLog|ReadingList|.*AgentScope|.*OwnerScope|.*LoginAdapters|DeviceLogs)' \
    ./internal/store ./internal/api ./internal/homewidget ./internal/agent ./internal/logging
)
python3 - "$QA/go.ndjson" <<'PY'
import collections, json, sys
events = collections.Counter()
for line in open(sys.argv[1]):
    row = json.loads(line)
    name = row.get("Test", "")
    if row["Action"] in ("pass", "fail", "skip"):
        group = "package" if not name else "subtest" if "/" in name else "test"
        events[group, row["Action"]] += 1
        if row["Action"] == "skip":
            print("Skipped", row["Package"], name or "(package)")
print(events)
PY
go test ./internal/api -count=1 -run 'Test(PiHome|ScheduledHomeSnapshot|MobileChat)'
go test ./internal/store -count=1 -run TestMobileUpgradeAndColdRestore
for f in FuzzDefinition FuzzSavedDocument; do
  go test ./internal/homewidget -run '^$' -fuzz "^$f$" -fuzztime 60s -parallel 2
done
(cd internal/agent/ext && node --test --import ./testdata/register-hooks.mjs *.test.ts)
(cd web/gallery && node build.mjs && node --experimental-vm-modules --test *.test.mjs)
make e2e
```

The default Playwright configuration omits the [local two-engine share
suite](../e2e/README.md). Run it separately. It needs three free ports and
writes screenshots and measurements outside the checkout.

```sh
(cd e2e && npx --no-install playwright install webkit)
JIGSMITH_E2E_APP_PORT=18380 JIGSMITH_E2E_RENDER_PORT=18381 \
  JIGSMITH_ATTRIBUTION_EVIDENCE="$QA/attribution" \
  npm test --prefix e2e -- --config attribution.config.ts
```

The WebKit project intentionally skips the Chromium clipboard grant.
A separate case tests native clipboard behavior on both engines.

Check that skipped packages have no tests. Investigate any other skipped case,
especially missing Chromium, Pi or S3. Repeat `make build` after changing
embedded assets. For timing, use the render measurements and attachments
in the test bundle. In Console, filter subsystem `com.momja.Jigsmith`,
category `HomeScreen`. Compare `event`, `elapsed_ms` and `cache_s` with
server method, redacted route, status and duration. A value of -1 means
unavailable. Use Instruments for extension footprint and terminations.
Measure again on physical hardware before setting a memory budget.

## Cleanup and evidence

Use Ctrl-C in the launcher terminal and check that its run directory is gone.
Delete only the new QA simulators by their exact names and IDs in the
Simulator device manager. Keep the test bundle, redacted captures and review
notes outside the checkout. Include the exact commits, server options,
OS builds, browser and device families, missing prerequisites, requests per
interaction and any manual steps in the PR. Inspect every frame for secrets,
real identifiers or other apps before attaching it. Don’t upload the run
directory, DerivedData, system logs, account or browser storage.
