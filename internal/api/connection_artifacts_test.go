package api

import (
	"fmt"
	"html"
	"net/http"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func pickerAccount(t *testing.T, ro *Router, viewer int64) *connectors.Connection {
	t.Helper()
	account, err := ro.cfg.Connections.Create(t.Context(), viewer, connectors.CreateRequest{
		Name: "Reading list", Recipe: "bearer", Origin: "https://reading.example.test", Secret: "private-picker-secret",
	}, connectors.UnlimitedLimits())
	require.NoError(t, err)
	return account
}

func TestConnectionArtifactsViewerScope(t *testing.T) {
	in := newGrantedInstance(t)
	account := pickerAccount(t, in.ro, in.ownerTwo)
	path := "/partials/connection-artifacts?connection=" + account.ID
	for _, c := range []*http.Cookie{in.cookieTwo, in.cookieOne} {
		w := in.get(t, path, c)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		body := w.Body.String()
		require.NotContains(t, body, "private-picker-secret")
		if c == in.cookieOne {
			require.Equal(t, http.StatusNotFound, w.Code)
			require.NotContains(t, body, in.granted)
			continue
		}
		require.Equal(t, http.StatusOK, w.Code, body)
		require.Contains(t, body, "Shared by one@example.test")
		for _, id := range []string{in.artifactTwo, in.granted} {
			require.Contains(t, body, "/connections?artifact="+id+"&amp;connection="+account.ID+"#connection-access")
		}
	}
	ctx := t.Context()
	review := in.get(t, "/connections?artifact="+in.granted+"&connection="+account.ID, in.cookieTwo)
	require.Equal(t, http.StatusOK, review.Code)
	require.Contains(t, review.Body.String(), "Shared by one@example.test")
	require.NotContains(t, review.Body.String(), "approve_origins")
	require.NotContains(t, review.Body.String(), "modify=1")
	grants, err := in.ro.cfg.Connections.Grants(ctx, in.ownerTwo, in.granted)
	require.NoError(t, err)
	require.Empty(t, grants)

	require.NoError(t, in.ro.cfg.Store.DeleteGrant(ctx, in.ownerOne, in.granted, in.ownerTwo))
	body := in.get(t, path, in.cookieTwo).Body.String()
	require.NotContains(t, body, in.granted)
	require.NotContains(t, body, ownerOneTitle)
	require.Contains(t, body, in.artifactTwo)
	require.NoError(t, in.ro.cfg.Connections.Revoke(ctx, in.ownerTwo, account.ID))
	require.Equal(t, http.StatusNotFound, in.get(t, path, in.cookieTwo).Code)
}

func TestConnectionArtifactsSearchAndPaging(t *testing.T) {
	in := newGrantedInstance(t)
	account := pickerAccount(t, in.ro, in.ownerTwo)
	path := "/partials/connection-artifacts?connection=" + account.ID
	seedSharedGallery(t, in, connectionArtifactPageSize+1)
	first := in.get(t, path+"&q=shared+cha", in.cookieTwo)
	require.Equal(t, http.StatusOK, first.Code)
	body := first.Body.String()
	require.Equal(t, connectionArtifactPageSize, strings.Count(body, "#connection-access"))
	require.Contains(t, body, fmt.Sprintf("Shared chart %03d", connectionArtifactPageSize))
	require.NotContains(t, body, "Shared chart 000")
	next := fmt.Sprintf("%s&offset=%d&q=shared+cha", path, connectionArtifactPageSize)
	require.Contains(t, html.UnescapeString(body), next)
	last := in.get(t, next, in.cookieTwo).Body.String()
	require.Equal(t, 1, strings.Count(last, "#connection-access"))
	require.Contains(t, last, "Shared chart 000")
	require.NotContains(t, last, "Show more")
	require.Contains(t, in.get(t, path+"&q=missing", in.cookieTwo).Body.String(), "No matches")
	for _, offset := range []string{"-1", "bad", "9223372036854775807"} {
		require.Equal(t, http.StatusBadRequest, in.get(t, path+"&offset="+offset, in.cookieTwo).Code)
	}
}

func enablePickerAccount(t *testing.T, ro *Router) *connectors.Connection {
	t.Helper()
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets})
	return pickerAccount(t, ro, defaultOwnerID)
}

func TestConnectionArtifactsEmptyAndDisabled(t *testing.T) {
	ro := newTestRouter(t)
	account := enablePickerAccount(t, ro)
	path := "/partials/connection-artifacts?connection=" + account.ID
	w := doJSON(t, ro, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "No artifacts yet")
	require.Contains(t, w.Body.String(), `href="/new"`)
	ro.cfg.Relay.Enabled = false
	require.Equal(t, http.StatusNotFound, doJSON(t, ro, http.MethodGet, path, nil).Code)
}
