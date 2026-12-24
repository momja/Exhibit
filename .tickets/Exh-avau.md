---
id: Exh-avau
status: in_progress
deps: [epi-q0u2]
links: [av-ec0t, av-vnkt]
created: 2026-07-10T06:17:35Z
type: epic
priority: 2
assignee: Max Omdal
tags: [build, deploy, static-export, epic]
---
# Static Jigsmith gallery for the landing page hero

Let a signed-out visitor see the real Jigsmith gallery in the landing page hero and open a sample artifact from its widget or card. Produce a static site from the Jigsmith repository on every demo publish so the gallery and viewer pick up UI changes from the same source. The deployable is a directory of public files with no Jigsmith server, database, login, or API at request time.

## Visitor experience

- Show a small curated set of real artifacts with convincing sample data. Start with three examples, such as a reading list, a calculator, and a run log, with distinct widgets. The landing page provides a short demo label and a standalone demo link.
- Use the production gallery grid, cards, widget frames, typography, CSS, icons, and applicable hover and focus behavior. Make each card and widget area open its artifact viewer within the embed, with a visible Gallery link and browser Back support. On touch, the first tap can open the viewer. Keep keyboard access through a real link, with a visible focus indicator.
- Use the real viewer chrome around the real artifact. Artifact-local interactions such as changing a calculator input may work for the current page load. Reopening resets to the published sample. Hide account, creation, edit, sharing, and other unavailable actions. Search, tag and collection navigation, and agent demonstrations can follow if needed.
- Use a responsive iframe so the landing page can ship independently of gallery changes. Check the narrow layout without scaling down desktop UI. Keep a standalone link available if the embed cannot load.

## Implementation

1. Define a manifest for a dedicated seed library, explicit artifact selection and order, and a public deployment path. Store approved demo inputs in Jigsmith. See [[Exh-un03]].
2. Add an offline build command to the existing binary. Seed from versioned fixtures, generate into staging, and publish only a complete build. See [[Exh-pgtb]].
3. Reuse artifact and widget render composition with a static policy, local assets and approved snapshot data. See [[Exh-imom]].
4. Render gallery and viewer routes from the shared template partials and assets. Pass explicit demo capabilities and resolved URLs into the view models. Gallery work can proceed alongside static rendering after the build contract is agreed. See [[Exh-numw]].
5. Deploy the generated bundle and wire it into the hero. Document refresh and rollback and verify the signed-out journey on the actual host. See [[Exh-f50x]].

## Acceptance

- In a clean signed-out browser, a visitor can see the gallery, use mouse or keyboard to open a widget's artifact, try its local interactions, and return to the gallery. The same flow works on mobile.
- Production gallery and viewer changes flow through shared templates and assets on rebuild. Demo-specific code handles fixture selection, static URLs, capabilities, and the hero wrapper.
- The public bundle contains only approved samples and their required files. The entire flow works on a dumb static host with only GET/HEAD, no cookies or credentials, no live Jigsmith requests, and no external artifact traffic.
- Verify the hosted iframe and standalone page, including the deployment subpath, and capture desktop and phone screenshots.

Zed's landing page is a reference for an immediately recognizable product surface with example content. dohc's embedded workspace is a reference for placing the product inside a marketing page. The Jigsmith demo's first supported interaction is opening an artifact.
