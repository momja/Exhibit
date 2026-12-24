# Portable artifact UI and gallery themes

## Goal and scope

Make a library feel related while supporting a reading page, a dense interactive table and a compact widget. Pilot the same visual directions in the gallery's library grid, search, filters and action menu. Use one owner theme for the gallery and its artifacts, with an optional per-artifact override.

## UI guidelines

Use semantic HTML. Give reading pages a comfortable line length and a clear heading scale, tables aligned numbers and compact rows, and widgets one main figure with a label and a quiet secondary line. Let authors compose their own layout and use named surface, ink, muted text, accent, border, focus, spacing and type variables. Scope styles to opt-in markup. Preserve visible keyboard focus, native form semantics, reduced motion, text contrast and usable narrow layouts at 320–390px.

The default, Folio, uses warm paper, ink and restrained editorial typography, with cream and gold on the app's navy after dark. Studio uses cool neutrals, blue accents and a more compact sans-serif hierarchy. Grove pairs green with a humanist serif, Tide uses coastal blue-green and sans-serif type, Kiln pairs terracotta with editorial serif type, and Iris uses violet with monospaced headings. Nightshade pairs berry accents and soft lilac surfaces in daylight with pink, lavender and cyan on charcoal after dark. All seven follow the OS light/dark preference, and the miniatures in Settings show both appearances of each. An artifact's surfaces stay close to the app's ground and panel in both. Give the agent an authoring reference with examples. Use system font stacks in artifacts. Keep gallery Phosphor icons self-hosted and use existing gallery components.

## Architecture and delivery

1. Provide a small versioned HTML/CSS vocabulary. Mark its root or section with a versioned class. Keep structural and visual tokens independent. Ship all looks locally with one contract. Provide working reading, data and widget examples.
2. Store an optional artifact look and an owner library default outside authored source. Resolve compatible choices in order of artifact override, owner default and built-in Folio. Use the artifact owner's settings for shared views. Unmarked documents keep their own styles. Show the theme picker only for compatible artifacts. For other artifacts, show Update Artifact and use the library theme for the surrounding interface. Keep any saved override for when the artifact supports themes again.
3. Use the same transformation for live artifact, widget and standalone export at their existing document boundaries. Leave source untouched. Embed the selected stylesheet in the downloaded document. Interactions in the examples use native controls and document-local script. Source history follows current owner styling, while a previously downloaded file keeps its selected stylesheet.
4. Pilot gallery theming using the existing gallery stylesheet variables and server-rendered controls. Read the gallery theme from the owner's library default. Reuse gallery behavior for filters and menus. Keep theme identity separate from light/dark mode.
5. Verify the normal edit, view, share and export paths, existing artifact compatibility, theme inheritance and overrides and each visual direction. Exercise an exported file offline, including keyboard interaction. Inspect real gallery and artifact compositions in desktop and mobile light/dark, capture review evidence, and run independent standards and spec reviews. Compare against the earlier experiment only after implementation.

## Decisions after plan review

- Opt in with the exact HTML class jigsmith-ui-v1. Use tokenized HTML detection and a named CSS layer with low specificity so authors can override every visual decision. Unknown versions pass through. Scope color-scheme to document roots and preserve widget canvas behavior.
- The visual API includes --ex-surface, --ex-surface-2, --ex-ink, --ex-muted, --ex-accent, --ex-on-accent, --ex-border, --ex-focus, --ex-space-1 through -6, --ex-font-body, --ex-font-display, --ex-font-mono and --ex-measure. Use one structural stylesheet, with theme differences expressed in variables. Aim for under 8 KB per document.
- Store canonical lowercase theme IDs. Empty inherits. Copy the override on duplication, keep owner preferences valid in no-login mode, and include them in account deletion. Keep look changes under owner authority.
- Cover the share widget and share snapshot, historical view, HTML export and portable bundle. Preserve first-script guarantees, CSP, and source bytes. Test owner resolution on anonymous or recipient reads.
- Use the signed-in viewer’s library theme on account and gallery pages. When opening an artifact, apply its resolved theme to the whole view, including its toolbar, menus, editor and version history. Set browser chrome colors for both system appearances in the initial HTML. Public share attribution uses the artifact owner’s resolved theme. The login page and unavailable share links have no associated library.

## Database upgrades

Hosted actions use migration 062 and mobile uses 066–068. Migration 069 adds the artifact override and library default, 070 adds Grove, Tide, Kiln and Iris, and 071 adds Nightshade. Changing a theme alone preserves the source revision and its action approvals.

Theme previews used 059–061 and later 063–065. Mobile and hosted actions previews reused some of those numbers. On startup the store handles mobile previews first and installs any missing migrations through 068 before recording matching theme migrations. Both the preview ledger and the look constraints on both tables must agree. This preserves saved choices without replaying column or table creation. Keep both preview ranges unused in the shipping sequence.
