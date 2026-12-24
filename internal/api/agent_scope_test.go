package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These cover the enforced half of av-e0yj. The agent's tools take no artifact
// id, which is what stops a model from being talked into naming one — but the
// guarantee must not rest on the extension staying honest. Every request the
// sidecar makes carries a per-session credential the API resolves to a scope,
// and everything outside that scope is refused here, before any handler runs.

// newScopedTestRouter returns a router with an agent credential registry
// attached, plus the registry so a test can issue grants the way a spawned
// session would.
func newScopedTestRouter(t *testing.T) (*Router, *agentscope.Registry) {
	t.Helper()
	r := newTestRouter(t)
	reg := agentscope.NewRegistry()
	r.cfg.AgentCredentials = reg
	return r, reg
}

func doWithToken(t *testing.T, r *Router, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// Acceptance criterion 1: a session bound to A cannot write to B, and the
// refusal is the server's. This is the request a prompt-injected model would
// produce if it could name a target at all.
func TestAgentCredentialCannotWriteAnotherArtifact(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	idA := createArtifact(t, r, map[string]any{"title": "A", "body": "<html><body>a</body></html>"})
	idB := createArtifact(t, r, map[string]any{"title": "B", "body": "<html><body>b</body></html>"})

	grant, err := reg.Issue(1, idA, "")
	require.NoError(t, err)
	tok := grant.Token()

	// Its own artifact: allowed.
	w := doWithToken(t, r, "PATCH", "/api/artifacts/"+idA, tok, map[string]any{"body": "<html><body>a2</body></html>", "expected_source_revision": contentRevisionForTest(t, r, idA)})
	require.Equal(t, http.StatusOK, w.Code)

	// Somebody else's: refused, and B is untouched.
	w = doWithToken(t, r, "PATCH", "/api/artifacts/"+idB, tok, map[string]any{"body": "<html><body>OWNED</body></html>"})
	assert.Equal(t, http.StatusForbidden, w.Code)

	w = doJSON(t, r, "GET", "/api/artifacts/"+idB+"?body=true", nil)
	require.Equal(t, http.StatusOK, w.Code)
	var stored struct {
		Body string `json:"body"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &stored))
	assert.Equal(t, "<html><body>b</body></html>", stored.Body)
}

// An agent session rewrites its artifact's body but does not decide whose
// state rows a recipient writes: share_state_mode is a sharing-policy answer
// reserved for the owner, like shares and origin decisions. The refusal is on
// the key's presence, whatever its value — and nothing is persisted.
func TestAgentCredentialCannotChangeShareStateMode(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	id := createArtifact(t, r, map[string]any{"title": "A", "body": "<html><body>a</body></html>"})
	grant, err := reg.Issue(1, id, "")
	require.NoError(t, err)

	w := doWithToken(t, r, "PATCH", "/api/artifacts/"+id, grant.Token(),
		map[string]any{"share_state_mode": "shared", "title": "Owned"})
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Untouched: the mode still holds its default and the smuggled title
	// with it — the refusal happens before anything reaches the store.
	w = doJSON(t, r, "GET", "/api/artifacts/"+id, nil)
	require.Equal(t, http.StatusOK, w.Code)
	var got struct {
		Title          string `json:"title"`
		ShareStateMode string `json:"share_state_mode"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "A", got.Title)
	assert.Equal(t, "own", got.ShareStateMode)
}

// Acceptance criterion 2: reads are scoped the same way. Reading another
// artifact is how a hostile body would get its neighbours into the model's
// context — and from there to the configured provider.
func TestAgentCredentialCannotReadAnotherArtifact(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	idA := createArtifact(t, r, map[string]any{"title": "A", "body": "<html><body>a</body></html>"})
	idB := createArtifact(t, r, map[string]any{"title": "B", "body": "<html><body>secret</body></html>"})

	grant, err := reg.Issue(1, idA, "")
	require.NoError(t, err)

	w := doWithToken(t, r, "GET", "/api/artifacts/"+idA+"?body=true", grant.Token(), nil)
	require.Equal(t, http.StatusOK, w.Code)

	w = doWithToken(t, r, "GET", "/api/artifacts/"+idB+"?body=true", grant.Token(), nil)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.NotContains(t, w.Body.String(), "secret")
}

// The credential is not a general API token. Everything a session has no
// business touching — the user's provider key above all — is refused by the
// same deny-by-default check, so adding a route never silently widens it.
func TestAgentCredentialReachesNothingButItsArtifact(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	id := createArtifact(t, r, map[string]any{"title": "A", "body": "<html><body>a</body></html>"})
	other := createArtifact(t, r, map[string]any{"title": "B", "body": "<html><body>b</body></html>"})
	grant, err := reg.Issue(1, id, "")
	require.NoError(t, err)
	tok := grant.Token()

	refused := []struct{ method, path string }{
		{"GET", "/api/agent/key"},                             // the BYO provider key
		{"PUT", "/api/agent/key"},                             //
		{"DELETE", "/api/artifacts/" + id},                    // deleting its own artifact
		{"POST", "/api/artifacts"},                            // a second artifact (already bound)
		{"GET", "/api/artifacts"},                             // enumerating the library
		{"POST", "/api/shares"},                               // minting a public link
		{"GET", "/api/tags"},                                  //
		{"POST", "/api/artifacts/" + id + "/refetch"},         // re-fetching from source
		{"GET", "/api/artifacts/" + id + "/preview"},          // app-only preview authority
		{"GET", "/api/artifacts/" + id + "/transcripts"},      // other sessions' conversations
		{"POST", "/api/artifacts/" + id + "/tags/1"},          // library organisation
		{"POST", "/api/artifacts/" + id + "/widget/generate"}, // an agent spawning an agent
		{"POST", "/api/artifacts/" + id + "/themes/update"},   // an agent spawning an agent
		// The sub-resources this session's own tools use are its business on
		// its OWN artifact only — never on a neighbour's.
		{"GET", "/api/artifacts/" + other + "/state"},
		{"PUT", "/api/artifacts/" + other + "/state"},
		{"DELETE", "/api/artifacts/" + other + "/state"},
		{"GET", "/api/artifacts/" + other + "/widget"},
		{"PUT", "/api/artifacts/" + other + "/widget"},
		{"GET", "/api/artifacts/" + other + "/assets"},
		// Reading its own assets is a tool it has (below); deleting one is not.
		// That is the owner's escape hatch for a payload whose feature they
		// edited away, decided on grounds the model cannot see (av-20fk).
		{"DELETE", "/api/artifacts/" + id + "/assets/anything"},
	}

	for _, c := range refused {
		w := doWithToken(t, r, c.method, c.path, tok, map[string]any{})
		assert.Equalf(t, http.StatusForbidden, w.Code, "%s %s should be refused", c.method, c.path)
	}
}

// The counterpart: the state and widget routes the agent's own tools call
// (av-lvi1, av-fafu) do reach the session's own artifact. Those tools shipped
// after av-e0yj was written, and a scope that refused them would break them
// silently — the extension would 403 at runtime with no test noticing. They
// are allowlisted by name in agentSubResources, one entry per shipped tool.
func TestAgentCredentialReachesItsOwnArtifactSubResources(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	id := createArtifact(t, r, map[string]any{"title": "A", "body": "<html><body>a</body></html>"})
	grant, err := reg.Issue(1, id, "")
	require.NoError(t, err)
	tok := grant.Token()

	w := doWithToken(t, r, "PUT", "/api/artifacts/"+id+"/state", tok,
		map[string]any{"key": "count", "value": "7"})
	require.Equal(t, http.StatusNoContent, w.Code)

	w = doWithToken(t, r, "GET", "/api/artifacts/"+id+"/state", tok, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "count")

	w = doWithToken(t, r, "PUT", "/api/artifacts/"+id+"/widget", tok,
		map[string]any{"body": "<html><body>tile</body></html>", "expected_widget_revision": widgetSnapshot(t, r, id).WidgetRevision})
	require.Equal(t, http.StatusOK, w.Code)

	w = doWithToken(t, r, "GET", "/api/artifacts/"+id+"/widget", tok, nil)
	assert.Equal(t, http.StatusOK, w.Code)

	// The asset summary the extension puts in front of the model (av-20fk):
	// without it the agent reads a bare fetch literal in the body and "fixes"
	// an origin that is in fact served from a stored copy. Metadata only —
	// this route never returns bytes, so the grant cannot put a vendored
	// payload into a context window.
	w = doWithToken(t, r, "GET", "/api/artifacts/"+id+"/assets", tok, nil)
	assert.Equal(t, http.StatusOK, w.Code)
}

// A create-mode session may create exactly one artifact. The create binds the
// credential — from the row the handler wrote, not from anything the model
// said — and the second create is refused, so a session cannot walk itself
// across the library one new artifact at a time.
func TestAgentCredentialBindsOnFirstCreate(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	grant, err := reg.Issue(1, "", "")
	require.NoError(t, err)
	tok := grant.Token()
	require.Empty(t, grant.Scope().ArtifactID)

	w := doWithToken(t, r, "POST", "/api/artifacts", tok, map[string]any{
		"title": "Made by the agent", "body": "<html><body>hi</body></html>",
	})
	require.Equal(t, http.StatusCreated, w.Code)
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.NotEmpty(t, created.Artifact.ID)
	assert.Equal(t, created.Artifact.ID, grant.Scope().ArtifactID)

	// Bound now: it can edit what it made...
	w = doWithToken(t, r, "PATCH", "/api/artifacts/"+created.Artifact.ID, tok,
		map[string]any{"body": "<html><body>v2</body></html>", "expected_source_revision": contentRevisionForTest(t, r, created.Artifact.ID)})
	assert.Equal(t, http.StatusOK, w.Code)

	// ...and cannot create another.
	w = doWithToken(t, r, "POST", "/api/artifacts", tok, map[string]any{
		"title": "And another", "body": "<html><body>hi</body></html>",
	})
	assert.Equal(t, http.StatusForbidden, w.Code)
}

// An unbound session cannot reach into the library while it waits to bind.
func TestUnboundAgentCredentialCannotTouchExistingArtifacts(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	id := createArtifact(t, r, map[string]any{"title": "Existing", "body": "<html><body>x</body></html>"})
	grant, err := reg.Issue(1, "", "")
	require.NoError(t, err)

	w := doWithToken(t, r, "GET", "/api/artifacts/"+id, grant.Token(), nil)
	assert.Equal(t, http.StatusForbidden, w.Code)
	w = doWithToken(t, r, "PATCH", "/api/artifacts/"+id, grant.Token(), map[string]any{"body": "<html>x</html>"})
	assert.Equal(t, http.StatusForbidden, w.Code)
}

// A revoked credential — the session ended — authenticates as nothing at all.
func TestRevokedAgentCredentialIsUnauthorized(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	id := createArtifact(t, r, map[string]any{"title": "A", "body": "<html><body>a</body></html>"})
	grant, err := reg.Issue(1, id, "")
	require.NoError(t, err)

	w := doWithToken(t, r, "GET", "/api/artifacts/"+id, grant.Token(), nil)
	require.Equal(t, http.StatusOK, w.Code)

	reg.Revoke(grant)
	w = doWithToken(t, r, "GET", "/api/artifacts/"+id, grant.Token(), nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// The scope is matched against the decoded path segment, so an id dressed up
// with percent-escapes or path traversal cannot masquerade as the session's
// own artifact.
func TestAgentScopeAllowsRejectsPathTricks(t *testing.T) {
	scope := agentscope.Scope{OwnerID: 1, ArtifactID: "abc"}

	allowed := []struct{ method, path string }{
		{"GET", "/api/artifacts/abc"},
		{"PATCH", "/api/artifacts/abc"},
	}
	for _, c := range allowed {
		assert.Truef(t, agentScopeAllows(scope, c.method, c.path), "%s %s", c.method, c.path)
	}

	allowed = []struct{ method, path string }{
		{"GET", "/api/artifacts/abc/state"},
		{"PUT", "/api/artifacts/abc/state"},
		{"DELETE", "/api/artifacts/abc/state"},
		{"GET", "/api/artifacts/abc/widget"},
		{"PUT", "/api/artifacts/abc/widget"},
		{"DELETE", "/api/artifacts/abc/widget"},
		{"GET", "/api/artifacts/abc/assets"},
	}
	for _, c := range allowed {
		assert.Truef(t, agentScopeAllows(scope, c.method, c.path), "%s %s", c.method, c.path)
	}

	refused := []struct{ method, path string }{
		{"GET", "/api/artifacts/abd"},
		{"GET", "/api/artifacts/abd/state"},
		{"POST", "/api/artifacts/abc/state"},
		{"POST", "/api/artifacts/abc/state/import"},
		// The change stream is for an open page (Exh-1axc); a session that
		// holds a long-lived stream would outlive its own revocation checks.
		{"GET", "/api/artifacts/abc/state/events"},
		{"POST", "/api/artifacts/abc/assets/import"},
		{"DELETE", "/api/artifacts/abc/assets/xyz"},
		{"GET", "/api/artifacts/abc/transcripts"},
		{"POST", "/api/artifacts/abc/widget/generate"},
		{"POST", "/api/artifacts/abc/themes/update"},
		{"POST", "/api/artifacts/abc/tags/1"},
		{"GET", "/api/artifacts/abc%2F..%2Fxyz"},
		{"GET", "/api/artifacts/%61%62%64"}, // "abd", escaped
		{"DELETE", "/api/artifacts/abc"},
		{"POST", "/api/artifacts"}, // bound session: no more creates
		{"GET", "/api/artifactsabc"},
		{"GET", "/api/agent/key"},
		{"GET", "/"},
	}
	for _, c := range refused {
		assert.Falsef(t, agentScopeAllows(scope, c.method, c.path), "%s %s", c.method, c.path)
	}

	// Escaped or not, the session's own id resolves to the same artifact.
	assert.True(t, agentScopeAllows(scope, "GET", "/api/artifacts/%61%62%63"))
}

// TestPercentEncodedArtifactIDResolvesConsistently is the integration-level
// counterpart to the %61%62%63 case above: agentScopeAllows deciding an
// escaped id is authorized is only half the story if the handler that runs
// next resolves a *different* id. chi routes off the request's raw
// (percent-encoded) path, so chi.URLParam returns the still-encoded segment;
// urlParamID decodes it so the store lookup agrees with what the scope check
// already approved.
func TestPercentEncodedArtifactIDResolvesConsistently(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	id := createArtifact(t, r, map[string]any{"title": "A", "body": "<html><body>a</body></html>"})
	grant, err := reg.Issue(1, id, "")
	require.NoError(t, err)

	var encoded strings.Builder
	for i := 0; i < len(id); i++ {
		fmt.Fprintf(&encoded, "%%%02X", id[i])
	}

	w := doWithToken(t, r, http.MethodGet, "/api/artifacts/"+encoded.String(), grant.Token(), nil)
	require.Equal(t, http.StatusOK, w.Code,
		"a percent-encoded id that decodes to the granted artifact must resolve, not 404: %s", w.Body.String())

	var got map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&got))
	assert.Equal(t, id, got["id"])
}

// The owner's body read carries the source footprint the edit page
// needs after a landed-but-unanswered source save, so the review
// can be rebuilt without probing rendered markup. Every other
// reader — a transient or saved agent grant, a public visitor, a
// metadata-only read — gets no footprint, and an empty footprint
// still arrives as an (empty) list for the owner.
func TestOwnerBodyReadReturnsFootprintAgentReadDoesNot(t *testing.T) {
	r, reg := newScopedTestRouter(t)

	id := createArtifact(t, r, map[string]any{"title": "Footprint", "body": `<html><head><script src="https://cdn.example.com/x.js"></script></head><body>hi</body></html>`})

	w := doJSON(t, r, "GET", "/api/artifacts/"+id+"?body=true", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var owner struct {
		NetworkFootprint []string `json:"network_footprint"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &owner))
	assert.Contains(t, owner.NetworkFootprint, "https://cdn.example.com")

	grant, err := reg.Issue(1, id, "")
	require.NoError(t, err)
	w = doWithToken(t, r, "GET", "/api/artifacts/"+id+"?body=true", grant.Token(), nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var agent map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &agent))
	_, hasFootprint := agent["network_footprint"]
	assert.False(t, hasFootprint, "an agent grant reading its artifact gets no footprint")
	assert.Contains(t, agent["body"], "cdn.example.com", "the agent still reads its own body")

	// A saved (persisted) agent credential resolves to the same kind.
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	saved := issueAgentGrant(t, r, "Footprint reader")
	w = doWithToken(t, r, "GET", "/api/artifacts/"+id+"?body=true", saved.Token, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var savedAgent map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &savedAgent))
	_, hasFootprint = savedAgent["network_footprint"]
	assert.False(t, hasFootprint, "a saved agent reading its artifact gets no footprint")
	assert.Contains(t, savedAgent["body"], "cdn.example.com")

	// A metadata-only read carries neither body nor footprint.
	w = doJSON(t, r, "GET", "/api/artifacts/"+id, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var meta map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &meta))
	_, hasFootprint = meta["network_footprint"]
	assert.False(t, hasFootprint, "a metadata-only read gets no footprint")

	// A public visitor reading the published artifact gets no footprint.
	r.cfg.Public = PublicMode{Enabled: true, OwnerID: defaultOwnerID}
	w = anon(t, r, "GET", "/api/artifacts/"+id+"?body=true", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var visitor map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &visitor))
	_, hasFootprint = visitor["network_footprint"]
	assert.False(t, hasFootprint, "a public visitor gets no footprint")

	// An owner read of a source with no outside origins still carries
	// the footprint, as an empty list.
	plain := createArtifact(t, r, map[string]any{"title": "Plain", "body": "<html><body>plain</body></html>"})
	w = doJSON(t, r, "GET", "/api/artifacts/"+plain+"?body=true", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var empty struct {
		NetworkFootprint []string `json:"network_footprint"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &empty))
	assert.NotNil(t, empty.NetworkFootprint, "an empty footprint is present, not omitted")
	assert.Empty(t, empty.NetworkFootprint)
}
