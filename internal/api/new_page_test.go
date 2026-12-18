package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// getPage issues a GET for one of the app-origin HTML pages and returns its
// body, asserting only that the page rendered at all.
func getPage(t *testing.T, r *Router, path string) string {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, path)
	return w.Body.String()
}

// av-qo0j: /new is a real server-rendered page carrying the three routes in.
// nw-d1dd made all three panel modes and put Build with an agent first, selected
// on load — it is no longer a bare link to /agent.
func TestNewPageOffersThreeRoutes(t *testing.T) {
	r := newTestRouter(t)
	page := getPage(t, r, "/new")

	assert.Contains(t, page, "<title>Add artifact — Exhibit</title>")
	assert.Contains(t, page, `<h2 class="font-headline">Add artifact</h2>`)

	assert.Contains(t, page, `<button type="button" class="route is-selected" data-mode="agent" aria-pressed="true">`)
	assert.Contains(t, page, `<button type="button" class="route" data-mode="paste" aria-pressed="false">`)
	assert.Contains(t, page, `<button type="button" class="route" data-mode="url" aria-pressed="false">`)
	assert.Contains(t, page, `role="group" aria-label="Ways to add an artifact"`)
	assert.Contains(t, page, `<span class="route-label-compact">Agent</span>`)
	assert.Contains(t, page, `id="route-description" aria-live="polite"`)

	// The agent tile used to be an anchor straight to /agent. It is a mode now,
	// so a click selects the brief below rather than leaving the page.
	assert.NotContains(t, page, `<a class="route" href="/agent">`)

	// The shared app header retains the gallery return and page title.
	assert.Contains(t, page, `class="app-header-back" href="/" title="Library"`)
	assert.Contains(t, page, `<h1 class="app-header-title sr-only">Add artifact</h1>`)
}

// Order is the ticket (nw-d1dd): agent, then paste, then url.
func TestNewPageOrdersAgentFirst(t *testing.T) {
	r := newTestRouter(t)
	page := getPage(t, r, "/new")

	agent := strings.Index(page, `data-mode="agent"`)
	paste := strings.Index(page, `data-mode="paste"`)
	url := strings.Index(page, `data-mode="url"`)
	require.NotEqual(t, -1, agent)
	require.NotEqual(t, -1, paste)
	require.NotEqual(t, -1, url)
	assert.Less(t, agent, paste, "Build with an agent leads the routes")
	assert.Less(t, paste, url, "Paste HTML sits between the agent and URL tiles")
}

// The agent route asks for a brief on a form of named fields, not a chat box:
// the fields are what the agent surface builds its opening message from, and
// the set is meant to grow. The description is required; the title is not.
func TestNewPageCarriesTheAgentBriefForm(t *testing.T) {
	r := newTestRouter(t)
	page := getPage(t, r, "/new")

	assert.Contains(t, page, `<form class="card ingest-panel" id="agent-panel" novalidate`,
		"the brief is a form; which server this is rides on the same element")
	assert.Contains(t, page, `<input class="field" type="text" id="agent-title" name="title"`)
	assert.Contains(t, page, `<textarea id="agent-description" name="description" required`)
	assert.Contains(t, page, `<button class="btn" type="submit"><i class="ph ph-robot" aria-hidden="true"></i> Start building</button>`)

	// The ingest form is the other panel, and it starts hidden: the page opens
	// on the brief.
	assert.Contains(t, page, `<form class="card ingest-panel" id="ingest-panel" novalidate hidden>`)
}

// The brief crosses to the artifact's own page in sessionStorage, never a query
// string: it is the user's own content, and a URL is copied into this server's
// request log, the operator's proxy log and browser history. Exh-xj41 made that
// page the artifact in Modify, and made the create happen here first so a build
// has a durable version, quota and failure recovery from its first moment.
func TestNewPageHandsTheBuildBriefOffOutOfBandOfTheURL(t *testing.T) {
	r := newTestRouter(t)
	newJS := galleryAsset(t, r, "/assets/gallery/new.js")

	assert.Contains(t, newJS, `import { storeBuildBrief } from './modify-build.js';`)
	assert.Contains(t, newJS, `storeBuildBrief({ artifactId: id, title, description });`)
	assert.Contains(t, newJS, `location.href = '/artifacts/' + encodeURIComponent(id) + BUILD_URL_FLAGS;`)
	assert.Contains(t, newJS, `const BUILD_URL_FLAGS = '?modify=1&build=1';`)
	assert.NotContains(t, newJS, `'/agent'`, "the old agent page is not an entry point any more")
	assert.NotContains(t, newJS, `'/agent?'`, "the brief must never travel in the URL")

	// Storage is asked before the POST, not after: an artifact nothing can hand
	// a brief to would be a dead end that still spent a quota entry.
	probe := strings.Index(newJS, `if (!buildStorageWorks())`)
	create := strings.Index(newJS, `resp = await apiFetch('/api/artifacts'`)
	require.NotEqual(t, -1, probe)
	require.NotEqual(t, -1, create)
	assert.Less(t, probe, create, "the hand-off storage is checked before anything is created")
}

// Build with an agent creates first and hands off second. The artifact starts as a
// fixed, self-contained placeholder that says what it is waiting for, carries no
// part of the brief, and is what the first build replaces.
func TestNewPageCreatesAPlaceholderArtifactBeforeHandingOff(t *testing.T) {
	r := newTestRouter(t)
	newJS := galleryAsset(t, r, "/assets/gallery/new.js")

	assert.Contains(t, newJS, `body: JSON.stringify({ title: title || msg("new.untitledArtifact"), body: BUILD_PLACEHOLDER_BODY })`)
	assert.Contains(t, newJS, `'<h1>' + esc(msg("new.placeholderHeading")) + '</h1>'`)
	assert.Contains(t, newJS, `'<style>'`, "the placeholder must be self-contained")

	// Fixed means fixed: the shell is a constant of its own, so no part of the
	// brief can reach the stored document through it. Its only values are the
	// page's language and its own catalog messages; with those taken out,
	// nothing else is joined in.
	start := strings.Index(newJS, "const BUILD_PLACEHOLDER_BODY")
	end := strings.Index(newJS, `].join('\n');`)
	require.NotEqual(t, -1, start)
	require.NotEqual(t, -1, end)
	placeholder := newJS[start:end]
	for _, value := range []string{
		`' + esc(locale()) + '`,
		`' + esc(msg("new.placeholderTitle")) + '`,
		`' + esc(msg("new.placeholderHeading")) + '`,
		`' + esc(msg("new.placeholderDescription")) + '`,
	} {
		require.Equal(t, 1, strings.Count(placeholder, value), value)
		placeholder = strings.Replace(placeholder, value, "", 1)
	}
	assert.NotContains(t, placeholder, "+", "the shell interpolates nothing else")
	assert.NotContains(t, placeholder, "${")
}

// Building is the one route a server without an agent cannot offer, and a
// disabled control that says nothing reads as a broken page: the page's view
// records which server this is on the form, and new.js turns Build off and
// explains it there. Paste HTML and page URLs stay usable either way.
func TestNewPageGatesBuildOnAgentAvailability(t *testing.T) {
	// newTestRouter is an instance with no agent at all: cfg.Agent is nil.
	plain := newTestRouter(t)
	page := getPage(t, plain, "/new")
	assert.Contains(t, page, `<form class="card ingest-panel" id="agent-panel" novalidate data-agent-available="false">`,
		"a server with no agent says so, rather than offering a Build that would be refused")
	assert.Contains(t, page, `id="agent-status" role="status" aria-live="polite" aria-atomic="true"`)

	// Anything but "false" is an agent-capable server, so one with an agent says
	// nothing at all rather than saying "true".
	running := newTestRouter(t)
	running.cfg.Agent = &agent.Manager{}
	assert.NotContains(t, getPage(t, running, "/new"), "data-agent-available")
}

// A definite refusal is not a reason to lose the brief, and an ambiguous one is
// not a reason to create a second artifact on a guess.
func TestNewPageKeepsTheBriefThroughFailures(t *testing.T) {
	r := newTestRouter(t)
	newJS := galleryAsset(t, r, "/assets/gallery/new.js")

	assert.Contains(t, newJS, `showBuildError(msg("new.createFailed"`)
	assert.Contains(t, newJS, `showBuildError(msg("new.couldnTReachTheServerSo"`)
	assert.Contains(t, newJS, `showBuildError(msg("new.theArtifactWasCreatedButThe"`)
	// Created but the hand-off did not land: offer the artifact, never a second
	// create.
	assert.Contains(t, newJS, `link.href = '/artifacts/' + encodeURIComponent(id) + '?modify=1';`)
	assert.Contains(t, newJS, `function showBuildRecovery(id)`)
}

// The ingest panel is the whole ingest form the gallery index used to carry:
// title, source, url, snapshot toggle, scan result, status, and the submit.
func TestNewPageCarriesTheIngestPanel(t *testing.T) {
	r := newTestRouter(t)
	page := getPage(t, r, "/new")

	assert.Contains(t, page, `<input class="field" type="text" id="title"`)
	assert.Contains(t, page, `<label class="ingest-label" for="body">HTML source</label>`)
	assert.Contains(t, page, `<input class="field" type="url" id="url-input"`)
	assert.Contains(t, page, `<input type="checkbox" id="snapshot-toggle" checked>`)
	assert.Contains(t, page, `<div id="scan-result">`)
	assert.Contains(t, page, `id="network-approval" hx-get="/partials/network-approval"`)
	assert.Contains(t, page, `<div id="status" role="status" aria-live="polite" aria-atomic="true"></div>`)
	assert.Contains(t, page, `id="ingest-panel" novalidate hidden`)
	assert.Contains(t, page, `Add artifact`)
	// Cancel goes back to the library, which is also where a finished ingest
	// leaves from.
	assert.Contains(t, page, `<a class="btn btn-sec" href="/">Cancel</a>`)

	// The page posts through the API like any other client, so it needs the
	// bearer token and nothing else from the server.
	assert.Contains(t, page, `const TOKEN = `)
}

// The snapshot toggle is URL-mode-only and must stay that way: the API
// rejects `snapshot` without a `url` (artifacts.go, 400 "snapshot requires a
// source url") because the vendorer needs an absolute http(s) base. The
// markup ships it hidden, the mode switch only reveals it for url, and
// ingest() reads the checkbox only on the url branch.
func TestNewPageSnapshotToggleIsURLModeOnly(t *testing.T) {
	r := newTestRouter(t)
	page := getPage(t, r, "/new")

	assert.Contains(t, page, `<label class="snapshot-row" id="snapshot-row" hidden>`,
		"the snapshot row must start hidden: the page opens on the agent brief, and paste never shows it either")

	js := galleryAsset(t, r, "/assets/gallery/new.js")
	assert.Contains(t, js, `document.getElementById('snapshot-row').hidden = mode !== 'url';`)
	assert.Contains(t, js, `payload = {title: title || msg("new.untitled"), body, network_allowlist: []};`,
		"the paste payload must never carry a snapshot field")
}

// Ingest is unchanged by the move: persist first (the artifact is stored
// network-inert), surface the scanned footprint for explicit approval, then
// PATCH only the origins the user selected.
func TestNewPageKeepsApproveThenPatchFlow(t *testing.T) {
	r := newTestRouter(t)
	js := galleryAsset(t, r, "/assets/gallery/new.js")

	assert.Contains(t, js, `await apiFetch('/api/artifacts', {`)
	assert.Contains(t, js, `function showApproval(id)`)
	assert.Contains(t, js, `body: JSON.stringify({network_allowlist: selected})`)
	// Done means gone: the page hands off to the artifact's own detail page.
	assert.Contains(t, js, `location.href = href;`)
	assert.Contains(t, js, `const href = '/artifacts/' + id;`)
}

// av-qo0j: the library index is a library again. Every id the ingest form
// owned is gone from it, and the header's Agent link is replaced by a control
// pointing at the page that now owns creation. (av-qo05 later shrank that
// control to an icon; the claim below is about where it points and what it is
// called, not what it looks like.)
func TestGalleryIndexHasNoIngestMarkup(t *testing.T) {
	r := newTestRouter(t)
	page := getPage(t, r, "/search")

	for _, id := range []string{`id="upload"`, `id="body"`, `id="url-input"`, `id="snapshot-row"`, `id="scan-result"`, `id="status"`} {
		assert.NotContains(t, page, id, "ingest markup must not survive on the library index")
	}
	assert.NotContains(t, page, `class="mode-tabs"`)
	assert.NotContains(t, page, `setMode(`)
	assert.NotContains(t, page, `ingest()`)

	assert.Contains(t, page, `href="/new" aria-label="Add artifact" title="Add artifact"`)
	assert.NotContains(t, page, `<a href="/agent">`)

	// The ingest stylesheet went with it.
	css := galleryAsset(t, r, "/assets/gallery/index.css")
	assert.NotContains(t, css, ".upload")
	assert.NotContains(t, css, ".tab-btn")
	assert.NotContains(t, css, "#snapshot-row")

	// So did the ingest script; search stayed.
	js := galleryAsset(t, r, "/assets/gallery/index.js")
	assert.NotContains(t, js, "function ingest(")
	assert.NotContains(t, js, "function setMode(")
	assert.Contains(t, js, "initializeGalleryShortcut")
}

// The empty library points at /new rather than at an upload box that is no
// longer above it.
func TestGalleryEmptyStateLinksToNewPage(t *testing.T) {
	r := newTestRouter(t)
	page := getPage(t, r, "/search")

	assert.Contains(t, page, `Welcome to Exhibit`)
	assert.Contains(t, page, `href="/new"><i class="ph ph-palette" aria-hidden="true"></i>Create your first artifact`)
	assert.Contains(t, getPage(t, r, "/partials/gallery-grid/search"), `Welcome to Exhibit`)
}

// The 404 page's second action used to point at a /#upload fragment on the
// gallery index. That anchor went away with the upload block, so the button
// targets the page that replaced it — and that page must actually resolve.
func TestNotFoundAddArtifactButtonTargetsNewPage(t *testing.T) {
	r := newTestRouter(t)

	w := get404(t, r, "/nowhere")
	require.Equal(t, http.StatusNotFound, w.Code)
	page := w.Body.String()

	assert.NotContains(t, page, `href="/#upload"`)
	assert.Contains(t, page, `href="/new" aria-label="Add artifact"`)

	req := httptest.NewRequest("GET", "/new", nil)
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req)
	assert.Equal(t, http.StatusOK, w2.Code, "the 404's add-artifact target must not itself 404")
}
