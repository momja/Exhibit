package api

import (
	"strings"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exh-ghuv, Exh-i8q4: the detail page's chrome is one bar at the bottom of a
// full-window artifact, replacing the two-row header and toolbar on every
// viewport (and av-g7n7's bottom sheet on phones). This asserts the contract
// between the template, the stylesheet and pip.js — the ids the script binds
// to, the order of the bar, and that nothing of the old chrome (including the
// draggable pill's grip, hide item, restore tab and announcer) is left to
// drift — rather than any particular styling. The interaction itself is
// pip.test.mjs's.
func TestDetailPageCarriesFloatingControls(t *testing.T) {
	a := &store.Artifact{ID: "abc123", OwnerID: 1, Title: "Pill Tool", Tier: store.Tier1, CreatedAt: time.Now()}
	page, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), testPageCreds, nil)
	require.NoError(t, err)

	// Back, divider, posture, divider, then the buttons and the ⋮ menu.
	order := []string{`class="pip-btn" href="/"`, `class="pip-sep"`, `id="pip-title"`, `class="pip-sep"`, `id="pip-more"`}
	at := 0
	for _, marker := range order {
		i := strings.Index(page[at:], marker)
		require.GreaterOrEqual(t, i, 0, "the pill must carry %s after the previous control", marker)
		at += i + len(marker)
	}
	for _, id := range []string{"pip", "pip-info", "pip-menu"} {
		assert.Contains(t, page, `id="`+id+`"`, "pip.js binds to #%s", id)
	}
	for _, id := range []string{"pip-grip", "pip-hide", "pip-tab", "pip-announce"} {
		assert.NotContains(t, page, `id="`+id+`"`, "the draggable pill's #%s is gone", id)
	}
	assert.Contains(t, page, `<div class="pip" id="pip" role="group" aria-label="Artifact controls">`,
		"a labelled group, not a toolbar: there is no roving focus")
	assert.Contains(t, page, `<body class="pip-inset"`, "the band is reserved from the first paint")
	assert.Contains(t, page, `data-controller="floating-header artifact-export"`)
	assert.Contains(t, page, `<script type="module" src="`+assetURL("gallery/controllers.js")+`"></script>`)
	assert.Contains(t, page, "<main>\n"+`<h1 class="sr-only">Pill Tool</h1>`, "the title is announced even with the info panel closed")
	assert.Contains(t, page, `<h2 class="pip-info-title font-headline" id="pip-info-title">Pill Tool</h2>`)
	assert.NotContains(t, page, `class="pip-title-text"`)
	assert.Contains(t, page, `aria-controls="pip-menu"`)

	for _, gone := range []string{"<header>", `id="sheet-toggle"`, `id="actions-sheet"`, `id="sheet-scrim"`, `class="toolbar"`} {
		assert.NotContains(t, page, gone, "the old chrome is gone, not hidden")
	}

	r := newTestRouter(t)
	css := galleryAsset(t, r, "/assets/gallery/detail.css")
	assert.Contains(t, css, ".panels{position:fixed;inset:0}", "the artifact fills the window")
	assert.Contains(t, css, "body.pip-inset .panels{bottom:var(--pip-reserve,", "less the band the bar reserves")
	assert.NotContains(t, css, "data-pip-corner", "the notices no longer follow a corner")
	assert.NotContains(t, css, "sheet-", "no stylesheet rule survives for the bottom sheet")

	js := galleryAsset(t, r, "/assets/gallery/detail.js")
	assert.NotContains(t, js, "setSheetOpen", "the sheet toggle went with the sheet")
	pip := galleryAsset(t, r, "/assets/gallery/pip.js")
	assert.Contains(t, pip, "from './pip-placement.js'", "the placement rules live in their own module")
	components := galleryAsset(t, r, "/assets/gallery/components.css")
	for _, gone := range []string{"pip-grip", "pip-tab", "pip-dragging", "pip-snapping", "pip-will-stash"} {
		assert.NotContains(t, components, gone, "no stylesheet rule survives for the draggable pill")
	}
}

// The ⋮ menu is the owner's actions and the recipient's one. A recipient
// gets "Open in new tab" and none of the owner's controls, which would 404
// (av-awr4). Neither gets a way to put the controls away: there is none.
func TestDetailPageMenuFollowsReadOnly(t *testing.T) {
	a := &store.Artifact{ID: "abc123", OwnerID: 1, Title: "Menu Tool", Tier: store.Tier1, CreatedAt: time.Now(), SourceURL: "https://example.com/tool"}
	owner, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), testPageCreds, nil)
	require.NoError(t, err)
	for _, item := range []string{`href="/artifacts/abc123/edit"`, `Edit artifact</a>`, `href="/api/artifacts/abc123/export"`, `id="artifact-export-dialog"`, `onclick="refetchSource()"`} {
		assert.Contains(t, owner, item)
	}
	assert.Contains(t, owner, `class="pip-btn pip-edit" href="/artifacts/abc123/edit" aria-label="Edit artifact" title="Edit artifact"`,
		"the pencil shortcut and menu link use the same editor label")
	for _, gone := range []string{"data-modify-enter", `id="modify-mode"`, "Edit with agent"} {
		assert.NotContains(t, owner, gone, "no agent, no conversation to open: %s", gone)
	}

	recipientCreds := testPageCreds
	recipientCreds.ReadOnly = true
	recipient, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), recipientCreds, nil)
	require.NoError(t, err)
	assert.Contains(t, recipient, `id="pip-menu"`)
	assert.Contains(t, recipient, ` Open in new tab</button>`)
	for _, item := range []string{`href="/artifacts/abc123/edit"`, `/export"`, `id="artifact-export-dialog"`, `refetchSource()`, `id="share-open"`, `id="pip-hide"`, "data-modify-enter", `id="modify-mode"`, `class="pip-btn pip-edit"`} {
		assert.NotContains(t, recipient, item)
	}
}

// Exh-64uv: the owner of an artifact on an instance that runs an agent gets the
// whole Modify shell. This asserts the hooks design §5 names, because five
// packages bind to them by id and attribute and a renamed one is a silent
// no-op rather than a compile error. The owner bar's pencil became Modify, and
// the artifact editor remains available in the menu.
func TestDetailPageOffersModifyToTheOwner(t *testing.T) {
	a := &store.Artifact{ID: "abc123", OwnerID: 1, Title: "Modify Tool", Tier: store.Tier1, CreatedAt: time.Now(), VersionSeq: 7}
	page, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), testPageCreds, nil, detailNetworkPolicy{Modify: true})
	require.NoError(t, err)

	// The root, its state and the two identities it carries.
	assert.Contains(t, page, `<div id="modify-mode" data-controller="modify-shell" data-artifact-id="abc123" data-version-seq="7" data-intent="use" data-surface="artifact" data-run="idle" data-pen="off">`)
	assert.NotContains(t, page, `data-attachments-enabled="true"`, "uploads are off by default")
	for _, hook := range []string{`id="modify-attach"`, `id="modify-file-input"`, `id="modify-reply-attach"`, `id="modify-reply-file-input"`, `id="modify-attachments"`, `id="modify-reply-attachments"`} {
		assert.Contains(t, page, hook)
	}

	// Entries and the controls that own intent, surface and the gesture.
	for _, hook := range []string{
		`id="modify-enter" data-modify-enter`, `data-modify-enter`, `id="modify-done"`,
		`id="modify-grabber"`, `id="modify-conversation-open"`, `id="modify-conversation-close"`,
	} {
		assert.Contains(t, page, hook)
	}
	assert.Contains(t, page, `<a href="/artifacts/abc123?modify=1" data-modify-enter>`, "the menu's Modify entry opens the mode, in this tab or another")
	assert.Contains(t, page, `Edit artifact</a>`)

	// The stage and its layers, with the frame still a direct child of .panels.
	assert.Contains(t, page, `<div class="panels" id="modify-stage">`)
	for _, hook := range []string{`id="modify-glow"`, `id="modify-ink"`, `id="modify-pen"`, `id="modify-float"`} {
		assert.Contains(t, page, hook)
	}
	assert.Contains(t, page, `sandbox="allow-scripts allow-forms"`, "the frame itself is untouched: a direct child of the stage")

	// The one message field and its marks: no second field, no Type control, no
	// More menu and no per-mark note, because the field is always there and a
	// mark is context rather than a request of its own.
	for _, hook := range []string{
		`id="modify-compose"`, `id="modify-request"`, `id="modify-notes"`, `id="modify-mark-chip"`,
		`data-mark-label`, `data-mark-remove`,
		`id="modify-mic"`, `id="modify-send"`, `id="modify-draft-status"`, `id="modify-voice-disclosure"`,
	} {
		assert.Contains(t, page, hook)
	}
	for _, gone := range []string{`id="modify-type"`, `data-mark-note`, `id="modify-pill-more"`, `id="modify-pill-menu"`,
		`id="modify-undo-mark"`, `id="modify-clear-marks"`, `class="modify-pill-sep"`, `class="modify-request-label"`} {
		assert.NotContains(t, page, gone, "the composer's %s is gone, not hidden", gone)
	}
	assert.Contains(t, page, `<button type="submit" class="modify-field-btn modify-send" id="modify-send" aria-label="Send" title="Send" disabled>`,
		"Send is the field's own submit button and has no word to carry")
	assert.Contains(t, page, `placeholder="Describe the change…"`, "the field says what to write")

	// The conversation: heading, workspace, reply, stop and the transcript's
	// shared interaction integration (questions, connector approvals).
	for _, hook := range []string{
		`id="modify-conversation"`, `id="modify-conversation-heading"`, `id="modify-workspace"`,
		`id="modify-reply"`, `id="modify-stop"`, `id="messages"`, `id="interaction-load-error"`,
		`id="interaction-retry"`, `id="agent-message-template"`, `id="modify-user-message"`,
		`id="modify-tool-message"`, `data-message-content`,
	} {
		assert.Contains(t, page, hook)
	}
	assert.Contains(t, page, `href="/settings#agent" hidden`,
		"key setup is linked only when the session start answers 412, and it lives in Settings; the conversation is this panel")
	assert.Contains(t, page, `aria-controls="modify-conversation"`)

	// The queue's single slot, beside the composer it would send after.
	for _, hook := range []string{`id="modify-queue"`, `id="modify-queue-status"`, `id="modify-queue-remove"`, `id="modify-queue-restore"`, `id="modify-queue-send"`} {
		assert.Contains(t, page, hook)
	}
	// The status line and the speech notice float directly above the pill; the
	// queue's row floats above the bar itself, where the conversation can reach
	// it too, and the pill is the one row everything is written in.
	requireIncreasing(t, page, []string{`id="modify-pill"`, `id="modify-done"`, `id="modify-pen-toggle"`,
		`id="modify-private-toggle"`, `id="modify-compose"`, `id="modify-request"`, `id="modify-mic"`, `id="modify-send"`,
		`id="modify-draft"`, `id="modify-draft-status"`, `id="modify-voice-disclosure"`})
	requireIncreasing(t, page, []string{`id="modify-queue-row"`, `id="modify-queue"`, `id="modify-queue-status"`})

	// Progress, its actions, and the restore dialog.
	for _, hook := range []string{
		`id="modify-notice"`, `id="modify-status"`, `id="modify-view-changes"`,
		`id="modify-load-update"`, `id="modify-undo"`, `id="modify-dismiss"`, `id="modify-undo-dialog"`,
		`id="modify-private-help"`, `data-help-tip-dialog-value="modify-private-help"`,
		`id="modify-pen-help"`, `data-help-tip-dialog-value="modify-pen-help"`,
	} {
		assert.Contains(t, page, hook)
	}

	// The page loads what the conversation needs, and only on this page.
	assert.Contains(t, page, `<link rel="stylesheet" href="`+assetURL("gallery/modify-shell.css")+`">`)
	assert.Contains(t, page, `<link rel="stylesheet" href="`+assetURL("gallery/theme-picker.css")+`">`)
	assert.Contains(t, page, `<script type="module" src="`+assetURL("gallery/agent-interactions.js")+`"></script>`)
	assert.Contains(t, page, `<script type="module" src="`+assetURL("gallery/message-actions.js")+`"></script>`,
		"Copy on a conversation message, live or saved, is message-actions.js's delegated listener")

	// The root wraps the bar, the stage and the notices, and the conversation is
	// inside it. That is what lets one controller own intent and layout together.
	order := []string{`id="modify-mode"`, `class="app-header-floating"`, `id="modify-stage"`, `class="pip-notices"`, `id="modify-conversation"`}
	requireIncreasing(t, page, order)
}

// The operator's opt-in for conversation file uploads binds the same hook the
// composer, History and stylesheet read. It is owner-only like Modify itself.
func TestDetailPageBindsModifyAttachmentsOptIn(t *testing.T) {
	a := &store.Artifact{ID: "abc123", OwnerID: 1, Title: "Files", Tier: store.Tier1, CreatedAt: time.Now()}
	enabled, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), testPageCreds, nil,
		detailNetworkPolicy{Modify: true, AttachmentsEnabled: true})
	require.NoError(t, err)
	assert.Contains(t, enabled, `id="modify-mode" data-controller="modify-shell" data-artifact-id="abc123" data-version-seq="0" data-attachments-enabled="true" data-intent="use"`)

	disabled, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), testPageCreds, nil,
		detailNetworkPolicy{Modify: true})
	require.NoError(t, err)
	assert.NotContains(t, disabled, `data-attachments-enabled="true"`)

	recipientCreds := testPageCreds
	recipientCreds.ReadOnly = true
	recipient, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), recipientCreds, nil,
		detailNetworkPolicy{Modify: true, AttachmentsEnabled: true})
	require.NoError(t, err)
	assert.NotContains(t, recipient, `id="modify-mode"`)
	assert.NotContains(t, recipient, `data-attachments-enabled="true"`)
}

// A recipient never gets the shell, even if a caller asks for it: every control
// behind it would answer 404, and the capture bridge must not run on a page that
// is only borrowing the artifact.
func TestDetailPageHidesModifyFromRecipients(t *testing.T) {
	a := &store.Artifact{ID: "abc123", OwnerID: 1, Title: "Shared Tool", Tier: store.Tier1, CreatedAt: time.Now()}
	creds := testPageCreds
	creds.ReadOnly = true
	page, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), creds, nil, detailNetworkPolicy{Modify: true})
	require.NoError(t, err)
	for _, hook := range []string{
		`id="modify-mode"`, `id="modify-pill"`, `id="modify-grabber"`, `id="modify-conversation"`,
		`id="modify-compose"`, `id="modify-notice"`, `id="modify-undo-dialog"`, "data-modify-enter",
		assetURL("gallery/modify-shell.css"), assetURL("gallery/theme-picker.css"), assetURL("gallery/agent-interactions.js"),
	} {
		assert.NotContains(t, page, hook)
	}
}

// The two halves of the gate, each asked in one place: galleryDetail asks
// whether the instance runs an agent at all, and renderDetailPage narrows to the
// owner with the same ReadOnly flag every other owner-only control uses. These
// pin the render side; the router side is cfg.Agent != nil in galleryDetail.
func TestModifyNeedsAnAgentAndTheOwner(t *testing.T) {
	ro := newTestRouter(t)
	a := &store.Artifact{ID: "abc123", OwnerID: 1, Title: "Gate Tool", Tier: store.Tier1, CreatedAt: time.Now()}
	owner, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), testPageCreds, nil, detailNetworkPolicy{Modify: ro.cfg.Agent != nil})
	require.NoError(t, err)
	assert.NotContains(t, owner, `id="modify-mode"`, "no agent on this router, so no chrome whatever the caller asks for")

	withAgent := new(agent.Manager)
	assert.NotNil(t, withAgent, "the flag galleryDetail passes is cfg.Agent != nil")
	owner, err = renderDetailPage(a, testRenderURLs("https://render.example.com"), testPageCreds, nil, detailNetworkPolicy{Modify: withAgent != nil})
	require.NoError(t, err)
	assert.Contains(t, owner, `id="modify-mode"`)
}

// requireIncreasing asserts that each marker appears after the previous one, in
// order: templates are asserted by position rather than by shape.
func requireIncreasing(t *testing.T, page string, markers []string) {
	t.Helper()
	at := 0
	for _, marker := range markers {
		i := strings.Index(page[at:], marker)
		require.GreaterOrEqual(t, i, 0, "%s must appear after the previous marker", marker)
		at += i + len(marker)
	}
}

// av-02xs: the detail page used to embed the artifact's full source body in a
// <pre> panel — for a multi-MB artifact the page itself became multi-MB, and
// Safari stalls on the response so the artifact "never loads". The panel was
// never a feature (mobile CSS deliberately hid it; the Edit action is the way
// to the code), so it is removed outright: the detail page must not carry the
// body in any form, and the render handler must not read the blob.
func TestDetailPageDoesNotEmbedSource(t *testing.T) {
	a := &store.Artifact{ID: "abc123", OwnerID: 1, Title: "Big Tool", Tier: store.Tier1, CreatedAt: time.Now()}
	page, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), testPageCreds, nil)
	require.NoError(t, err)

	assert.NotContains(t, page, "<pre>", "the source body must not appear in the detail page")
	assert.NotContains(t, page, "load-source", "no source controls on the detail page")
	assert.NotContains(t, page, "source-body", "no source pre on the detail page")
}
