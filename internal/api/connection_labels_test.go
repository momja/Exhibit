package api

import (
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func TestConnectionAccountNameFitsBeforeSignIn(t *testing.T) {
	for _, name := range []string{strings.Repeat("A", 100), strings.Repeat("日", 33)} {
		accounts := []connectionCard{{Connection: connectors.Connection{Name: name}}}
		for n := 2; n <= 12; n++ {
			label := suggestedAccountName(name, accounts)
			require.LessOrEqual(t, len(label), 100)
			require.True(t, utf8.ValidString(label))
			for _, a := range accounts {
				require.NotEqual(t, a.Name, label)
			}
			accounts = append(accounts, connectionCard{Connection: connectors.Connection{Name: label}})
		}
	}
}

func TestConnectionDuplicateNamesStayDistinctThroughReview(t *testing.T) {
	ro, id := newConnectionDirectory(t)
	enableCalendarConnections(ro)
	st := ro.cfg.Store.(*store.SQLiteStore)
	ctx := t.Context()
	saveCalendarAccount(t, ro, "one", "Work")
	saveCalendarAccount(t, ro, "two", "Work")
	saveCalendarAccount(t, ro, "custom", "Work (1)")
	_, err := st.RequestArtifactConnection(ctx, 1, id, "team-calendar", "Show meetings")
	require.NoError(t, err)
	get := func(path string) string {
		t.Helper()
		w := doJSON(t, ro, http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}
	suggestion := get("/partials/agent-connection-requests?artifact=" + id)
	directory := get("/connections")
	for _, label := range []string{"Work (1)", "Work (2)", "Work (3)"} {
		require.Contains(t, suggestion, `aria-label="Review `+label+`"`)
		require.Contains(t, directory, "Link to artifact using "+label)
	}
	path := "/connections?artifact=" + id + "&connection=two"
	require.Contains(t, get("/connections?connection=two"), "where to use <strong>Work (3)</strong>")
	require.Contains(t, get(path), "Link Work (3) to Team planner?")
	_, err = ro.cfg.Connections.Grant(ctx, 1, id, connectors.GrantRequest{ConnectionID: "two"})
	require.NoError(t, err)
	require.Contains(t, get(path), "Work (3) is linked")
	require.Contains(t, get("/connections?artifact="+id+"&connection=one"), "already uses <strong>Work (3)</strong>")
}

func TestConnectionReviewExplainsAnySiteToEachViewer(t *testing.T) {
	in := newGrantedInstance(t)
	owner := pickerAccount(t, in.ro, in.ownerOne)
	reader := pickerAccount(t, in.ro, in.ownerTwo)
	for _, anySite := range []bool{false, true} {
		require.NoError(t, in.ro.cfg.Store.UpdateArtifact(t.Context(), in.ownerOne, in.granted, map[string]any{"network_unrestricted": anySite}))
		for cookie, account := range map[*http.Cookie]string{in.cookieOne: owner.ID, in.cookieTwo: reader.ID} {
			w := in.get(t, "/connections?artifact="+in.granted+"&connection="+account, cookie)
			require.Equal(t, http.StatusOK, w.Code)
			html := w.Body.String()
			require.Equal(t, anySite, strings.Contains(html, "This artifact can contact any site."))
			require.Equal(t, !anySite, strings.Contains(html, "other approved sites"))
			if anySite {
				require.Less(t, strings.Index(html, "This artifact can contact any site."), strings.Index(html, "Where your data goes"))
			}
		}
	}
}
