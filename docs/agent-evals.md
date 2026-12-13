# Agent evals

`exhibit-eval` measures how well the built-in artifact agent builds artifacts,
so a change to the system prompt, the model or the tool set can be compared on
the same work before it ships ([Exh-56m0](../.tickets/Exh-56m0.md)). It is a
development tool. Nothing in it is reachable from the production server.

```sh
# Free: the mock LLM exercises the harness end to end.
go run ./cmd/exhibit-eval run -o /tmp/eval-smoke evals/smoke/suite.yaml

# Real models: keys come from a KEY=VALUE file, never the command line.
go run ./cmd/exhibit-eval run -env-file ~/.config/exhibit-dev/opencode.env \
  -variants baseline,design-system -cases water-tracker,trail-map \
  evals/artifacts/suite.yaml
```

Each run writes a directory (default `evals/results/<suite>-<time>/`, ignored
by git) holding `report.html`, `summary.md`, `results.json`, `server.log` and
one folder per conversation.

## Evolving the role prompt

`exhibit-eval evolve` searches for short additions to one variant's role.
It only writes evaluation files. The production prompt stays unchanged.
Build the assets once with `make assets` and use the pinned Pi as above.

Try a free run first. The mock returns scripted artifacts, so the control
should win on ties. This exercises the search loop and reports, but cannot
demonstrate a quality gain.

```sh
go run ./cmd/exhibit-eval evolve -base mock -chromium off \
  -holdout meal-plan-question -o evals/results/evolve-smoke evals/smoke/suite.yaml
```

For a real experiment, choose the holdout **before** looking at the scores.
Reserve different kinds of requests and keep near-duplicates together.
The following example trains on two cases and reserves one. It makes 22
agent conversations, up to 22 judge calls and one model mutation call.

```sh
go run ./cmd/exhibit-eval evolve -env-file ~/.config/exhibit-dev/opencode.env \
  -base baseline -cases water-tracker,trail-map,habit-tabs -holdout habit-tabs \
  -generations 2 -population 5 -seed 1 -model-mutation \
  -o evals/results/first-search evals/artifacts/suite.yaml
```

`-cases` selects the whole experiment, including the required `-holdout`
subset. Omit `-cases` to use the whole suite. Both partitions need at least
one case. The conversation count is
`repetitions × (generations × population × training cases + 2 × held-out cases)`.
Each conversation may have several turns. Start small and increase `-reps`
for noisy models. `-parallel`, `-no-judge`, `-chromium`, `-keep-work` and key
handling work as for `run`.

### How the search works

- Every generation runs the unchanged control and its challengers on the
  same cases and repetitions, with the same model, thinking level and tools.
  The resolved base role includes any file override and appended guidance.
  Each challenger adds at most four paragraphs. Exhibit still adds its
  normal session and data-handling instructions.
- Generation one samples individual paragraphs from
  [the starting pool](../internal/agenteval/prompts/genes.md). Later generations
  keep the strongest challenger, combine guidance from the top two when
  possible, and add, replace or remove paragraphs in their descendants.
  A prompt appears at most once per generation. The population includes
  the control and ranges from 4 to 11 with the built-in pool. To try your own
  guidance, use `-pool path/to/guidance.md` with one distinct instruction per
  paragraph, separated by blank lines. Include at least `population - 1`
  paragraphs. The defaults are 5 prompts and 2
  generations. The seed controls local breeding given the same rankings.
- Optional `-model-mutation` gives one slot per subsequent generation to
  a new addendum proposed by the base model through a tool-free Pi call.
  It sees the role, the best challenger's guidance and aggregate training
  scores and failure counts. Case text, artifacts, judge prose and held-out
  results stay out of that call. A malformed or duplicate elite proposal
  stops the round. Model calls are stochastic even with a fixed seed.
- Fitness averages scores over all scheduled conversations. Each score is
  the weighted mean of applicable check pass rate (weight 2), consistency
  (1), judge overall (2) and fraction of requirements met (2). Omit judge
  terms when disabled and requirements when absent. A failed conversation
  scores zero even if it saved an artifact. A missing trial, missing enabled
  grader or entirely failed control stops the round. Shorter additions win
  ties.
- The strongest challenger from the last generation faces the control on
  the held-out cases. For a recommendation it must strictly beat the control
  on fitness and match or improve mean check pass rate in **both** the last
  training round and validation. Both prompts must complete every conversation
  in those rounds. Otherwise the control remains selected.

### Continuing a search

Use `-train-only` to run a bounded batch without opening the holdout.
Repeat with `-resume` and a higher **total** generation target. Omit
`-train-only` when ready for the final comparison.

```sh
go run ./cmd/exhibit-eval evolve -base mock -chromium off -holdout meal-plan-question \
  -o evals/results/batches -train-only -generations 1 evals/smoke/suite.yaml
go run ./cmd/exhibit-eval evolve -base mock -chromium off -holdout meal-plan-question \
  -o evals/results/batches -resume -generations 3 evals/smoke/suite.yaml
```

Use an empty directory for a new search and a single writer per directory.
Keep the suite, split, prompt, seed, population, grading and mutation settings
and binary paths fixed. Keep the same binary versions too, since paths alone
cannot detect upgrades. A canceled or failed round leaves its files for
diagnosis. Resume starts that round in a fresh directory and can incur the
cost again. Once validation starts, the training population is frozen even
if validation is interrupted. For another experiment use a fresh holdout.

Open `evolution.md` for rankings, parents, costs reported for completed
rounds, links to the exact role files and each harness report. The atomic
`evolution.json` checkpoint records the lineage and scores. After validation,
`challenger.md` and `selected.md` are complete role overrides suitable for
`system_prompt_file`. Clear any inherited `system_prompt_append` when reusing
them. Compare the additions to the control, inspect per-case regressions,
review model-generated instructions for conflicts, and confirm promising
results on fresh cases before proposing a production edit. A small gain on
one split can be noise.

## How a run works

For every variant the runner boots an isolated Exhibit **in process**: its own
SQLite file and blob directory, the real API router, and a real
`agent.Manager` whose Pi sidecars load the production tools extension. The
agent therefore saves through the same HTTP API it uses in production, under
the same scoped credential, so the eval measures what a user would get rather
than a re-implementation of it.

Each case then runs as one conversation: a session in create mode, the prompt,
and each follow-up after the previous turn settles. When the agent calls
`ask_user`, the harness answers with the case's `question_reply` (there is
nobody at the keyboard) and counts the question. Afterwards it reads the
artifact, widget and self-contained export back through the API and scores
them three ways:

1. **Deterministic checks** (`internal/agenteval/checks.go`), free and identical
   across variants.
2. **A browser pass** in headless Chromium (`browser.go`), when one is found.
3. **A model judge** (`judge.go`), when the suite configures one.

Use the pinned Pi (`PI_BIN` or `-pi`), the one the `Dockerfile` installs. A
different Pi version can behave differently and make variants incomparable.

## Writing a suite

```yaml
name: artifacts
defaults:
  timeout: 10m            # per conversation, follow-ups included
  repetitions: 1          # model output varies; raise this to reduce noise
  question_reply: "..."   # answer to ask_user; has a sensible default

judge:                    # optional
  provider: opencode-go
  model: claude-haiku-5-5 # must accept images to see the screenshots
  thinking: low
  # rubric_file: my-rubric.md   replaces prompts/judge_rubric.md
  # screenshots: false          for a text-only judge model

variants:
  - name: baseline
    provider: opencode-go       # any provider agent.ProviderKeyEnv knows
    model: deepseek-v4.1-flash
    thinking: medium
    # api_key_env: MY_KEY       default: the provider's usual variable
  - name: design-system
    extends: baseline           # inherit, then override
    system_prompt_append: "@prompts/design-system.md"
  - name: terse-role
    extends: baseline
    system_prompt_file: prompts/terse-role.md
  - name: no-edit-tool
    extends: baseline
    exclude_tools: [edit_artifact]
  - name: with-new-tool
    extends: baseline
    extensions: [tools/screenshot.ts]

cases:
  - id: water-tracker
    prompt: |
      Build me a water intake tracker ...
    followups: []               # later messages in the same conversation
    requirements:               # the judge marks each one met or not
      - Adds 250 ml with a single tap or click
    expect:                     # deterministic, see below
      bar: band                 # band (default) | overlay | any
      widget: true              # default true
      persistence: true         # must (true) or must not (false) save data
      must_match: ['localStorage']
      must_not_match: ['alert\(']
      tools_used: [edit_artifact]
      tools_not_used: [write_artifact]
      widget_must_match: ['(?i)cleo']   # patterns over the saved widget
      no_new_origins: true      # seeded cases: reach no origin the seed did not

  - id: water-live-sync         # starts on an existing artifact
    seed:
      source: seeds/water/source.html
      widget: seeds/water/widget.html   # optional
      state: seeds/water/state.json     # optional: a JSON object of localStorage keys
    prompt: |
      When Ben adds a cup on his phone, my screen doesn't change until I reload.
```

Relative paths resolve against the suite file. An unknown key is an error, so a
misspelled field cannot silently fall back to a default.

### Seeded cases: changing a tool that already exists

Most real agent work is a change to a tool someone already has, which a
new-artifact prompt never tests. A case with `seed` stores its starting
artifact through the API before the session starts: the source, the widget if
there is one, and every saved-data key. A string value in `state` is stored as
it is; anything else is stored as its JSON text, the way an artifact calling
`JSON.stringify` would have written it. The session then opens on that
artifact, as it does when someone presses Edit with agent. Every run gets a
fresh copy. The judge is told the tool existed already, so it does not mark
down design choices nobody asked to change. Seeded cases get two extra checks
(below).

`evals/artifacts/seeds/` holds tools taken from a real library: a plywood cut
optimizer written before the current guidance (dark only, keeps nothing), a
two-person water tracker that saves data but has no `storage` listener, and an
Excalidraw pinboard that opts in to overlay. People's names are anonymised and
the saved data is made up. To add one, export the tool's source (and widget),
remove anything personal, and write synthetic `state.json` in the shape the
tool reads. Never commit someone's real saved data: the repository is public.

### What each variant knob changes

- `system_prompt_file` replaces the **role** half of the system prompt
  (`internal/agent/prompts/role.tmpl`), exactly as `SYSTEM_PROMPT` does in
  production. The capability, mode, question and data-contract paragraphs are
  still appended. The report records each variant's full system prompt.
- `system_prompt_append` adds text after the role prompt, default or replaced.
  It is the cheapest way to test one instruction. `@path` reads a file.
- `exclude_tools` is Pi's `--exclude-tools`; `extensions` loads extra Pi
  extension files after the exhibit tools, for trying a new tool. Both reach
  Pi through `agent.Config.ExcludeTools` / `ExtraExtensions`, which production
  leaves unset.
- `provider`, `model` and `thinking` select the model as the instance's own
  key does (platform mode, with model identity not redacted).

## What is measured

### Deterministic checks

Each check is pass, fail or skip (does not apply). They read source text, so an
artifact that does the right thing in an unusual way can fool one. Their value
is that they are free and repeatable.

| check | passes when |
|---|---|
| `document_basics` | doctype, `<title>` and viewport meta are present |
| `dark_mode` | declares `color-scheme: light dark` and has a `prefers-color-scheme: dark` block |
| `colors_in_custom_properties` | custom properties exist and at most 3 color literals sit outside them |
| `artifact_bar` | follows the bar advice for the case: an `overlay` case opts in with `<meta name="exhibit-bar" content="overlay">` and uses `var(--exhibit-bar)`; a `band` case does not opt in (the detail names its own fixed bottom controls when it wrongly does) |
| `storage_contract` | an artifact that writes localStorage listens for `storage` and never reads `event.storageArea`; skipped without saved data |
| `pinned_dependencies` | every external script, stylesheet and module import has an exact `x.y.z` version; Google Fonts exempt; skipped with none |
| `widget` | a widget was saved, or not, as `expect.widget` says |
| `persistence`, `matches:`, `avoids:`, `uses:`, `widget matches:` | the case's own `expect` fields |
| `seed_changed` | a seeded case's source or widget differs from the seed |
| `no_new_origins` | with `expect.no_new_origins`, the result names no network origin (in attributes, CSS or script strings) that the seed did not; catches a homemade sync relay where the platform already syncs |
| `keeps_saved_data` | the source still names every saved-data key the seed had, so what the person saved keeps loading; skipped when the seed has no saved data |
| `runtime_errors` | no uncaught exception or console error in any screenshot pass (browser) |
| `renders_content` | the page drew text, a canvas, SVG or image (browser) |
| `phone_layout` | no sideways overflow at 390px (browser) |
| `dark_mode_renders` | background or text color actually changes under dark mode (browser) |

### UI consistency

`consistency.go` counts what a consistent design keeps small: stray color
literals, distinct font sizes, families, radii, shadows and spacing values,
`style=""` attributes and style writes from script. Each count maps to 0..1
between a "good" and a "bad" threshold (`consistencyBands`), and the score is
their mean. It is a heuristic about the source. The judge's `ui_consistency`
dimension covers what it cannot see, using the screenshots. Changing the
thresholds makes old reports incomparable.

### Process

Tool calls by name, tool errors, turns, `ask_user` questions, tokens, cost,
duration, and **rereads**: `get_artifact`/`get_widget` straight after a
successful save of the same thing, which the role prompt asks the agent not to
do.

### Browser pass

The exported artifact is served over loopback and loaded at desktop size in
light and dark mode and at phone size, plus the widget at tile size. The
browser is found from `-chromium`, `CHROMIUM_BIN`, `CHROMIUM_TEST_BINARY`, a
Playwright headless shell, or `chromium` on `PATH`; `-chromium off` skips it.
The artifact may reach the network, as it would once its owner approved its
origins.

### Judge

The judge runs Pi once in JSON mode with no tools, so any provider Pi supports
can judge. It receives the prompt, follow-ups, requirements, the source and
the widget (if any) as attached files, the screenshots, and the agent's final
reply, and returns 1–5
scores for `prompt_adherence`, `functionality`, `ui_consistency` and
`visual_quality` plus a verdict per requirement. The rubric is
`internal/agenteval/prompts/judge_rubric.md`. `judge` in the report is the mean
of the four scores mapped to 0..1. `requirements` is the share met, counted
against the case's own list, so a judge that invents requirements cannot raise
it.

The rubric explains how Exhibit runs a tool: localStorage is shared across the
person's devices and another device's change arrives as a `storage` event.
Without that, a judge grades against an ordinary web page and calls a correct
storage listener insufficient. Keep it in step with
`internal/agentguidance` when the platform changes.

A model judge is noisy. Compare variants on several cases and repetitions, read
its reasons, and prefer the deterministic checks where one exists.

## Reading and comparing reports

`report.html` opens with a table per variant (completion, check pass rate,
consistency, judge, requirements, cost, tokens, time, tool use), then a
heat-mapped judge-dimension table, a check-by-variant matrix, and for every
case the variants side by side: screenshots, failed checks with their detail,
the judge's summary and reasons, the agent's reply, and links to the source,
the export and the raw event log.

To compare runs made at different times, merge them:

```sh
go run ./cmd/exhibit-eval report -o /tmp/compare evals/results/artifacts-A evals/results/artifacts-B
```

A variant name present in both is suffixed with `@<directory>`.

## Cost and keys

Every case is at least one full agent conversation plus a judge call. Start
with `-variants` and `-cases` to run a slice, then widen. `-parallel` sets how
many conversations run at once (default 2). Keys are read from the
environment or `-env-file`, handed only to the Pi process that needs them, and
never written to results.
