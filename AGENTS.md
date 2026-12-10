
# Project Instructions for AI Agents

This file provides instructions and context for AI coding agents working on this project.

## Coding Best Practices
- Follow John Ousterhout's advice, and pull complexity downwards. Write clean, readable code.
- **Naming Conventions:** Good names have two properties: precision and consistency.
  - The greater the distance between a name’s declaration and its uses, the longer the name should be.

## UI Conventions
- **Icons:** all new UI uses **Phosphor Icons**, self-hosted / embedded on the app origin (never a third-party CDN). See `docs/technical_stack.md` §1 (stack table) and §9 (Gallery UI) for the load method and markup pattern.
- **Page scripts:** new scripts in `web/gallery/`, and any script you substantially rewrite, are native ES modules loaded with `<script type="module">`. They import what they use by relative path. There is no bundler, and the build still copies files verbatim. See `docs/technical_stack.md` §9.
- **Updating a page after load:** when a change alters what part of a page shows, the server re-renders that region from its template partial and htmx swaps it in. Page JS dispatches the event that says something changed and does not build the markup. See `docs/technical_stack.md` §9.
- **Reusable UI behavior:** use Stimulus controllers registered in `web/gallery/controllers.js`, composed with Go template partials and shared CSS. See `docs/ui-components.md` for registration, lifecycle, action-menu usage, and browser tests.

## Message Catalogs
First-party copy a person reads comes from a message catalog. Rules, examples and the tests that enforce them: `docs/messages.md`.
- **Every entry has a `description`** for its translator: who reads it, where, and what each `{placeholder}` is. A single message is `{"message": …, "description": …}`.
- **Never concatenate translated text.** One whole message per sentence or label, with named `{placeholders}` for values. When the wording changes with a word, write one whole message per case.
- **Counts are plural entries** (`{"one": …, "other": …, "description": …}`, optional `"=0"`), never an `== 1` check at the call site.
- **Pass a locale**: `requestLocale(r)` in handlers, `messages.EnglishUS` where no request is in scope. Pages render `<html lang="{{lang}}">`; page scripts read it.
- **Markup inside a sentence** goes in a value: `msgHTML` with `tag`/`render` in templates, `msgFragment` in page scripts.
- **Format numbers, sizes, money, dates and lists with the `messages` helpers** (`formatNumber`/`formatList` in page scripts), never a literal layout or `strings.Join`.
- Keys are dotted lowerCamel string literals, in the catalog file for their prefix. Text written for a model (agent tools, MCP results) is not catalogued.

## Version Control
- Always keep the main worktree clean and on `main`. The only exception is creation/modification of tickets. Those may be committed directly to main.
- **Never** develop on the `main` branch. Use the standard branch names `feature/{id}/{description}` or `bug/{id}/{description}` where `id` is the ticket ID.
- **Never** merge locally into `main` or push `main`. You can push all non-release branches. If working on multiple dependent issues, create a merge branch separate from `main`.
- **Commit messages:** start every commit subject with the ID of the ticket the commit belongs to, then a colon and a space, then the description: `Exh-aft12: Add commit message convention`. Use the ticket's real ID wherever it is tracked (`av-lfqf: Split the store interface`). Do not write a `ticket:` prefix or trail the ID in parentheses. Ticket commits follow the same rule.
- **Autonomous PR merge exception:** for a small, well-defined change or bug fix, merge through GitHub only when the user explicitly authorizes autonomous completion through merge for that task. Otherwise, open the PR for human review and leave it unmerged.
  - That authorization includes delegating an independent review to a fresh agent that did not implement the change. The reviewer must assess the final diff against the task requirements, repository instructions, verification evidence, and eligibility for autonomous merge.
  - Before merging, record the reviewer's explicit `PASS` and reviewed commit SHA on the PR, resolve every blocking finding, and obtain a new review after any subsequent change to the PR head. The author cannot override a blocking review objection.
  - Verify the approved SHA is still the PR head, relevant verification and required CI checks pass for that revision, GitHub permits the merge, and no human review objection remains unresolved. Respect branch protections without bypasses.
  - If scope grows beyond the authorized task, qualification evidence is missing, or a material disagreement remains unresolved, ask the user for the specific decision needed. After a permitted merge, verify it succeeded and report the PR and verification results.

## Ticket System
This project uses a CLI ticket system for task management. Run `tk help` when you need to use it.

Read @TICKETS.md for more details.

## Product

@docs/product_requirement_doc.md

## Architecture Overview

@docs/architecture.md

## Tech Stack

@docs/technical_stack.md

## Documentation

All docs are in `./docs/` directory.

### Screenshots

Use screenshots to verify UI changes and provide visual evidence in PRs.
Save ticket-review screenshots and other generated review images outside the
checkout (for example, under `/tmp/exhibit-review/`) and attach useful images
to the PR. Do not commit review images to the repository. Existing screenshot
links are historical evidence, not a requirement to refresh committed images.
