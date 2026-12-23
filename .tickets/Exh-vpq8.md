---
id: Exh-vpq8
status: in_progress
deps: []
links: []
created: 2026-12-23T00:09:49Z
type: feature
priority: 2
assignee: Max Omdal
tags: [ui, agent]
---
# Show that theme updates keep running when you leave settings

While Update artifact runs, the settings page says only "Agent running…". Leaving is safe, but nothing says so, and returning mid-run shows an idle button that can start a duplicate run. Boil the paint brush beside the status, say the person can leave, and pick the run up again on return.

## Acceptance Criteria

- While a theme update runs, the status shows the boiling paint brush, names the task and says the person can leave. The button is disabled with a still sparkle.
- The page says leaving is safe only once the server has accepted the job.
- Opening or reloading settings during a run shows the same status and follows it to its result.
- A second theme update of an artifact is refused while one runs; a finished one can be retried.
- After three minutes the page says it is still working and keeps following the run.
- Works on phones and desktop, light and dark.

