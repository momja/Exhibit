package render

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
)

// directive returns the value of the named CSP directive (e.g. "style-src"),
// and whether it was present at all. Absence is meaningful in CSP: a missing
// directive falls back to default-src, so tests distinguish "absent" from "empty".
func directive(t *testing.T, csp, name string) (string, bool) {
	t.Helper()
	for _, d := range strings.Split(csp, ";") {
		d = strings.TrimSpace(d)
		if v, ok := strings.CutPrefix(d, name+" "); ok {
			return v, true
		}
	}
	return "", false
}

// connectSrc extracts the connect-src directive value from a CSP string.
func connectSrc(t *testing.T, csp string) string {
	t.Helper()
	v, ok := directive(t, csp, "connect-src")
	if !ok {
		t.Fatalf("no connect-src directive in CSP: %q", csp)
	}
	return v
}

// connect-src's *network* portion is derived purely from the artifact's own
// allowlist. The shim needs no network access of its own (it reads inlined state
// and writes via postMessage), so the app origin must NOT leak into connect-src —
// that would let artifact code talk to the app origin. blob:/data: are local I/O,
// not egress (see TestBuildCSPConnectSrcAlwaysAllowsBlobAndData), so they are
// present in both branches and are excluded from "network" here.
func TestBuildCSPConnectSrcIsAllowlistOnly(t *testing.T) {
	const appOrigin = "https://app.example.com"

	// network returns the connect-src sources that can actually reach the network.
	network := func(cs string) string {
		return strings.TrimSpace(strings.NewReplacer("blob:", "", "data:", "").Replace(cs))
	}

	t.Run("empty allowlist leaves connect-src with no network reach", func(t *testing.T) {
		cs := connectSrc(t, buildCSP(nil, appOrigin, ""))
		if n := network(cs); n != "" {
			t.Fatalf("connect-src %q must reach nothing without an allowlist, got network sources %q", cs, n)
		}
	})

	t.Run("populated allowlist is exactly the allowlist", func(t *testing.T) {
		cs := connectSrc(t, buildCSP([]string{"https://api.github.com"}, appOrigin, ""))
		if network(cs) != "https://api.github.com" {
			t.Fatalf("connect-src %q must reach exactly the allowlisted origin", cs)
		}
		if strings.Contains(cs, appOrigin) {
			t.Fatalf("connect-src %q must not include the app origin", cs)
		}
	})
}

// fetch()ing a blob: object URL the artifact minted itself, or a data: URI it
// built, is local I/O: the bytes are already in the agent and nothing leaves the
// browser. It is nonetheless governed by connect-src, so without these an
// artifact whose library loads its own payload that way (ffmpeg.wasm fetches its
// core .wasm from a blob: URL) fails with a bare "TypeError: Failed to fetch"
// (av-x01o).
func TestBuildCSPConnectSrcAlwaysAllowsBlobAndData(t *testing.T) {
	const appOrigin = "https://app.example.com"

	cases := map[string][]string{
		"empty allowlist":     nil,
		"populated allowlist": {"https://api.github.com"},
	}
	for name, allowlist := range cases {
		t.Run(name, func(t *testing.T) {
			cs := connectSrc(t, buildCSP(allowlist, appOrigin, ""))
			for _, src := range []string{"blob:", "data:"} {
				if !strings.Contains(cs, src) {
					t.Fatalf("connect-src %q must allow %s — reading back local bytes is not egress", cs, src)
				}
			}
		})
	}
}

// Inline CSS is the default way a single-file artifact carries its styling, so
// it must always render without any network approval: style-src must permit
// 'unsafe-inline' (which covers both <style> blocks and style="" attributes) in
// both the empty and populated allowlist branches.
func TestBuildCSPStyleSrcAlwaysAllowsInline(t *testing.T) {
	const appOrigin = "https://app.example.com"

	cases := map[string][]string{
		"empty allowlist":     nil,
		"populated allowlist": {"https://cdn.example.com"},
	}
	for name, allowlist := range cases {
		t.Run(name, func(t *testing.T) {
			ss, ok := directive(t, buildCSP(allowlist, appOrigin, ""), "style-src")
			if !ok {
				t.Fatalf("style-src directive missing")
			}
			if !strings.Contains(ss, "'unsafe-inline'") {
				t.Fatalf("style-src %q must allow 'unsafe-inline' for inline CSS", ss)
			}
		})
	}
}

// A <link rel=stylesheet href="https://approved/..."> to an allowlisted origin
// must be honored: once an origin is on the network allowlist, style-src includes
// it so the stylesheet is not blocked. This is the "accessible via the network
// policy" case from the ticket.
func TestBuildCSPStyleSrcHonorsAllowlistedOrigin(t *testing.T) {
	const appOrigin = "https://app.example.com"
	const cdn = "https://cdn.example.com"

	ss, _ := directive(t, buildCSP([]string{cdn}, appOrigin, ""), "style-src")
	if !strings.Contains(ss, cdn) {
		t.Fatalf("style-src %q dropped the allowlisted stylesheet origin %q", ss, cdn)
	}
}

// Self-contained artifacts commonly inline fonts as data: URIs, e.g.
// @font-face { src: url(data:font/woff2;base64,...) }. That is zero network
// egress, so it must render regardless of the allowlist. font-src must permit
// data: in BOTH branches — in the empty branch it would otherwise fall back to
// default-src 'none' and be blocked; in the populated branch a bare origin list
// omits data:. (img-src already carries data:; this closes the same gap for fonts.)
func TestBuildCSPFontSrcAlwaysAllowsDataURI(t *testing.T) {
	const appOrigin = "https://app.example.com"

	cases := map[string][]string{
		"empty allowlist":     nil,
		"populated allowlist": {"https://fonts.example.com"},
	}
	for name, allowlist := range cases {
		t.Run(name, func(t *testing.T) {
			fs, ok := directive(t, buildCSP(allowlist, appOrigin, ""), "font-src")
			if !ok {
				t.Fatalf("font-src directive missing — a data: font falls back to default-src 'none' and is blocked")
			}
			if !strings.Contains(fs, "data:") {
				t.Fatalf("font-src %q must allow data: for inlined @font-face URIs", fs)
			}
		})
	}
}

// A web font from an allowlisted origin (@font-face { src: url(https://approved/..) })
// must be honored: font-src includes the allowlisted origins alongside data:.
func TestBuildCSPFontSrcHonorsAllowlistedOrigin(t *testing.T) {
	const appOrigin = "https://app.example.com"
	const fonts = "https://fonts.example.com"

	fs, _ := directive(t, buildCSP([]string{fonts}, appOrigin, ""), "font-src")
	if !strings.Contains(fs, fonts) {
		t.Fatalf("font-src %q dropped the allowlisted font origin %q", fs, fonts)
	}
}

// A locally imported file (<input type=file> -> URL.createObjectURL) played back
// via <video>/<audio src=blob:...> never leaves the browser, so it must render
// regardless of the allowlist. media-src must permit blob: in BOTH branches — in
// the empty branch it would otherwise fall back to default-src 'none' and be
// blocked (this was the reported bug: a blob: media load blocked under
// "default-src 'none'" because no media-src directive existed at all).
func TestBuildCSPMediaSrcAlwaysAllowsBlob(t *testing.T) {
	const appOrigin = "https://app.example.com"

	cases := map[string][]string{
		"empty allowlist":     nil,
		"populated allowlist": {"https://cdn.example.com"},
	}
	for name, allowlist := range cases {
		t.Run(name, func(t *testing.T) {
			ms, ok := directive(t, buildCSP(allowlist, appOrigin, ""), "media-src")
			if !ok {
				t.Fatalf("media-src directive missing — a blob: media source falls back to default-src 'none' and is blocked")
			}
			if !strings.Contains(ms, "blob:") {
				t.Fatalf("media-src %q must allow blob: for locally imported files", ms)
			}
		})
	}
}

// A script the artifact builds at runtime (blob:/data: URL) is local execution,
// not egress — and script-src already carries 'unsafe-inline'/'unsafe-eval', so
// these grant nothing new. They must be present in BOTH branches, or the
// empty-allowlist case falls back to default-src 'none' and the populated case
// reduces to a bare origin list.
func TestBuildCSPScriptSrcAlwaysAllowsBlobAndData(t *testing.T) {
	const appOrigin = "https://app.example.com"

	cases := map[string][]string{
		"empty allowlist":     nil,
		"populated allowlist": {"https://unpkg.com"},
	}
	for name, allowlist := range cases {
		t.Run(name, func(t *testing.T) {
			ss, ok := directive(t, buildCSP(allowlist, appOrigin, ""), "script-src")
			if !ok {
				t.Fatalf("script-src directive missing")
			}
			for _, src := range []string{"blob:", "data:"} {
				if !strings.Contains(ss, src) {
					t.Fatalf("script-src %q must allow %s for locally constructed scripts", ss, src)
				}
			}
		})
	}
}

// A Worker constructed from a blob:/data: URL (the standard way to spawn one —
// e.g. ffmpeg.wasm — from an opaque-origin sandboxed iframe, since a Worker
// cannot load a classic cross-origin script directly) runs the artifact's own
// bytes locally and reaches nothing, so it must execute regardless of the
// allowlist. worker-src is spelled out rather than left to fall back to
// script-src, because its absence fails silently: the Worker constructor
// succeeds, no error is logged and no promise rejects — the worker body simply
// never runs, so an artifact hangs on "Loading..." forever (av-x01o).
func TestBuildCSPWorkerSrcAlwaysAllowsBlobAndData(t *testing.T) {
	const appOrigin = "https://app.example.com"

	cases := map[string][]string{
		"empty allowlist":     nil,
		"populated allowlist": {"https://unpkg.com"},
	}
	for name, allowlist := range cases {
		t.Run(name, func(t *testing.T) {
			ws, ok := directive(t, buildCSP(allowlist, appOrigin, ""), "worker-src")
			if !ok {
				t.Fatalf("worker-src directive missing — a blob:/data: worker then fails silently, never running its body")
			}
			for _, src := range []string{"blob:", "data:"} {
				if !strings.Contains(ws, src) {
					t.Fatalf("worker-src %q must allow %s for locally constructed workers", ws, src)
				}
			}
		})
	}
}

// A worker script fetched from a remote origin IS egress, so it stays gated by
// the allowlist like every other network-reaching source: an approved origin
// appears in worker-src, and the app origin never does.
func TestBuildCSPWorkerSrcHonorsAllowlistedOrigin(t *testing.T) {
	const appOrigin = "https://app.example.com"
	const cdn = "https://unpkg.com"

	ws, _ := directive(t, buildCSP([]string{cdn}, appOrigin, ""), "worker-src")
	if !strings.Contains(ws, cdn) {
		t.Fatalf("worker-src %q dropped the allowlisted worker origin %q", ws, cdn)
	}
	if strings.Contains(ws, appOrigin) {
		t.Fatalf("worker-src %q must not include the app origin", ws)
	}
}

// form-action does NOT fall back to default-src, unlike the other directives
// above. So it needs its own explicit value in both branches, built from the
// same allowlist as connect-src (av-jlp8): the sandbox grants allow-forms, and
// without a form-action directive an artifact could submit a <form> to any
// origin, bypassing the network allowlist entirely.
func TestBuildCSPFormActionMirrorsAllowlist(t *testing.T) {
	const appOrigin = "https://app.example.com"

	t.Run("empty allowlist pins form-action to self", func(t *testing.T) {
		fa, ok := directive(t, buildCSP(nil, appOrigin, ""), "form-action")
		if !ok {
			t.Fatalf("form-action directive missing — a form with no explicit action would then be unrestricted, not blocked")
		}
		if fa != "'self'" {
			t.Fatalf("expected form-action 'self', got %q", fa)
		}
	})

	t.Run("populated allowlist includes the allowlisted origin and self", func(t *testing.T) {
		fa, ok := directive(t, buildCSP([]string{"https://api.github.com"}, appOrigin, ""), "form-action")
		if !ok {
			t.Fatalf("form-action directive missing")
		}
		if !strings.Contains(fa, "https://api.github.com") {
			t.Fatalf("form-action %q dropped the allowlisted origin", fa)
		}
		if !strings.Contains(fa, "'self'") {
			t.Fatalf("form-action %q dropped 'self', breaking same-page/empty-action forms", fa)
		}
		if strings.Contains(fa, appOrigin) {
			t.Fatalf("form-action %q must not include the app origin", fa)
		}
	})
}

// Writes must go to the host frame via postMessage (pinned to the app origin),
// not a cross-origin fetch — the sandboxed iframe's opaque origin can't call the
// API, and the fetch approach was what CORS-blocked write-through. The shim may
// mention fetch (it shims data: URL fetches, av-02xs) but must never invoke it
// with a URL — its only network-adjacent call is nativeFetch.apply passthrough.
func TestShimWritesViaPostMessageNotFetch(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)
	if !strings.Contains(doc, "window.parent.postMessage") {
		t.Fatalf("shim should write via postMessage to the host frame: %s", doc)
	}
	// A call with a URL literal would be the CORS-blocked API fetch; the data:
	// shim only ever routes through nativeFetch.apply or constructs Responses.
	if strings.Contains(doc, "fetch('") || strings.Contains(doc, `fetch("`) {
		t.Fatalf("shim must not fetch the API directly (CORS-blocked from the sandbox): %s", doc)
	}
}

// The framed preamble shims data: URL fetches into local Responses (WebKit
// refuses large data: fetches from an opaque-origin sandbox). Widget renders
// omit the whole bridgeScript, so it doesn't ship there. The canvas-leak
// mitigation trialed in av-02xs was removed as ineffective — assert it stays
// gone so it can't silently degrade artifact rendering again.
func TestShimFramedDataURLFetchWrapper(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)
	if !strings.Contains(doc, "window.fetch = function(input, init)") {
		t.Fatalf("framed shim must wrap fetch for data: URLs: %s", doc)
	}
	if !strings.Contains(doc, "new Response(bytes, {") {
		t.Fatalf("framed shim must construct Responses from data: bytes: %s", doc)
	}
	// The shim must decode payloads byte-by-byte (decodeURIComponent throws on
	// non-UTF-8 sequences and corrupts bytes 0x80+) and must exclude any URL
	// fragment from the body it constructs.
	if !strings.Contains(doc, "function percentDecodeBytes") {
		t.Fatalf("framed shim must byte-level percent-decode non-base64 payloads: %s", doc)
	}
	if !strings.Contains(doc, "data.indexOf('#')") {
		t.Fatalf("framed shim must strip the fragment before decoding the payload: %s", doc)
	}
	if strings.Contains(doc, "willReadFrequently") || strings.Contains(doc, "CANVAS_MITIGATION") {
		t.Fatalf("ineffective canvas mitigation must not ship in the shim: %s", doc)
	}

	widgetDoc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, true, false, false, nil)
	if strings.Contains(widgetDoc, "window.fetch = function(input, init)") {
		t.Fatalf("widget renders must not carry the fetch shim: %s", widgetDoc)
	}
}

// The shim must inline state so the artifact's synchronous startup reads see it,
// rather than fetching asynchronously (which the artifact's own init would race).
func TestInjectShimInlinesStateWithoutAsyncHydrate(t *testing.T) {
	state := map[string]string{"tkgraph:config:v1": `{"lastSource":"github"}`}
	doc := injectPreamble("<html><head></head><body></body></html>", "abc", "https://app.test", state, originPolicy{}, false, false, false, nil)

	// The state value is embedded directly in the shim's cache.
	if !strings.Contains(doc, "lastSource") || !strings.Contains(doc, "github") {
		t.Fatalf("state not inlined into shim: %s", doc)
	}
	// No async hydrate at all — a .then() chain reading state back would be the
	// GET hydrate that races the artifact's synchronous startup reads.
	if strings.Contains(doc, ".then(function") {
		t.Fatalf("shim still hydrates asynchronously — reintroduces the race: %s", doc)
	}
	// The closing tag must not be breakable out of the <script>.
	if strings.Contains(doc, "</script>{") {
		t.Fatalf("state JSON not HTML-escaped for <script> context")
	}
}

// A nil/empty state must produce a valid empty-object cache, never `null`.
func TestInjectShimNilStateIsEmptyObject(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)
	if !strings.Contains(doc, "var cache = {}") {
		t.Fatalf("nil state should inline an empty object, got: %s", doc)
	}
}

// storageInstall returns the value expression the shim binds to the named
// window property, e.g. "makeStorage(cache, persistState)" for localStorage.
// Comparing the two expressions is how the tests below establish that the two
// Web Storage namespaces are backed by different objects.
func storageInstall(t *testing.T, doc, property string) string {
	t.Helper()
	open := "Object.defineProperty(window, '" + property + "', { value: "
	start := strings.Index(doc, open)
	if start < 0 {
		t.Fatalf("shim does not install window.%s: %s", property, doc)
	}
	rest := doc[start+len(open):]
	end := strings.Index(rest, ", writable:")
	if end < 0 {
		t.Fatalf("could not read the window.%s install expression: %s", property, rest)
	}
	return rest[:end]
}

// localStorage and sessionStorage are two namespaces with two lifetimes, and
// artifacts are written against that: 'draft' in sessionStorage is this
// session's scratch copy, 'draft' in localStorage is the saved one. The shim
// used to install ONE object over ONE cache under both names (av-9jll), so the
// second write clobbered the first and a read from either name returned
// whichever won. They must be built over separate caches, and only the
// localStorage one may reach the server.
func TestShimStorageNamespacesAreIndependent(t *testing.T) {
	// A key inlined into the persisted namespace — the collision case: an
	// artifact writing sessionStorage['draft'] must not see or overwrite it.
	doc := injectPreamble("<head></head>", "abc", "https://app.test",
		map[string]string{"draft": "saved"}, originPolicy{}, false, false, false, nil)

	local := storageInstall(t, doc, "localStorage")
	session := storageInstall(t, doc, "sessionStorage")
	if local == session {
		t.Fatalf("both namespaces install the same object (%s) — one cache, colliding keys", local)
	}

	// Each namespace owns its cache: the factory copies its argument into a
	// per-instance binding rather than closing over one shared map.
	if !strings.Contains(doc, "var store = initial;") {
		t.Fatalf("storage objects must be built over their own cache, not a shared one: %s", doc)
	}

	// The persisted namespace gets the inlined state and the write bridge.
	if !strings.Contains(local, "cache") || !strings.Contains(local, "persistState") {
		t.Fatalf("localStorage must be backed by the inlined cache and write through: %s", local)
	}

	// The ephemeral one gets neither, so the inlined 'draft' is unreachable
	// from it and its writes produce no artifact_state rows and no postMessage.
	if strings.Contains(session, "cache") {
		t.Fatalf("sessionStorage must not share the inlined localStorage cache: %s", session)
	}
	if strings.Contains(session, "persistState") {
		t.Fatalf("sessionStorage must not write through to the server: %s", session)
	}
}

// The sessionStorage shim installs ONLY when framed. In the sandbox it is
// forced (the opaque origin has no storage key, so the native getter throws on
// property access), and purely in-memory is exactly native behavior there —
// each navigation gets a fresh opaque origin. Top-level at RENDER_ORIGIN/a/:id
// the document has a real origin where native sessionStorage genuinely works,
// is tab-scoped, and survives a reload, so replacing it is a strict downgrade.
// localStorage keeps its unconditional install: it serves the inlined reads
// top-level too (its own top-level write problem is av-blzu).
func TestShimSessionStorageInstallIsFramedOnly(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	guard := strings.Index(doc, "if (window.parent !== window) {")
	if guard < 0 {
		t.Fatalf("framed guard missing from the shim: %s", doc)
	}
	if strings.Index(doc, "Object.defineProperty(window, 'sessionStorage'") < guard {
		t.Fatalf("sessionStorage is installed outside the framed guard — a top-level render would lose native sessionStorage: %s", doc)
	}
	if local := strings.Index(doc, "Object.defineProperty(window, 'localStorage'"); local < 0 || local > guard {
		t.Fatalf("localStorage must install unconditionally so inlined reads work top-level too: %s", doc)
	}
}

// removeItem and clear (av-ms3r, av-st7c) must not fall back to the old
// key/value sentinel (deleting by writing ”), because ” is a legitimate
// stored value that must remain distinguishable from an actual delete. Each
// operation is tagged with an explicit op so the host bridge — and the two
// listeners that consume it — can tell them apart with no ambiguity.
func TestShimRemoveItemAndClearUseExplicitOp(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	if !strings.Contains(doc, "persist('delete', key)") {
		t.Fatalf("removeItem must post an explicit 'delete' op, not a '' sentinel: %s", doc)
	}
	if !strings.Contains(doc, "persist('clear')") {
		t.Fatalf("clear must post an explicit 'clear' op with no key: %s", doc)
	}
	if !strings.Contains(doc, "persist('set', key, String(value))") {
		t.Fatalf("setItem must still post its value under the 'set' op: %s", doc)
	}
	// The old bug: removeItem persisting '' as if it were a stored value.
	if strings.Contains(doc, "persist(key, '')") {
		t.Fatalf("removeItem must not persist an empty-string tombstone: %s", doc)
	}
}

// clear() must write through — the original bug (av-st7c) dropped the cache
// with no persist call at all, so the wipe looked successful until the next
// render re-inlined every original key.
func TestShimClearWritesThrough(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	clearIdx := strings.Index(doc, "clear: function() {")
	if clearIdx < 0 {
		t.Fatalf("shim missing clear(): %s", doc)
	}
	nextMethod := strings.Index(doc[clearIdx+1:], "key: function(n) {")
	if nextMethod < 0 {
		t.Fatalf("could not bound the clear() body: %s", doc)
	}
	body := doc[clearIdx : clearIdx+1+nextMethod]
	if !strings.Contains(body, "if (persist) persist('clear')") {
		t.Fatalf("clear() does not write through to the host: %s", body)
	}
}

// The top-level guard is centralized in persistState rather than duplicated
// per operation, so clear() and removeItem() called with no host frame stay
// cache-only and never throw — matching every other bridge's guard.
func TestShimPersistStateGuardsTopLevelForEveryOp(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	fn := "function persistState(op, key, value) {"
	start := strings.Index(doc, fn)
	if start < 0 {
		t.Fatalf("shim missing persistState: %s", doc)
	}
	// Everything persistState does before it posts to the host: the mode guards
	// (widget, anonymous, version view) and then the top-level one. Bounded by the
	// post itself rather than by a length, so a guard that gains a line does not
	// push the one this test is about out of range.
	post := strings.Index(doc[start:], "window.parent.postMessage(msg, API_ORIGIN)")
	if post < 0 {
		t.Fatalf("persistState no longer posts the write to the host: %s", doc[start:start+420])
	}
	body := doc[start : start+post]
	if !strings.Contains(body, "if (window.parent === window) return;") {
		t.Fatalf("persistState must guard every op (set/delete/clear) behind one top-level check: %s", body)
	}
}

// The download bridge (av-ryby): the sandbox omits allow-downloads, so the
// shim intercepts the common export vectors and posts filename + bytes to the
// host frame, which owns approval and performs the download. The shim itself
// must never gain a network path for this (blob payloads come from a
// createObjectURL registry, not a connect-src-governed fetch).
func TestShimInstallsDownloadBridge(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	// The message shape the host's download listener validates.
	if !strings.Contains(doc, "__avDownload") {
		t.Fatalf("shim missing the download bridge message: %s", doc)
	}
	// Capture-phase click interception: the shim must see the activation
	// before the artifact's own handlers and before the (blocked) default.
	if !strings.Contains(doc, "document.addEventListener('click'") || !strings.Contains(doc, "}, true);") {
		t.Fatalf("shim missing capture-phase click interception: %s", doc)
	}
	// blob: payloads are recovered from the createObjectURL registry rather
	// than re-fetched, so the bridge stays independent of connect-src.
	if !strings.Contains(doc, "URL.createObjectURL") {
		t.Fatalf("shim missing the createObjectURL registry: %s", doc)
	}
	// Detached anchors (createElement -> click() without appendChild) never
	// reach the document listener; their programmatic clicks must be routed.
	if !strings.Contains(doc, "HTMLAnchorElement.prototype.click") {
		t.Fatalf("shim missing the programmatic-click route: %s", doc)
	}
}

// The bridge must only install when a host frame exists. Opened top-level
// (direct render-origin visit or a share) there is no sandbox and native
// downloads already work — intercepting there would break them, and share
// pages get no bridge in v1. Widget renders never carry this block at all
// (av-fafu) — see widget_test.go.
func TestShimDownloadBridgeIsFramedOnly(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)
	if !strings.Contains(doc, "if (window.parent !== window) {") {
		t.Fatalf("download bridge must be guarded to framed (gallery-embedded) contexts: %s", doc)
	}
}

// The link navigation bridge (av-r0dk): the sandbox omits allow-popups, so a
// target=_blank anchor is dropped and a plain anchor would navigate the iframe
// itself. The shim intercepts external http(s) anchor activations and posts the
// URL to the host, which owns approval and opens it in a new tab. Downloads
// (blob:/data:) still win over navigation, and same-origin/hash/mailto/
// javascript: links are left to their native behavior.
func TestShimInstallsLinkNavigationBridge(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	if !strings.Contains(doc, "__avNavigate") {
		t.Fatalf("shim missing the link navigation bridge message: %s", doc)
	}
	// The interception must distinguish navigation hrefs from download hrefs;
	// downloads keep their own message and still win on click.
	if !strings.Contains(doc, "isExternalLinkHref") {
		t.Fatalf("shim missing the external-link predicate: %s", doc)
	}
	// The resolved URL is compared against location.origin so hash-only,
	// relative, javascript:, and mailto: links are untouched.
	if !strings.Contains(doc, "location.origin") {
		t.Fatalf("shim must resolve against the document origin: %s", doc)
	}
	// The download bridge survives the addition.
	if !strings.Contains(doc, "__avDownload") {
		t.Fatalf("shim lost the download bridge: %s", doc)
	}
}

// The module-worker interceptor (av-yvtb): Chrome refuses module-worker script
// fetches for an opaque origin, so Worker({type:'module'}) silently hangs in the
// sandbox. The preamble wraps the Worker constructor and, on the module-worker +
// opaque-origin case, posts a generic __avCapabilityWarning diagnostic to the
// host frame (naming the 'module-worker' capability), pinned to the app origin
// like every other bridge — so the host can warn.
func TestShimInstallsModuleWorkerInterceptor(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	// The generic message shape the host's banner listener validates.
	if !strings.Contains(doc, "__avCapabilityWarning") {
		t.Fatalf("shim missing the capability-warning diagnostic message: %s", doc)
	}
	// The module-worker detection names its capability slug so the host can map
	// it to support copy.
	if !strings.Contains(doc, "'module-worker'") {
		t.Fatalf("shim must name the module-worker capability: %s", doc)
	}
	// It must gate on the module worker type and the opaque origin, not fire for
	// classic workers or top-level (real-origin) renders.
	if !strings.Contains(doc, "options.type === 'module'") {
		t.Fatalf("interceptor must gate on the module worker type: %s", doc)
	}
	// Gate on self.origin (the effective/opaque origin), not location.origin —
	// the latter reports the URL's tuple origin for an http-loaded opaque
	// document and would never match 'null'.
	if !strings.Contains(doc, "self.origin === 'null'") {
		t.Fatalf("interceptor must gate on the opaque ('null') effective origin: %s", doc)
	}
	// The diagnostic is pinned to the app origin like every other shim message.
	if !strings.Contains(doc, "API_ORIGIN") {
		t.Fatalf("module-worker messages must be pinned to the app origin: %s", doc)
	}
	// Runtime behavior is unchanged: the real Worker is still constructed.
	if !strings.Contains(doc, "NativeWorker") {
		t.Fatalf("interceptor must still construct the real Worker: %s", doc)
	}
	// The diagnostic fires at load and can race the host's listener, so it is
	// buffered and replayed on the host's readiness ping — delivery must not
	// depend on the host already listening when the worker is constructed.
	if !strings.Contains(doc, "__avHostReady") {
		t.Fatalf("interceptor must replay the diagnostic on the host-ready handshake: %s", doc)
	}
}

// Like the other bridges, the module-worker interceptor installs framed-only —
// guarded by the same window.parent check — so top-level and share renders
// (which have a real origin and run module workers fine) neither install it nor
// warn.
func TestShimModuleWorkerInterceptorIsFramedOnly(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)
	// The interceptor block sits inside the framed guard; the diagnostic marker
	// must appear after the guard opens.
	guard := strings.Index(doc, "if (window.parent !== window) {")
	marker := strings.Index(doc, "__avCapabilityWarning")
	if guard < 0 || marker < 0 || marker < guard {
		t.Fatalf("module-worker interceptor must be guarded to framed contexts: %s", doc)
	}
}

// The clipboard bridge (av-hll6) proxies navigator.clipboard read/write through
// the host frame: it replaces the API, posts the host-validated message shape,
// and pins the request to the app origin like every other shim message. Like
// the download bridge it installs framed-only (guarded by the same
// window.parent check), so top-level/share renders are unaffected.
func TestShimInstallsClipboardBridge(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	// The message shape the host's clipboard listener validates.
	if !strings.Contains(doc, "__avClipboard") {
		t.Fatalf("shim missing the clipboard bridge message: %s", doc)
	}
	// The Clipboard API surface is actually replaced, not just referenced.
	if !strings.Contains(doc, "writeText:") || !strings.Contains(doc, "readText:") {
		t.Fatalf("shim must replace navigator.clipboard read/write: %s", doc)
	}
	if !strings.Contains(doc, "navigator") || !strings.Contains(doc, "'clipboard'") {
		t.Fatalf("shim must install onto navigator.clipboard: %s", doc)
	}
	// Requests are pinned to the app origin, never broadcast.
	if !strings.Contains(doc, "API_ORIGIN") {
		t.Fatalf("clipboard messages must be pinned to the app origin: %s", doc)
	}
}

// The File System Access picker polyfill (av-70t9): the sandboxed iframe's
// opaque origin makes showOpenFilePicker / showDirectoryPicker / showSaveFilePicker
// unreachable (Blink throws a SecurityError that no sandbox token re-enables),
// so the shim polyfills them on the classic <input type=file> picker, which
// Blink subjects to no sandbox check. Open/directory return FSA-shaped handles;
// save's createWritable routes through the download bridge. Like the other
// bridges, framed-only (co-located inside the window.parent guard).
func TestShimInstallsFSAPickerPolyfill(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	// All three FSA entry points are replaced on window.
	for _, name := range []string{"showOpenFilePicker", "showDirectoryPicker", "showSaveFilePicker"} {
		if !strings.Contains(doc, "window."+name) {
			t.Fatalf("shim must polyfill %s: %s", name, doc)
		}
	}
	// The polyfill backs onto <input type=file>, the one picker Blink allows
	// inside a sandboxed frame.
	if !strings.Contains(doc, "input.type = 'file'") {
		t.Fatalf("FSA polyfill must use an <input type=file> fallback: %s", doc)
	}
	// Directories use the webkitdirectory attribute so one pick yields a folder.
	if !strings.Contains(doc, "webkitdirectory") {
		t.Fatalf("showDirectoryPicker must fall back to webkitdirectory: %s", doc)
	}
	// A canceled picker rejects with AbortError, matching native FSA semantics.
	if !strings.Contains(doc, "AbortError") {
		t.Fatalf("canceled picker must reject with AbortError: %s", doc)
	}
	// File handles carry the FSA surface artifacts actually call.
	if !strings.Contains(doc, "getFile") || !strings.Contains(doc, "createWritable") {
		t.Fatalf("file handles must expose getFile/createWritable: %s", doc)
	}
	// Directory handles are async-iterable (values/entries/keys + the default
	// async iterator), the shape `for await (const h of dir.values())` needs.
	if !strings.Contains(doc, "Symbol.asyncIterator") {
		t.Fatalf("directory handles must be async-iterable: %s", doc)
	}
	// The directory tree is reconstructed from webkitRelativePath so nested
	// walks (for await ... of subdirHandle.values()) work, not just a flat list.
	if !strings.Contains(doc, "webkitRelativePath") {
		t.Fatalf("showDirectoryPicker must rebuild the tree from webkitRelativePath: %s", doc)
	}
}

// The save picker has no native save dialog in a sandboxed iframe, so
// createWritable materializes a download by reusing the av-ryby download
// bridge (a detached blob:-href anchor click) — NOT by adding allow-downloads
// to the sandbox or introducing a new host message type. This keeps the export
// surface single-path and the sandbox token set unchanged (downloads_test.go
// still asserts sandbox="allow-scripts" with no allow-downloads).
func TestShimFSASaveReusesDownloadBridge(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	// The save writable triggers a download via a detached anchor click, the
	// same vector the download bridge intercepts.
	if !strings.Contains(doc, "a.download = filename") || !strings.Contains(doc, "a.click()") {
		t.Fatalf("createWritable.close() must trigger the download bridge via an anchor click: %s", doc)
	}
	// No separate host message for saves — the bytes ride __avDownload like
	// every other export, so the host's single download listener handles them.
	if strings.Contains(doc, "__avSave") {
		t.Fatalf("save must reuse the __avDownload bridge, not a new message type: %s", doc)
	}
	// The writable stream honors the WriteParams form ({type:'write', data})
	// that spec-conformant artifacts pass, not just bare Blob/ArrayBuffer.
	if !strings.Contains(doc, "data.type === 'write'") {
		t.Fatalf("createWritable.write must accept the WriteParams form: %s", doc)
	}
}

// The asset source is a system source, not an approved one: it is added by the
// render surface and never appears in the allowlist editor. What it must be is
// an absolute, path-scoped URL. A path-only source would be resolved against
// whatever the browser is comparing it to, and the artifact's own frame has an
// opaque origin — so a vendored payload's fetch would be blocked by the very
// policy that is supposed to permit it. The trailing slash keeps it a prefix
// over one artifact's assets rather than a grant over the whole origin.
func TestBuildCSPCarriesTheAbsoluteAssetSource(t *testing.T) {
	const appOrigin = "https://app.example.com"
	rd := &Renderer{cfg: Config{RenderOrigin: "https://render.example.com"}}

	base := rd.assetBaseURL("art-1")
	if base != "https://render.example.com/a/art-1/assets/" {
		t.Fatalf("asset base %q must be absolute and path-scoped to the artifact", base)
	}

	csp := buildCSP(nil, appOrigin, base)
	// Every directive a vendored payload can load under: the runtime pass's
	// arrive by fetch, markup assets (av-oz40) through the element that names
	// them.
	for _, name := range []string{"connect-src", "img-src", "font-src", "media-src", "style-src", "script-src"} {
		d, ok := directive(t, csp, name)
		if !ok {
			t.Fatalf("%s directive missing", name)
		}
		if !strings.Contains(d, base) {
			t.Fatalf("%s %q must carry the asset source %q", name, d, base)
		}
	}

	// And it costs an artifact without assets nothing.
	if strings.Contains(buildCSP(nil, appOrigin, ""), "/assets/") {
		t.Fatalf("an artifact with no assets must keep the policy it had before assets existed")
	}
}

// av-kmwj: a request the CSP blocks must be reported to the *host* frame, never
// prompted for inside the artifact's own DOM (which the artifact controls and
// could forge). The reporter listens for securitypolicyviolation and posts the
// origin to the parent, pinned to the app origin like every other bridge.
func TestPreambleReportsCSPViolationsToHost(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	if !strings.Contains(doc, "securitypolicyviolation") {
		t.Fatalf("preamble must listen for CSP violations: %s", doc)
	}
	if !strings.Contains(doc, "__avNetwork") {
		t.Fatalf("violations must be posted to the host as __avNetwork: %s", doc)
	}
	// Framed-only, like every other bridge: a top-level render or a share has
	// no trusted chrome to host a prompt, so there is nobody to report to.
	if !strings.Contains(doc, "if (window.parent !== window) {") {
		t.Fatalf("the reporter must sit inside the framed-only guard: %s", doc)
	}
}

// The report that matters most is the one an artifact triggers on its first
// line — an <img src> in the initial markup — and that fires before the host
// page has attached its listener. A one-shot postMessage there is lost, so the
// preamble buffers until the host's __avHostReady ping and flushes then
// (the same handshake av-yvtb's capability diagnostic uses).
//
// Buffer-then-flush, not the diagnostic's post-and-replay: that one is
// idempotent on the host, where a duplicated report would queue a second
// prompt for an origin the user just answered.
func TestPreambleBuffersReportsUntilTheHostIsListening(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	for _, want := range []string{"__avHostReady", "queuedReports", "hostReady"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("the reporter must buffer against the host handshake (%s): %s", want, doc)
		}
	}
	// The queue is drained, not replayed: a second flush would re-prompt. The
	// assertion names the clearing statement specifically — the declaration
	// `var queuedReports = []` would satisfy a looser one while the flush
	// re-sent everything on every ping.
	if !strings.Contains(doc, "\n        queuedReports = [];") {
		t.Fatalf("the flush must clear the queue: %s", doc)
	}
	// A violation never posts directly; everything goes through the buffer.
	if strings.Contains(doc, "{ __avNetwork: true, artifactId: ARTIFACT_ID, origin: origin, directive: directive },") {
		t.Fatalf("reports must go through sendReport, not straight to postMessage: %s", doc)
	}
}

// Only violations of directives the allowlist actually builds are reported. An
// <iframe> blocked by default-src 'none' would still be blocked after the user
// approved its origin — no allowlist entry reaches frame-src — so prompting
// there would promise a fix that never arrives.
func TestPreambleReportsOnlyAllowlistGovernedDirectives(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)

	// The -elem/-attr variants matter: browsers report those as the effective
	// directive even when the policy only spells out the parent.
	for _, name := range []string{
		"'script-src'", "'script-src-elem'", "'worker-src'", "'style-src'",
		"'img-src'", "'font-src'", "'media-src'", "'connect-src'", "'form-action'",
	} {
		if !strings.Contains(doc, name) {
			t.Fatalf("%s is built from the allowlist and must be reportable: %s", name, doc)
		}
	}
	if strings.Contains(doc, "'frame-src'") {
		t.Fatalf("frame-src is not built from the allowlist; approving its origin would not unblock it: %s", doc)
	}
}

// Origins the user answered "don't ask again" for are inlined so a repeat
// violation stays silent instead of re-prompting on every load. They must never
// appear in the CSP — that is built from allow decisions alone.
func TestPreambleInlinesBlockedOriginsWithoutWideningCSP(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil,
		originPolicy{Blocked: []string{"https://tracker.example.com"}}, false, false, false, nil)

	if !strings.Contains(doc, `["https://tracker.example.com"]`) {
		t.Fatalf("blocked origins must be inlined for suppression: %s", doc)
	}
	// Both halves, named as statements: seeding the set is useless without the
	// guard that reads it, and the guard's absence leaves the word behind.
	if !strings.Contains(doc, "silencedOrigins[o] = true;") {
		t.Fatalf("blocked origins must seed the reporter's suppression set: %s", doc)
	}
	if !strings.Contains(doc, "if (silencedOrigins[origin]) return;") {
		t.Fatalf("a silenced origin must be dropped before it is reported: %s", doc)
	}
	if !strings.Contains(doc, "silencedOrigins[origin] = true;") {
		t.Fatalf("a reported origin must join the set, or a retry loop spams the host: %s", doc)
	}
	if csp := buildCSP(nil, "https://app.test", ""); strings.Contains(csp, "tracker.example.com") {
		t.Fatalf("a block decision must never widen the CSP: %s", csp)
	}
}

// An artifact with no block decisions must still inline a valid empty array,
// never `null` — null.forEach would throw and take the whole preamble with it.
func TestPreambleNilBlockedIsEmptyArray(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)
	if !strings.Contains(doc, "var BLOCKED_ORIGINS = [];") {
		t.Fatalf("nil blocked list should inline an empty array, got: %s", doc)
	}
}

// av-kmwj, the redirect loop. picsum.photos serves images by 302-ing to
// fastly.picsum.photos, and CSP re-checks every redirect hop — so an artifact
// whose allowlist names picsum.photos still has its images blocked. The
// violation report names the *pre-redirect* URL, because the spec strips the
// destination rather than let a policy probe where a cross-origin redirect
// leads. The reporter therefore sees an origin that is already allowed.
//
// Prompting there is worse than useless: it offers a permission that is already
// granted, the request fails identically on the next load, and the prompt comes
// back forever. The reporter must recognise the case and hand it to the
// capability banner instead.
func TestPreambleDoesNotPromptForAnAlreadyAllowedOrigin(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil,
		originPolicy{Allowed: []string{"https://picsum.photos"}}, false, false, false, nil)

	if !strings.Contains(doc, `var ALLOWED_ORIGINS = ["https://picsum.photos"];`) {
		t.Fatalf("the CSP's own origins must be inlined for the reporter to recognise them: %s", doc)
	}
	// The branch, named as a statement: an allowed origin diverts to the
	// capability channel and returns before any report is sent.
	if !strings.Contains(doc, "if (allowedOrigins[origin]) {") {
		t.Fatalf("an already-allowed origin must not reach the prompt: %s", doc)
	}
	if !strings.Contains(doc, "warnCapability('redirected-origin', uri)") {
		t.Fatalf("the redirect case must explain itself through the capability banner: %s", doc)
	}
	if !strings.Contains(doc, "(ALLOWED_ORIGINS || []).forEach") {
		t.Fatalf("the allowed set must be built before the listener runs: %s", doc)
	}
}

// The three states stay distinct. Allowed and blocked are inlined separately
// because they mean opposite things to the reporter — one is "already yes, so
// explain", the other "already no, so say nothing" — and an origin in neither
// is the only one worth a prompt.
func TestPreambleInlinesAllowedAndBlockedSeparately(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{
		Allowed: []string{"https://cdn.example.com"},
		Blocked: []string{"https://tracker.example.com"},
	}, false, false, false, nil)

	if !strings.Contains(doc, `var ALLOWED_ORIGINS = ["https://cdn.example.com"];`) {
		t.Fatalf("allowed origins must inline on their own: %s", doc)
	}
	if !strings.Contains(doc, `var BLOCKED_ORIGINS = ["https://tracker.example.com"];`) {
		t.Fatalf("blocked origins must inline on their own: %s", doc)
	}
	// A refusal still never reaches the policy.
	if csp := buildCSP([]string{"https://cdn.example.com"}, "https://app.test", ""); strings.Contains(csp, "tracker.example.com") {
		t.Fatalf("a block decision must never widen the CSP: %s", csp)
	}
}

// The allowed set the reporter compares against is the artifact's allowlist —
// the same slice buildCSP was handed — rather than a second read that could
// disagree with it. The check is only meaningful if the two are the same set.
func TestOriginPolicyTakesAllowedFromTheArtifactAllowlist(t *testing.T) {
	rd, st := newTestRenderer(t, "abc", "<html><head></head><body>hi</body></html>")
	ctx := context.Background()
	if err := st.SetOriginDecision(ctx, 1, "abc", "https://cdn.example.com", store.DecisionAllow, "runtime"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetOriginDecision(ctx, 1, "abc", "https://tracker.example.com", store.DecisionBlock, "runtime"); err != nil {
		t.Fatal(err)
	}
	a, err := st.GetArtifact(ctx, 1, "abc")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rd.originPolicyFor(renderRequest("/a/abc", "abc", 1), a)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(policy.Allowed, a.NetworkAllowlist) {
		t.Fatalf("allowed must be the artifact's allowlist verbatim: %v vs %v", policy.Allowed, a.NetworkAllowlist)
	}
	if !reflect.DeepEqual(policy.Blocked, []string{"https://tracker.example.com"}) {
		t.Fatalf("blocked must hold only the refusals: %v", policy.Blocked)
	}
}

// prependToHead puts markup first inside the head however the start tag is
// written, which is what lets the preamble run before any artifact script and
// a share's preview tags lead the page's own.
func TestPrependToHeadOpensTheHead(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"bare", `<html><head><title>t</title></head>`, "<html><head>\nX<title>t</title></head>"},
		{"attributes", `<head prefix="og: https://ogp.me/ns#"><meta>`, "<head prefix=\"og: https://ogp.me/ns#\">\nX<meta>"},
		{"upper case", `<HTML><HEAD LANG=en><TITLE>t</TITLE>`, "<HTML><HEAD LANG=en>\nX<TITLE>t</TITLE>"},
		{"quoted >", `<head data-x="a>b"><meta>`, "<head data-x=\"a>b\">\nX<meta>"},
		{"commented head", `<!-- <head> --><head lang="en"><meta>`, "<!-- <head> --><head lang=\"en\">\nX<meta>"},
		{"header is not head", `<title>t</title></head><body><header>h</header>`, "X\n<title>t</title></head><body><header>h</header>"},
		{"implicit head script", `<!doctype html><title>t</title><script>throw 1</script></head>`, "<!doctype html>\nX<title>t</title><script>throw 1</script></head>"},
		{"implicit body", `<title>t</title></head><main><script>{}</script></main>`, "X\n<title>t</title></head><main><script>{}</script></main>"},
		{"implicit head and body", `<!doctype html><html><main><script>{}</script></main>`, "<!doctype html><html>\nX<main><script>{}</script></main>"},
		{"plain text starts body", "Hello <head>later", "X\nHello <head>later"},
		{"document prefix", "\uFEFF<!DOCTYPE html>\n<!-- </head> --><html>\t<head>", "\uFEFF<!DOCTYPE html>\n<!-- </head> --><html>\t<head>\nX"},
		{"inert template", `<!doctype html><template><script type="application/json">{}</script></template></head>`, "<!doctype html>\nX<template><script type=\"application/json\">{}</script></template></head>"},
		{"no head at all", `<body><header>h</header></body>`, "X\n<body><header>h</header></body>"},
	} {
		if got := prependToHead(tc.in, "X"); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// barMarker is a line only barScript contains, so its presence in a served
// document is the script's presence.
const barMarker = "// ---- Artifact bar (Exh-i8q4) ----"

// The artifact bar's frame half (Exh-i8q4) goes only where Jigsmith's own page
// frames the render: the detail frame, and the version and agent previews,
// whose hosts ignore it. A widget tile, a public link and the attributed share
// wrapper carry none of it. Top-level renders are excluded at runtime by the
// script's own window.parent guard (TestBarScriptIsInertTopLevel).
func TestBarScriptPlacement(t *testing.T) {
	rd, st, link, _ := newShareWidgetFixture(t)

	private := serve(t, rd, "abc")
	if !strings.Contains(private, barMarker) {
		t.Fatal("a framed artifact render carries the bar script")
	}
	// The names the agent guidance tells artifacts to use (agentguidance_test.go
	// pins the same strings), so prompt and implementation cannot drift apart.
	for _, name := range []string{`jigsmith-bar`, `meta[name="jigsmith-bar"]`, `'overlay'`, `'--jigsmith-bar'`, `var(--jigsmith-bar, 0px)`} {
		if !strings.Contains(private, name) {
			t.Errorf("served preamble is missing %s", name)
		}
	}

	if got := serveWidget(t, rd, "abc").Body.String(); strings.Contains(got, barMarker) {
		t.Error("a widget has no bar and gets no bar script")
	}
	if got := serveShare(t, rd, link).Body.String(); strings.Contains(got, barMarker) {
		t.Error("a public link is not framed by Jigsmith's detail page and gets no bar script")
	}

	rd.cfg.ShareAttributionEnabled = true
	if err := st.UpdateArtifact(context.Background(), 1, "abc", map[string]any{"share_attribution": "show"}); err != nil {
		t.Fatal(err)
	}
	attributed := serveShare(t, rd, link).Body.String()
	if !strings.Contains(attributed, `id="jigsmith-attribution"`) {
		t.Fatal("fixture: expected the attributed share document")
	}
	if strings.Contains(attributed, barMarker) {
		t.Error("the attributed, host-less share gets no bar script")
	}

	vr, _ := newVersionedRenderer(t)
	if got := serveVersion(vr, "abc", 1, versionToken("abc", 1, 1)).Body.String(); !strings.Contains(got, barMarker) {
		t.Error("a version preview carries the bar script (its host does not listen, so it is inert)")
	}
}

// barHarnessPrelude is a minimal fake window and document for barScript:
// listeners are recorded so a scenario can fire events, and every postMessage
// is captured with its target origin.
const barHarnessPrelude = `
var API_ORIGIN = 'https://app.test', ARTIFACT_ID = 'abc';
var listeners = {}, docListeners = {}, posted = [], now = 1000;
Date.now = function() { return now; };
var parentWin = { postMessage: function(msg, target) { posted.push({ msg: msg, target: target }); } };
var rootStyle = {}, root = { style: { setProperty: function(k, v) { rootStyle[k] = v; } } };
var metaContent = null, metaName = 'jigsmith-bar';
// A whole document's metas in order, for a test that needs more than one.
var metas = null;
var document = {
  readyState: 'complete',
  documentElement: root,
  scrollingElement: { scrollTop: 0, scrollHeight: 2000, clientHeight: 500 },
  // As in a browser, a selector list matches whichever element comes first.
  querySelector: function(sel) {
    var found = (metas || (metaContent === null ? [] : [[metaName, metaContent]]))
      .find(function(meta) { return sel.split(', ').includes('meta[name="' + meta[0] + '"]'); });
    return found ? { getAttribute: function() { return found[1]; } } : null;
  },
  addEventListener: function(type, fn) { (docListeners[type] = docListeners[type] || []).push(fn); }
};
var window = {
  parent: parentWin,
  addEventListener: function(type, fn) { (listeners[type] = listeners[type] || []).push(fn); }
};
function fire(type, e) { (listeners[type] || []).forEach(function(fn) { fn(e); }); }
function scrollTo(el, top) { el.scrollTop = top; fire('scroll', { target: el }); }
function sent() { return posted.map(function(p) { return p.msg; }); }
var idle;
function clearTimeout() { idle = null; }
function setTimeout(fn) { idle = fn; }
function track(enabled) {
  fire('message', { source: parentWin, origin: API_ORIGIN, data: { __avBarHeight: 0, trackScroll: enabled } });
}
function run() { eval(BAR_SCRIPT); }
`

// barHarness runs barScript in node against barHarnessPrelude's fakes, then
// the scenario, which drives them and prints one JSON object. Skipped without
// node, like the other node suites (node is already a build dependency).
func barHarness(t *testing.T, scenario string) map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; the bar script's behaviour tests need it")
	}
	script, _ := json.Marshal(barScript)
	js := barHarnessPrelude + "var BAR_SCRIPT = " + string(script) + ";\n" + scenario
	path := filepath.Join(t.TempDir(), "bar.js")
	if err := os.WriteFile(path, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, path).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var result map[string]any
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	return result
}

func TestBarScriptReportsScrollDirectionAndUse(t *testing.T) {
	got := barHarness(t, `
run();
var doc = document.scrollingElement;
scrollTo(doc, 100);   // first sighting: counted from the top, so a single jump is down
scrollTo(doc, 200);   // still down: not re-sent
scrollTo(doc, 300);   // still down: not re-sent
scrollTo(doc, 301);   // under 3px: nothing
scrollTo(doc, 250);   // up
scrollTo(doc, 1498);  // within 4px of the end
scrollTo(doc, 2);     // top
var small = { scrollTop: 0, scrollHeight: 530, clientHeight: 500 };
scrollTo(small, 20);  // under 40px of overflow: ignored
fire('scroll', { target: document }); // the document maps to scrollingElement: top, not re-sent
fire('pointerdown', {});
now += 100; fire('keydown', {});      // within 300ms: throttled
now += 300; fire('keydown', {});
scrollTo(doc, 2);     // top again, reported because use reset the last direction
console.log(JSON.stringify({ sent: sent(), targets: posted.map(function(p) { return p.target; }) }));
`)
	want := `[{"__avBar":"mode","artifactId":"abc","mode":"band"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"down"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"up"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"end"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"top"},` +
		`{"__avBar":"use","artifactId":"abc"},` +
		`{"__avBar":"use","artifactId":"abc"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"top"}]`
	gotSent, err := json.Marshal(got["sent"])
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSent) != want {
		t.Errorf("messages:\n got %s\nwant %s", gotSent, want)
	}
	for _, target := range got["targets"].([]any) {
		if target != "https://app.test" {
			t.Errorf("posted to %v, want the app origin", target)
		}
	}
}

// When the host asks for distance, keep the whole gesture, including the
// sub-threshold steps immediately following a resize of the reserved band.
func TestBarScriptTracksPhoneScroll(t *testing.T) {
	got := barHarness(t, `
run();
var doc = document.scrollingElement;
track(true);
fire('pointerdown', {pointerType: 'touch'});
fire('touchstart', {touches: [{}]});
scrollTo(doc, 12);
fire('resize', {});
scrollTo(doc, 13);
scrollTo(doc, 12.5);
var held = !!idle;
fire('touchend', {touches: []});
scrollTo(doc, 15);
idle();
now += 400;
fire('pointerdown', {pointerType: 'touch'});
fire('pointerup', {pointerType: 'touch'});
console.log(JSON.stringify({held: held, steps: sent().map(m => m.delta || m.__avBar)}));
`)
	assert.Equal(t, false, got["held"])
	assert.Equal(t, []any{"mode", 12.0, 1.0, -0.5, 2.5, "settle", "use"}, got["steps"])
}

func TestBarScriptTapBeforePreviousScrollSettles(t *testing.T) {
	got := barHarness(t, `
run();
track(true);
var doc = document.scrollingElement;
scrollTo(doc, 500);
idle();
fire('pointerdown', {pointerType: 'touch'});
fire('touchstart', {touches: [{}]});
scrollTo(doc, 475);
now += 400;
fire('pointerup', {pointerType: 'touch'}); // a drag never counts as use
fire('touchend', {touches: []});
var afterDrag = sent().at(-1).__avBar;
now += 30;
fire('pointerdown', {pointerType: 'touch'});
fire('touchstart', {touches: [{}]});
fire('pointerup', {pointerType: 'touch'}); // a new tap before the idle timer
fire('touchend', {touches: []});
console.log(JSON.stringify({afterDrag: afterDrag, events: sent().map(m => m.delta || m.__avBar)}));
`)
	assert.Equal(t, "scroll", got["afterDrag"])
	assert.Equal(t, []any{"mode", 500.0, "settle", -25.0, "use"}, got["events"])
}

func TestBarScriptDragBackFromResizingEnd(t *testing.T) {
	got := barHarness(t, `
run();
track(true);
var doc = document.scrollingElement;
fire('touchstart', {touches: [{clientY: 300}]});
scrollTo(doc, 1500);
doc.clientHeight -= 40;
fire('resize', {});
scrollTo(doc, 1498); // re-anchoring under a stationary finger
scrollTo(doc, 1500);
fire('touchmove', {touches: [{clientY: 320}]});
scrollTo(doc, 1480); // a real drag up leaves the end
fire('touchmove', {touches: [{clientY: 315}]});
scrollTo(doc, 1485);
console.log(JSON.stringify({steps: sent().slice(1).map(m => m.delta)}));
`)
	assert.Equal(t, []any{1500.0, -20.0, 5.0}, got["steps"])
}

func TestBarScriptResetsDirectionWhenTrackingChanges(t *testing.T) {
	got := barHarness(t, `
run();
var doc = document.scrollingElement;
scrollTo(doc, 300);
scrollTo(doc, 200); // last reported direction was up
track(true);
scrollTo(doc, 400); // phone scroll compacts the bar
track(false);
scrollTo(doc, 350); // the first up after the switch must expand it
track(false);       // a height update alone does not reset direction
scrollTo(doc, 300);
console.log(JSON.stringify({events: sent().map(m => m.delta || m.dir || m.__avBar), pending: !!idle}));
`)
	assert.Equal(t, []any{"mode", "down", "up", 200.0, "up"}, got["events"])
	assert.Equal(t, false, got["pending"])
}

func TestBarScriptPinsFractionalPhoneEndAfterRelease(t *testing.T) {
	got := barHarness(t, `
run();
track(true);
scrollTo(document.scrollingElement, 1499.75);
idle();
fire('pointerdown', {pointerType: 'touch'});
fire('pointerup', {pointerType: 'touch'});
console.log(JSON.stringify({events: sent().map(m => m.dir || m.__avBar)}));
`)
	assert.Equal(t, []any{"mode", "end", "settle"}, got["events"])
}

func TestBarScriptTracksPanelEndsAndOverscroll(t *testing.T) {
	got := barHarness(t, `
run();
track(true);
fire('touchstart', {touches: [{}]});
var panel = { scrollTop: 0, scrollHeight: 900, clientHeight: 400 };
scrollTo(document.scrollingElement, 600);
scrollTo(panel, -14);
scrollTo(panel, 10);
scrollTo(panel, 505);
scrollTo(panel, 500);
panel.clientHeight -= 40;
fire('resize', {});
scrollTo(panel, 510);
now += 100;
scrollTo(panel, 529);
scrollTo(panel, 527);
console.log(JSON.stringify({steps: sent().slice(1).map(m => [m.delta, m.remaining])}));
`)
	assert.Equal(t, []any{[]any{600.0, 240.0}, []any{10.0, 240.0}, []any{490.0, 0.0}, []any{-2.0, 13.0}}, got["steps"])
}

// Exh-zhq4: the band is the frame's viewport, so a bar state change resizes the
// page under the person and the browser moves the scroll position to match. A
// small movement right after a resize is that, not the person scrolling; sent
// back as a direction it drove the bar that caused it, and at the end of a long
// artifact the two flipped each other's state several times a second.
func TestBarScriptIgnoresReclampAfterFrameResize(t *testing.T) {
	got := barHarness(t, `
run();
var doc = document.scrollingElement;   // 2000 tall in a 500px frame: end at 1500
scrollTo(doc, 700);                    // the person scrolls down: reported
// The bar compacts; this frame grows and the platform re-anchors the position
// 20px up. Two more steps of the same, and none of it is a person scrolling.
fire('resize', {});
scrollTo(doc, 680);
scrollTo(doc, 660);
now += 50;                             // the band settles
scrollTo(doc, 700);                    // the person drags on: down, already sent
scrollTo(doc, 1497);                   // and reaches the end: reported
console.log(JSON.stringify({ sent: sent() }));
`)
	want := `[{"__avBar":"mode","artifactId":"abc","mode":"band"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"down"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"end"}]`
	gotSent, err := json.Marshal(got["sent"])
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSent) != want {
		t.Errorf("messages:\n got %s\nwant %s", gotSent, want)
	}
}

func TestBarScriptRemembersEndReachedDuringResize(t *testing.T) {
	got := barHarness(t, `
run();
var doc = document.scrollingElement;
scrollTo(doc, 1460);
fire('resize', {});
scrollTo(doc, 1500);
now += 400;
fire('pointerdown', {});
console.log(JSON.stringify({events: sent().map(m => m.dir || m.__avBar)}));
`)
	assert.Equal(t, []any{"mode", "down"}, got["events"])
}

// Exh-zhq4, the press: a press inside the artifact compacts the bar so a tool
// that never scrolls is not left with full controls over it. At the end of the
// page there is nothing to uncover, and compacting there only shrinks the bar
// until the drag that follows reaches the end again and grows it back.
func TestBarScriptDoesNotCompactOnUseAtTheEnd(t *testing.T) {
	got := barHarness(t, `
run();
var doc = document.scrollingElement;
scrollTo(doc, 1500);       // the end
fire('pointerdown', {});   // pressing there: quiet
now += 400;
scrollTo(doc, 1200);       // up, and the end is left
fire('pointerdown', {});   // pressing mid-page: reported
console.log(JSON.stringify({ sent: sent() }));
`)
	want := `[{"__avBar":"mode","artifactId":"abc","mode":"band"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"end"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"up"},` +
		`{"__avBar":"use","artifactId":"abc"}]`
	gotSent, err := json.Marshal(got["sent"])
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSent) != want {
		t.Errorf("messages:\n got %s\nwant %s", gotSent, want)
	}
}

// Exh-zhq4, the other half: at the end of a scroller there is nothing below to
// reveal, so pushing down must leave the bar where it is. The band handing room
// back *moves* the end, so without this the push through that room compacts the
// bar, which hands the room back again, and the bar shrinks and expands around
// the person's finger every time they push at the bottom.
func TestBarScriptKeepsTheBarAtTheEndOfAScroller(t *testing.T) {
	got := barHarness(t, `
run();
var doc = document.scrollingElement;   // 2000 tall in 500px: end at 1500
scrollTo(doc, 1400);                   // the person scrolls down: reported
scrollTo(doc, 1500);                   // and reaches the end: reported
// The bar expands, so this frame shrinks by 40 and the end moves to 1540.
doc.clientHeight = 460;
fire('resize', {});
now += 100;                            // the band settles
scrollTo(doc, 1520);                   // the person pushes on: quiet
scrollTo(doc, 1540);                   // the end again: quiet
scrollTo(doc, 1530);                   // up: reported, and the end is left
scrollTo(doc, 1300);                   // up: not re-sent
scrollTo(doc, 1400);                   // down again: reported
console.log(JSON.stringify({ sent: sent() }));
`)
	want := `[{"__avBar":"mode","artifactId":"abc","mode":"band"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"down"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"end"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"up"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"down"}]`
	gotSent, err := json.Marshal(got["sent"])
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSent) != want {
		t.Errorf("messages:\n got %s\nwant %s", gotSent, want)
	}
}

// The end of a scroller is read from its live geometry, not remembered: content
// arriving below the end and a page that stops scrolling both have to free the
// bar again, and a press inside a panel at its own end is the same case as one
// at the end of the page.
func TestBarScriptFreesTheEndWhenTheGeometryChanges(t *testing.T) {
	for name, tc := range map[string]struct{ scenario, want string }{
		"content arrives below the end": {`
var doc = document.scrollingElement;   // 2000 tall in 500px: end at 1500
scrollTo(doc, 1500);                   // the person reaches the end
doc.scrollHeight = 4000;               // a list appends below it
scrollTo(doc, 1700);                   // and they scroll into it: reported
`, `[{"__avBar":"mode","artifactId":"abc","mode":"band"},` +
			`{"__avBar":"scroll","artifactId":"abc","dir":"end"},` +
			`{"__avBar":"scroll","artifactId":"abc","dir":"down"}]`},

		"the page stops scrolling": {`
var doc = document.scrollingElement;
scrollTo(doc, 1500);                   // the end
doc.scrollHeight = 520;                // 20px of overflow: too short to scroll
fire('pointerdown', {});               // a press is the only way to compact: reported
`, `[{"__avBar":"mode","artifactId":"abc","mode":"band"},` +
			`{"__avBar":"scroll","artifactId":"abc","dir":"end"},` +
			`{"__avBar":"use","artifactId":"abc"}]`},

		"a panel at its own end": {`
var doc = document.scrollingElement;
var panel = { scrollTop: 0, scrollHeight: 900, clientHeight: 400 };
scrollTo(doc, 300);                    // the page, not at its end
scrollTo(panel, 500);                  // then a panel, to its end
fire('pointerdown', {});               // pressing in it: quiet
`, `[{"__avBar":"mode","artifactId":"abc","mode":"band"},` +
			`{"__avBar":"scroll","artifactId":"abc","dir":"down"},` +
			`{"__avBar":"scroll","artifactId":"abc","dir":"end"}]`},
	} {
		got := barHarness(t, "run();\n"+tc.scenario+"\nconsole.log(JSON.stringify({ sent: sent() }));\n")
		gotSent, err := json.Marshal(got["sent"])
		if err != nil {
			t.Fatal(err)
		}
		if string(gotSent) != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, gotSent, tc.want)
		}
	}
}

// A real gesture is bigger than the band, so it is reported even while the
// frame is resizing, and the quiet window is only as long as the resize.
func TestBarScriptStillReportsRealScrollingAroundAResize(t *testing.T) {
	got := barHarness(t, `
run();
var doc = document.scrollingElement;
scrollTo(doc, 700);                    // down
fire('resize', {});
scrollTo(doc, 200);                    // a page of scrolling, not a re-clamp: up
now += 50;                             // the band settles
scrollTo(doc, 190);                    // a small movement of the person's own
scrollTo(doc, 400);                    // down
console.log(JSON.stringify({ sent: sent() }));
`)
	want := `[{"__avBar":"mode","artifactId":"abc","mode":"band"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"down"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"up"},` +
		`{"__avBar":"scroll","artifactId":"abc","dir":"down"}]`
	gotSent, err := json.Marshal(got["sent"])
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSent) != want {
		t.Errorf("messages:\n got %s\nwant %s", gotSent, want)
	}
}

// Only an exact "overlay" (whitespace trimmed) opts in: a misspelling must
// leave the artifact uncovered. Overlay also pads keyboard focus clear of the
// bar (docs/artifact-bar.md §6.2).
func TestBarScriptModeRequiresExactOverlay(t *testing.T) {
	for content, want := range map[string]string{
		"null":           "band", // no meta at all
		`"overlay"`:      "overlay",
		`"  overlay\n"`:  "overlay",
		`"Overlay"`:      "band",
		`"overlay band"`: "band",
		`"overlays"`:     "band",
		`""`:             "band",
	} {
		got := barHarness(t, `
metaContent = `+content+`;
run();
console.log(JSON.stringify({ mode: sent()[0].mode, padding: rootStyle['scroll-padding-bottom'] || '' }));
`)
		if got["mode"] != want {
			t.Errorf("content %s: mode %v, want %s", content, got["mode"], want)
		}
		wantPadding := ""
		if want == "overlay" {
			wantPadding = "var(--jigsmith-bar, 0px)"
		}
		if got["padding"] != wantPadding {
			t.Errorf("content %s: scroll-padding-bottom %q, want %q", content, got["padding"], wantPadding)
		}
	}
}

// Artifacts from before the rename opt in, and lay themselves out, with the
// old names (Exh-i55c).
func TestBarScriptAcceptsTheOldNames(t *testing.T) {
	got := barHarness(t, `
metaName = 'exhibit-bar';
metaContent = 'overlay';
run();
fire('message', { source: parentWin, origin: API_ORIGIN, data: { __avBarHeight: 64 } });
console.log(JSON.stringify({ mode: sent()[0].mode, old: rootStyle['--exhibit-bar'], now: rootStyle['--jigsmith-bar'] }));
`)
	if got["mode"] != "overlay" || got["old"] != "64px" || got["now"] != "64px" {
		t.Errorf("got %v, want overlay and 64px under both names", got)
	}
}

func TestBarScriptPrefersTheNewMetaWhateverTheOrder(t *testing.T) {
	for _, metas := range []string{
		`[['exhibit-bar', 'band'], ['jigsmith-bar', 'overlay']]`,
		`[['jigsmith-bar', 'overlay'], ['exhibit-bar', 'band']]`,
	} {
		got := barHarness(t, `
metas = `+metas+`;
run();
console.log(JSON.stringify({ mode: sent()[0].mode }));
`)
		if got["mode"] != "overlay" {
			t.Errorf("%s: mode %q, want the jigsmith-bar one", metas, got["mode"])
		}
	}
}

func TestBarScriptModeWaitsForTheParsedDocument(t *testing.T) {
	got := barHarness(t, `
document.readyState = 'loading';
run();
var before = sent().length;
metaContent = 'overlay';
(docListeners.DOMContentLoaded || []).forEach(function(fn) { fn(); });
console.log(JSON.stringify({ before: before, mode: sent()[0].mode }));
`)
	if got["before"] != float64(0) || got["mode"] != "overlay" {
		t.Errorf("got %v, want no message before DOMContentLoaded and overlay after", got)
	}
}

func TestBarScriptHeightReceiverAcceptsOnlyTheHostsSaneNumbers(t *testing.T) {
	got := barHarness(t, `
run();
var results = {};
function offer(label, e) {
  delete rootStyle['--jigsmith-bar'];
  fire('message', e);
  results[label] = rootStyle['--jigsmith-bar'] || '';
}
function from(n) { return { origin: API_ORIGIN, source: parentWin, data: { __avBarHeight: n } }; }
offer('number', from(54));
offer('zero', from(0));
offer('max', from(400));
offer('fraction', from(30.5));
offer('string', from('54'));
offer('negative', from(-1));
offer('over', from(401));
offer('nan', from(NaN));
offer('infinity', from(Infinity));
offer('null', from(null));
offer('missing', { origin: API_ORIGIN, source: parentWin, data: {} });
offer('foreignOrigin', { origin: 'https://evil.test', source: parentWin, data: { __avBarHeight: 54 } });
offer('foreignSource', { origin: API_ORIGIN, source: {}, data: { __avBarHeight: 54 } });
console.log(JSON.stringify(results));
`)
	for label, want := range map[string]string{
		"number": "54px", "zero": "0px", "max": "400px", "fraction": "30.5px",
		"string": "", "negative": "", "over": "", "nan": "", "infinity": "", "null": "",
		"missing": "", "foreignOrigin": "", "foreignSource": "",
	} {
		if got[label] != want {
			t.Errorf("%s: --jigsmith-bar %q, want %q", label, got[label], want)
		}
	}
}

// The host asks for the mode once when its controls connect, because the
// frame's own announcement may have gone out before anyone listened. Only a
// valid message from the host is answered, and only with ask set.
func TestBarScriptAnswersTheHostsAskWithItsMode(t *testing.T) {
	got := barHarness(t, `
run();
var before = sent().length;
fire('message', { origin: API_ORIGIN, source: parentWin, data: { __avBarHeight: 0 } });
var plain = sent().length - before;
fire('message', { origin: 'https://evil.test', source: parentWin, data: { __avBarHeight: 0, ask: true } });
fire('message', { origin: API_ORIGIN, source: parentWin, data: { __avBarHeight: 'x', ask: true } });
var refused = sent().length - before - plain;
fire('message', { origin: API_ORIGIN, source: parentWin, data: { __avBarHeight: 0, ask: true } });
console.log(JSON.stringify({ plain: plain, refused: refused, last: sent()[sent().length - 1], total: sent().length - before }));
`)
	if got["plain"] != float64(0) || got["refused"] != float64(0) || got["total"] != float64(1) {
		t.Fatalf("only a valid ask is answered, once: %v", got)
	}
	if last, _ := got["last"].(map[string]any); last["__avBar"] != "mode" || last["mode"] != "band" {
		t.Errorf("answer = %v, want the mode", got["last"])
	}
}

func TestBarScriptIsInertTopLevel(t *testing.T) {
	got := barHarness(t, `
window.parent = window;
run();
console.log(JSON.stringify({ listeners: Object.keys(listeners).length, posted: posted.length }));
`)
	if got["listeners"] != float64(0) || got["posted"] != float64(0) {
		t.Errorf("top-level: got %v, want no listeners and no messages", got)
	}
}

// injectPreamble renders the preamble for an app-hosted frame whose viewer owns
// the artifact.
func injectPreamble(body, artifactID, appOrigin string, state map[string]string, origins originPolicy, widget, anonymous, versionView bool, assetManifest map[string]string, versionSeq ...int) string {
	var preview previewDocument
	if len(versionSeq) > 0 {
		preview.version = versionSeq[0]
	}
	return injectPreambleWithHostMode(body, artifactID, appOrigin, state, origins, widget, anonymous, versionView, true, assetManifest, false, false, "", preview)
}
