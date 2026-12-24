package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/messages"
)

// The agent workspace page is gone (Exh-xj41). Its addresses still exist,
// because bookmarks, Activity entries and links pasted into conversations do:
// GET /agent only translates them onto the artifact page's two conversation
// addresses (agent_redirect.go).
//
// Every case below is about the Location header and nothing else. The redirect
// deliberately holds no authority — it names an artifact, and the artifact page
// repeats the owner check — so what it must get exactly right is the address it
// hands on: one safe path segment, the one conversation parameter worth
// keeping, and none of the rest of the query.

// location asks for path and returns the redirect's target, requiring a
// redirect rather than a rendered page.
func redirectLocation(t *testing.T, ro *Router, path string) string {
	t.Helper()
	w := doJSON(t, ro, http.MethodGet, path, nil)
	require.Equal(t, http.StatusFound, w.Code, path)
	return w.Header().Get("Location")
}

func TestLegacyAgentRedirect(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Redirected", "body": "<h1>Redirected</h1>"})

	t.Run("bare is the build entry", func(t *testing.T) {
		// Bare /agent was the build form (nw-d1dd). The brief travels out of band
		// now, so the destination carries nothing.
		assert.Equal(t, "/new", redirectLocation(t, r, "/agent"))
		assert.Equal(t, "/new", redirectLocation(t, r, "/agent?brief=a+secret&credential=nope"),
			"the old page's query belongs to no page: it is dropped, not forwarded")
	})

	t.Run("an artifact is its own page", func(t *testing.T) {
		assert.Equal(t, "/artifacts/"+id, redirectLocation(t, r, "/agent?artifact="+id))
		assert.Equal(t, "/artifacts/"+id,
			redirectLocation(t, r, "/agent?artifact="+id+"&unknown=1&credential=secret"),
			"arbitrary query fields and credentials are stripped")
	})

	t.Run("a conversation becomes the canonical address", func(t *testing.T) {
		assert.Equal(t, "/artifacts/"+id+"?modify=1&conversation=sess-1",
			redirectLocation(t, r, "/agent?artifact="+id+"&conversation=sess-1"))
		assert.Equal(t, "/artifacts/"+id+"?modify=1&live=sess-1",
			redirectLocation(t, r, "/agent?artifact="+id+"&live=sess-1"))
	})

	t.Run("a live link wins, and the legacy name is only a fallback", func(t *testing.T) {
		assert.Equal(t, "/artifacts/"+id+"?modify=1&live=l",
			redirectLocation(t, r, "/agent?artifact="+id+"&conversation=c&live=l"))
		assert.Equal(t, "/artifacts/"+id+"?modify=1&conversation=c",
			redirectLocation(t, r, "/agent?artifact="+id+"&conversation=c&saved_session=s"),
			"the modern parameter is not overridden by the legacy one")
		assert.Equal(t, "/artifacts/"+id+"?modify=1&conversation=s",
			redirectLocation(t, r, "/agent?artifact="+id+"&saved_session=s"),
			"a stale bookmark still lands on the conversation it named")
		assert.Equal(t, "/artifacts/"+id+"?modify=1&live=l",
			redirectLocation(t, r, "/agent?artifact="+id+"&saved_session=s&live=l"))
	})

	t.Run("a malformed segment is refused, never repaired", func(t *testing.T) {
		for _, path := range []string{
			"/agent?artifact=" + url.QueryEscape("../../etc/passwd"),
			"/agent?artifact=" + url.QueryEscape("https://evil.example/x"),
			"/agent?artifact=" + url.QueryEscape("a/b"),
			"/agent?artifact=" + url.QueryEscape(".."),
			"/agent?artifact=" + url.QueryEscape("a b"),
			"/agent?artifact=" + id + "&live=" + url.QueryEscape("/elsewhere"),
			"/agent?artifact=" + id + "&conversation=" + url.QueryEscape("../x"),
			"/agent?artifact=" + id + "&saved_session=" + url.QueryEscape("x:y@z"),
		} {
			w := doJSON(t, r, http.MethodGet, path, nil)
			assert.Equal(t, http.StatusNotFound, w.Code, path)
			assert.Empty(t, w.Header().Get("Location"), path)
		}
	})

	t.Run("it is a page-group route, so it is session-gated", func(t *testing.T) {
		// On an instance with an identity provider the redirect is only reached
		// by somebody who is signed in: without a session the login gate answers
		// first, so an old URL cannot be used to probe which artifact ids exist.
		ro, _ := newIdentityTestRouter(t, &stubProvider{})
		w := doJSON(t, ro, http.MethodGet, "/agent?artifact="+id, nil)
		require.Equal(t, http.StatusFound, w.Code)
		assert.NotEqual(t, "/artifacts/"+id, w.Header().Get("Location"),
			"an anonymous visitor is sent to sign in, not to an artifact page")
	})
}

// A live link may only be observed when the server has confirmed the session
// belongs to this artifact and this owner. Everything else — an expired run, a
// fabricated id, another artifact's session — is a transcript name.
//
// This fixture has no session at all, so what is asserted here is the refusal
// half for all of those at once: the page never puts an unconfirmed id into
// data-modify-live-session, which is the only channel the shell trusts. The
// confirmed half needs a running pi sidecar and is
// TestModifyDeepLinkExposesAConfirmedLiveSession below.
func TestModifyDeepLinkExposesOnlyAServerConfirmedLiveSession(t *testing.T) {
	r := newTestRouter(t)
	r.cfg.Agent = &agent.Manager{}
	id := createArtifact(t, r, map[string]any{"title": "Live", "body": "<h1>Live</h1>"})

	page := getPage(t, r, "/artifacts/"+id+"?modify=1&live=nope")
	assert.NotContains(t, page, "data-modify-live-session",
		"an id the manager does not know is not a live session")
	assert.Contains(t, page, `id="modify-mode"`, "the owner still gets the conversation")

	// The raw live id is what the shell falls back to reading, and the page must
	// not have been confused into treating it as a session by rendering it as
	// one: nothing on the page claims a running conversation.
	assert.NotContains(t, page, "data-modify-history",
		"with an agent configured the shell is Modify's, not the read-only history shell")

	// A recipient gets no conversation chrome at all, whatever the query says.
	in := newGrantedInstance(t)
	in.ro.cfg.Agent = &agent.Manager{}
	recipient := in.get(t, "/artifacts/"+in.granted+"?modify=1&live=x&conversation=y", in.cookieTwo)
	require.Equal(t, http.StatusOK, recipient.Code)
	body := responseText(recipient)
	assert.NotContains(t, body, `id="modify-mode"`)
	assert.NotContains(t, body, "data-modify-live-session")
	assert.NotContains(t, body, "data-modify-history")
	assert.NotContains(t, body, `id="modify-conversation"`)
}

// The confirmed half: a session the manager knows, owned by this visitor, bound
// to this artifact, is handed to the shell as the live conversation. The same
// owner and the same manager is not enough — the session must belong to the
// artifact the link is about, or a link would observe somebody else's run.
func TestModifyDeepLinkExposesAConfirmedLiveSession(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	live := createArtifact(t, r, map[string]any{"title": "Live", "body": counterBody})
	other := createArtifact(t, r, map[string]any{"title": "Other", "body": counterBody})
	// A started session is resident in the manager without ever being prompted:
	// that is the state a live link finds its run in.
	session := startSessionFor(t, r, live)

	page := getPage(t, r, "/artifacts/"+live+"?modify=1&live="+session)
	assert.Contains(t, page, `data-modify-live-session="`+session+`"`,
		"the server confirmed the run, so the shell may watch it")

	// Same owner, same manager, different artifact: not this page's run.
	elsewhere := getPage(t, r, "/artifacts/"+other+"?modify=1&live="+session)
	assert.NotContains(t, elsewhere, "data-modify-live-session",
		"a session bound to another artifact is not a live conversation here")
	assert.Contains(t, elsewhere, `id="modify-mode"`, "the owner still gets the conversation")
}

// An explicit conversation link still opens its transcript on an instance with
// no agent: the record is stored, reading it starts nothing, and a bookmark that
// silently did nothing would be the wrong answer. Continue stays unavailable,
// and the bar keeps the source editor's pencil.
func TestTheHistoryShellIsAnOwnerOnlyReadOnAnInstanceWithNoAgent(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Readable", "body": "<h1>Readable</h1>"})

	plain := getPage(t, r, "/artifacts/"+id)
	assert.NotContains(t, plain, `id="modify-mode"`, "opening an artifact enters no conversation")
	assert.NotContains(t, plain, "data-modify-history")

	read := getPage(t, r, "/artifacts/"+id+"?conversation=sess-1")
	assert.Contains(t, read, `id="modify-mode"`)
	assert.Contains(t, read, `data-modify-history="true"`,
		"an explicit conversation link gets the read-only history shell")
	assert.Contains(t, read, `id="modify-conversation"`)
	assert.Contains(t, read, `id="modify-workspace"`)
	assert.Contains(t, read, `href="/settings#agent"`, "the missing-key advice points at Settings")
	// No agent means no pill: the bar keeps its pencil, and the conversation
	// carries no prompt box to send.
	assert.NotContains(t, read, `id="modify-pill"`)
	assert.Contains(t, read, `class="pip-btn pip-edit" href="/artifacts/`+id+`/edit"`,
		"the owner keeps the bar's source-edit pencil, the control Modify replaces")
}

// The two inference calls to action send a visitor to Settings → Agent
// (Exh-mwgn): setup is an account-level choice, and the artifact page has no
// business rendering a second copy of it.
func TestInferenceCallsToActionLeadToSettings(t *testing.T) {
	banner, err := renderPage(messages.EnglishUS, "inferenceBanner", nil)
	require.NoError(t, err)
	assert.Contains(t, banner, `id="ai-banner-action" href="/settings#agent"`)

	panel, err := renderPage(messages.EnglishUS, "aiSettingsPanel", aiSettingsView{Reason: "no_key"})
	require.NoError(t, err)
	assert.Contains(t, panel, `href="/settings#agent"`)
	assert.NotContains(t, panel, `id="ai-key"`,
		"Settings hosts the key controls; this panel only points at them")

	// And the artifact page carries the banner's link rather than a key prompt.
	r := newTestRouter(t)
	r.cfg.Agent = &agent.Manager{}
	id := createArtifact(t, r, map[string]any{"title": "AI door", "body": "<h1>AI</h1>"})
	page := getPage(t, r, "/artifacts/"+id+"?modify=1")
	assert.Contains(t, page, `id="ai-banner-action" href="/settings#agent"`)
	assert.NotContains(t, page, `id="key-modal"`, "the key dialog went to Settings with the page")
}
