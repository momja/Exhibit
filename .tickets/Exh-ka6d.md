---
id: Exh-ka6d
status: closed
deps: []
links: []
created: 2026-12-13T19:10:00Z
type: bug
priority: 1
assignee: Max Omdal
---
# Get the Browser regression workflow passing on main

Browser regression has failed on every code push to main since df6fd2b (#317, Nov 29). The last real pass was 4ed67ab (#321). The failing step runs `go test -json` into an artifact, so the job log never names the failing tests, and pull requests run `go test -short`, which skips every Chromium test.

## Acceptance Criteria

When the Go step fails, the job log and step summary name each failing test with its output. The Chromium-backed Go tests and the Playwright journeys pass on main.


## Notes

**2026-12-14T01:30:00Z**

Two Chromium tests kept main red. TestGalleryFilterBrowser/phone clicked the Search tab while already on /search and typed before htmx replaced the field; it now waits for the new, focused field. TestCopyFieldBrowser's keyboard End check never passed in CI, because Chromium moves no caret in a read-only field; the copy field controller now maps unmodified Home and End to the scrollport's edges, and the test checks both. The Go step now prints each failing test to the log and step summary, and TestCopyFieldBrowser is required in check-browser-tests.mjs. The full Browser regression workflow passed on the branch (run 49188117353, 53 Playwright journeys) before rebasing onto docs-only main changes.

**2026-12-16T11:00:00Z**

Main went red again after Exh-sy9s merged (#369): TestMobileConsentBrowser failed on every Browser regression run. At 375x577 with connection details open, CI's Chromium put Cancel's bottom at 515px, past the 501px limit that keeps it clear of the sign-in sheet's toolbar; the page fit the viewport exactly, so nothing could scroll. The compact (max-height 700px) consent layout now uses 8px top padding and drops the submit buttons' extra margins, leaving the form gap between them. Cancel ends at 479px, which leaves room for one more wrapped line of copy.
