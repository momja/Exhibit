package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Issue a real Pi credential and bypass every tool. Even clearing an existing
// decision, or bundling a decision with valid source, must fail atomically.
func TestPiCannotWriteArtifactPermissions(t *testing.T) {
	ro, credentials := newScopedTestRouter(t)
	grant, err := credentials.Issue(defaultOwnerID, "", "build")
	require.NoError(t, err)
	const base = "/api/artifacts"
	fields := append([]string{"network_allowlist", "network_unrestricted", "agent_state_private", "share_state_mode", "share_attribution", "relay_approved", "setup", "look"}, store.ApprovalColumns...)
	for _, key := range fields {
		value := any(true)
		if key == "network_allowlist" {
			value = []string{"https://unreviewed.example"}
		}
		w := doWithToken(t, ro, http.MethodPost, base, grant.Token(), map[string]any{"title": "No", "body": "No", key: value})
		require.Equal(t, http.StatusBadRequest, w.Code, key)
		require.Empty(t, grant.Scope().ArtifactID)
	}

	// The original Pi extension sent an empty array on every creation.
	w := doWithToken(t, ro, http.MethodPost, base, grant.Token(), map[string]any{
		"title": "Before", "body": "<p>Source</p>", "network_allowlist": []string{},
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := grant.Scope().ArtifactID
	require.NotEmpty(t, id)
	path := base + "/" + id
	owner := map[string]any{"network_allowlist": []string{"https://owner.example"}}
	for _, key := range store.ApprovalColumns {
		owner[key] = true
	}
	w = doJSON(t, ro, http.MethodPatch, path, owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	before, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	modify, err := credentials.Issue(defaultOwnerID, id, "browser")
	require.NoError(t, err)
	require.True(t, modify.Scope().Modify)
	for _, token := range []string{grant.Token(), modify.Token()} {
		for _, key := range fields {
			for _, value := range []any{true, false, nil, []string{}, []string{"https://unreviewed.example"}} {
				w = doWithToken(t, ro, http.MethodPatch, path, token, map[string]any{
					"title": "Replaced", "body": "Replaced", "expected_source_revision": before.SourceRevision, key: value,
				})
				require.Equal(t, http.StatusBadRequest, w.Code, "%s=%v", key, value)
			}
		}
	}
	after, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, before, after)
	// Normal source edits preserve the owner's approvals.
	w = doWithToken(t, ro, http.MethodPatch, path, grant.Token(), map[string]any{
		"body": "<p>Changed</p>", "expected_source_revision": before.SourceRevision,
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var result struct{ Artifact store.Artifact }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.Equal(t, before.NetworkAllowlist, result.Artifact.NetworkAllowlist)
	require.True(t, result.Artifact.ClipboardApproved)
	// The existing owner API can still revoke them.
	owner["network_allowlist"] = []string{}
	for _, key := range store.ApprovalColumns {
		owner[key] = false
	}
	w = doJSON(t, ro, http.MethodPatch, path, owner)
	require.Equal(t, http.StatusOK, w.Code)
	saved := getArtifactMetadata(t, ro, id)
	for key, value := range owner {
		if key == "network_allowlist" {
			require.Empty(t, saved[key])
		} else {
			require.Equal(t, value, saved[key], key)
		}
	}
}

func TestPiCreateRejectsAmbiguousPermissionFields(t *testing.T) {
	ro, credentials := newScopedTestRouter(t)
	grant, err := credentials.Issue(defaultOwnerID, "", "build")
	require.NoError(t, err)
	for _, fields := range []string{
		`"NETWORK_ALLOWLIST":["https://example.com"]`,
		`"network_allowlist":null`,
		`"network_allowlist":["https://example.com"],"network_\u0061llowlist":[]`,
		`"network_allowlist":[],"Network_Allowlist":["https://example.com"]`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/artifacts", strings.NewReader(`{"title":"No","body":"No",`+fields+`}`))
		req.Header.Set("Authorization", "Bearer "+grant.Token())
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, req)
		require.Equal(t, http.StatusBadRequest, w.Code, fields)
		require.Empty(t, grant.Scope().ArtifactID)
	}
}
