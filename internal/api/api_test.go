package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/momja/Exhibit/internal/blob"
	"github.com/momja/Exhibit/internal/rendertoken"
	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestRouter(t *testing.T) *Router {
	t.Helper()
	ro, _ := newTestRouterWithBlobDir(t)
	return ro
}

// newTestRouterWithBlobDir is newTestRouter plus the directory its blob store
// writes into. The deletion tests (av-7jcq) need it: proving an artifact's
// bytes are gone means looking at the filesystem, and a test that only asks
// blob.Store again would pass against an implementation that merely stopped
// answering for a file it left in place.
func newTestRouterWithBlobDir(t *testing.T) (*Router, string) {
	t.Helper()
	ro, blobDir, _ := newTestRouterAt(t)
	return ro, blobDir
}

// Build the empty schema once for the API suite. Closing the only connection
// checkpoints the WAL before we read it. Each router opens its own copy with
// the usual SQLite settings, so even destructive requests stay isolated.
var emptyRouterDatabase = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "test-api-schema-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "empty.db")
	st, err := store.OpenSQLite(path)
	if err != nil {
		return nil, err
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// newTestRouterAt is newTestRouterWithBlobDir plus the path of the database
// file, for the tests that need a row the API can no longer produce — a
// conversation kept before the schema grew a column, say.
func newTestRouterAt(t *testing.T) (*Router, string, string) {
	t.Helper()

	schema, err := emptyRouterDatabase()
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "api.db")
	require.NoError(t, os.WriteFile(path, schema, 0600))

	st, err := store.OpenSQLite(path)
	require.NoError(t, err)
	t.Cleanup(func() { st.Close() })

	blobDir, err := os.MkdirTemp("", "test-blobs-*")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(blobDir) })

	bl, err := blob.NewFSStore(blobDir)
	require.NoError(t, err)

	box, err := secrets.Load("test-secret", "")
	require.NoError(t, err)

	return NewRouter(Config{
		Store: st,

		Blob:         bl,
		AppOrigin:    "http://app.test",
		RenderOrigin: "http://render.test",
		AuthToken:    "secret",
		Secrets:      box,
	}), blobDir, path
}

func authHeader() string { return "Bearer secret" }

// testPageCreds is what a single-user instance's page render produces: the
// static token, and not read-only. Unit tests that call a render*Page function
// directly need one; which credential a *request* actually earns is decided by
// Router.pageCredentials and pinned in pagecredential_test.go.
var testPageCreds = pageCredentials{Token: "tok"}

// testRenderURLs is the token-minting context a page render normally takes from
// the request (av-c5aq). Unit tests that call a render*Page function directly
// need one; the key is throwaway because those tests assert on markup, not on
// what the render surface will later accept.
func testRenderURLs(origin string) renderURLs {
	return renderURLs{
		origin: origin, signer: rendertoken.NewRandomSigner(),
		// The two principals are the same person everywhere but a grant
		// (av-awr4), and these tests are not about grants.
		ownerID: defaultOwnerID, viewerID: defaultOwnerID,
	}
}

func TestAuthMiddleware(t *testing.T) {
	r := newTestRouter(t)

	req := httptest.NewRequest("GET", "/api/artifacts", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	req = httptest.NewRequest("GET", "/api/artifacts", nil)
	req.Header.Set("Authorization", authHeader())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

// The token comparison is constant-time (crypto/subtle), so it cannot leak the
// shared prefix to an attacker timing requests. Timing is not testable here;
// what is testable is that the constant-time path still decides correctly for
// the cases a byte-wise compare would have short-circuited on — a shared
// prefix, a shared length, a longer guess (av-rgp1).
func TestAuthMiddlewareRejectsNearMissTokens(t *testing.T) {
	r := newTestRouter(t)

	for _, guess := range []string{
		"Bearer s",            // shares a prefix with "secret"
		"Bearer secres",       // same length, differs in the last byte
		"Bearer secretsecret", // right prefix, wrong length
		"secret",              // no scheme
		"Basic secret",        // wrong scheme
	} {
		req := httptest.NewRequest("GET", "/api/artifacts", nil)
		req.Header.Set("Authorization", guess)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "guess %q must not authenticate", guess)
	}
}

func TestIngestAndGet(t *testing.T) {
	r := newTestRouter(t)

	body := map[string]any{
		"title":             "Test Artifact",
		"body":              "<html><body><h1>Hello</h1></body></html>",
		"network_allowlist": []string{},
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/artifacts", bytes.NewReader(b))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)

	var resp map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.NotNil(t, resp["artifact"])
	art := resp["artifact"].(map[string]any)
	assert.Equal(t, "Test Artifact", art["title"])
	id := art["id"].(string)
	assert.NotEmpty(t, id)

	// GET the artifact
	req = httptest.NewRequest("GET", "/api/artifacts/"+id, nil)
	req.Header.Set("Authorization", authHeader())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var got store.Artifact
	require.NoError(t, json.NewDecoder(w.Body).Decode(&got))
	assert.Equal(t, id, got.ID)
	assert.Equal(t, "Test Artifact", got.Title)
}

func TestIngestScan(t *testing.T) {
	r := newTestRouter(t)

	// Ingest without network_allowlist → should return footprint without saving
	body := map[string]any{
		"title": "CDN Tool",
		"body":  `<html><head><script src="https://cdn.jsdelivr.net/npm/chart.js"></script></head><body></body></html>`,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/artifacts", bytes.NewReader(b))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)

	var resp map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	footprint := resp["network_footprint"].([]interface{})
	assert.Contains(t, footprint, "https://cdn.jsdelivr.net")
}

func TestPatchArtifact(t *testing.T) {
	r := newTestRouter(t)

	// Create artifact
	body := map[string]any{
		"title":             "Original",
		"body":              "<html><body>hi</body></html>",
		"network_allowlist": []string{},
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/artifacts", bytes.NewReader(b))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)

	var resp map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	id := resp["artifact"].(map[string]any)["id"].(string)

	// Patch
	patch := map[string]any{
		"title":             "Updated",
		"network_allowlist": []string{"https://example.com"},
	}
	pb, _ := json.Marshal(patch)
	req = httptest.NewRequest("PATCH", "/api/artifacts/"+id, bytes.NewReader(pb))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var updated updateArtifactResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&updated))
	require.NotNil(t, updated.Artifact)
	assert.Equal(t, "Updated", updated.Artifact.Title)
	assert.Equal(t, []string{"https://example.com"}, updated.Artifact.NetworkAllowlist)
	// No body changed, so the re-scan reports nothing to re-approve.
	assert.False(t, updated.FootprintChanged)
	assert.Empty(t, updated.NetworkFootprint)
}

func TestStateAPI(t *testing.T) {
	r := newTestRouter(t)

	// Create artifact
	body := map[string]any{"title": "S", "body": "<html></html>", "network_allowlist": []string{}}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/artifacts", bytes.NewReader(b))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
	var resp map[string]any
	json.NewDecoder(w.Body).Decode(&resp)
	id := resp["artifact"].(map[string]any)["id"].(string)

	// Set state
	stateBody := map[string]any{"key": "counter", "value": "42"}
	sb, _ := json.Marshal(stateBody)
	req = httptest.NewRequest("PUT", "/api/artifacts/"+id+"/state", bytes.NewReader(sb))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNoContent, w.Code)

	// Get state
	req = httptest.NewRequest("GET", "/api/artifacts/"+id+"/state", nil)
	req.Header.Set("Authorization", authHeader())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	var state map[string]string
	json.NewDecoder(w.Body).Decode(&state)
	assert.Equal(t, "42", state["counter"])
}

func TestShareCreate(t *testing.T) {
	r := newTestRouter(t)

	// Create artifact
	body := map[string]any{"title": "Share Test", "body": "<html></html>", "network_allowlist": []string{}}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/artifacts", bytes.NewReader(b))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var resp map[string]any
	json.NewDecoder(w.Body).Decode(&resp)
	id := resp["artifact"].(map[string]any)["id"].(string)

	// Create share
	shareBody := map[string]any{"artifact_id": id}
	sb, _ := json.Marshal(shareBody)
	req = httptest.NewRequest("POST", "/api/shares", bytes.NewReader(sb))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusCreated, w.Code)

	var shareResp map[string]any
	json.NewDecoder(w.Body).Decode(&shareResp)
	share := shareResp["share"].(map[string]any)
	assert.NotEmpty(t, share["id"])
	assert.Equal(t, id, share["artifact_id"])
	// A share has no lifetime of its own (av-8ipt): it is live until deleted,
	// so the resource says nothing about expiry.
	assert.NotContains(t, share, "expires_at")
	assert.NotContains(t, share, "public")
}

// av-8ipt: share expiry is gone, and a request that still asks for one is told
// so. Silently dropping the field would hand back a share that never expires
// while the caller believed otherwise — the same class of defect as a stored
// flag nothing enforces (av-20xv).
func TestShareCreateRejectsExpiresAt(t *testing.T) {
	r := newTestRouter(t)

	body := map[string]any{"title": "Expiry Test", "body": "<html></html>", "network_allowlist": []string{}}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/artifacts", bytes.NewReader(b))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var resp map[string]any
	json.NewDecoder(w.Body).Decode(&resp)
	id := resp["artifact"].(map[string]any)["id"].(string)

	// Any mention of the key is refused, whatever the value carried — one rule
	// with no sub-cases.
	for name, value := range map[string]any{
		"a timestamp": "2030-01-01T00:00:00Z",
		"null":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			sb, _ := json.Marshal(map[string]any{
				"artifact_id": id, "expires_at": value,
			})
			req := httptest.NewRequest("POST", "/api/shares", bytes.NewReader(sb))
			req.Header.Set("Authorization", authHeader())
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), "expires_at is no longer supported")
		})
	}
}

// av-20xv: the removed flag must be refused before any sharing mutation,
// including granting access and rotating a link somebody already holds.
func TestShareCreateRejectsPublic(t *testing.T) {
	for _, operation := range []string{"create link", "grant", "replace link"} {
		t.Run(operation, func(t *testing.T) {
			r := newTestRouter(t)
			id := seedShareableArtifact(t, r, "Public Flag Test")
			seedLocalAccount(t, r, "alice")
			body := map[string]any{"artifact_id": id}
			switch operation {
			case "grant":
				body["recipients"] = []string{"alice"}
			case "replace link":
				mintLink(t, r, id, false)
				body["replace"] = true
			}
			before := listShares(t, r, id)

			for name, value := range map[string]any{
				"true": true, "false": false, "null": nil,
				"string": "false", "number": 0,
				"object": map[string]any{}, "array": []any{},
			} {
				t.Run(name, func(t *testing.T) {
					body["public"] = value
					sb, err := json.Marshal(body)
					require.NoError(t, err)
					req := httptest.NewRequest("POST", "/api/shares", bytes.NewReader(sb))
					req.Header.Set("Authorization", authHeader())
					req.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					r.ServeHTTP(w, req)
					assert.Equal(t, http.StatusBadRequest, w.Code)
					assert.Contains(t, w.Body.String(), "public is no longer supported")
					assert.Equal(t, before, listShares(t, r, id),
						"refusing the flag must not create a link, grant access, or rotate a live link")
				})
			}
		})
	}
}

// av-lrae: an artifact has one anonymous link, enforced by a partial unique
// index. The second attempt is the schema doing its job, so the caller is told
// that — 409 — rather than handed a 500 reporting our own invariant as a
// fault. (The link is also what the UI turns into a toggle rather than a
// button that accumulates URLs nobody remembers.)
func TestShareCreateRefusesASecondPublicLink(t *testing.T) {
	r := newTestRouter(t)
	id := seedShareableArtifact(t, r, "One Link Test")

	mint := func() *httptest.ResponseRecorder {
		sb, _ := json.Marshal(map[string]any{"artifact_id": id})
		req := httptest.NewRequest("POST", "/api/shares", bytes.NewReader(sb))
		req.Header.Set("Authorization", authHeader())
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	require.Equal(t, http.StatusCreated, mint().Code)
	second := mint()
	assert.Equal(t, http.StatusConflict, second.Code)
	assert.Contains(t, second.Body.String(), "already has a public link")
}

// seedShareableArtifact ingests one artifact and returns its id.
func seedShareableArtifact(t *testing.T, r *Router, title string) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"title": title, "body": "<html></html>", "network_allowlist": []string{}})
	req := httptest.NewRequest("POST", "/api/artifacts", bytes.NewReader(b))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var resp map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	return resp["artifact"].(map[string]any)["id"].(string)
}

func testRenderStore(r *Router) store.RenderStore { return r.cfg.Store.(store.RenderStore) }
