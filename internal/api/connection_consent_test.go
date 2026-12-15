package api

import (
	"net/http"
	"testing"

	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func TestConnectionConsentCommitsOnlyTheReviewedAccountSites(t *testing.T) {
	in := newGrantedInstance(t)
	ctx := t.Context()
	account := pickerAccount(t, in.ro, in.ownerOne)
	origin := account.Origins[0]
	const other = "https://other.example.test"
	st := in.ro.cfg.Store
	require.NoError(t, st.SetOriginDecision(ctx, in.ownerOne, in.granted, other, store.DecisionBlock, "runtime"))
	path := "/api/artifacts/" + in.granted + "/connections"
	approve := func(c *http.Cookie, id string, sites []string, want int) {
		t.Helper()
		w := doWithCookie(t, in.ro, http.MethodPost, path, c, map[string]any{"connection_id": id, "approve_origins": sites})
		require.Equal(t, want, w.Code, w.Body.String())
	}
	viewer := pickerAccount(t, in.ro, in.ownerTwo)
	approve(in.cookieTwo, viewer.ID, viewer.Origins, http.StatusNotFound)
	approve(in.cookieTwo, viewer.ID, nil, http.StatusCreated)
	approve(in.cookieOne, account.ID, []string{origin, other}, http.StatusBadRequest)
	approve(in.cookieOne, account.ID, []string{origin + "/file"}, http.StatusBadRequest)
	approve(in.cookieOne, account.ID, []string{origin, origin}, http.StatusBadRequest)
	require.NoError(t, in.ro.cfg.Connections.Revoke(ctx, in.ownerOne, account.ID))
	approve(in.cookieOne, account.ID, account.Origins, http.StatusNotFound)
	grants, err := in.ro.cfg.Connections.Grants(ctx, in.ownerOne, in.granted)
	require.NoError(t, err)
	require.Empty(t, grants)
	allowed, err := st.AllowedOrigins(ctx, in.ownerOne, in.granted)
	require.NoError(t, err)
	require.Empty(t, allowed)

	account = pickerAccount(t, in.ro, in.ownerOne)
	approve(in.cookieOne, account.ID, account.Origins, http.StatusCreated)
	allowed, err = st.AllowedOrigins(ctx, in.ownerOne, in.granted)
	require.NoError(t, err)
	require.Equal(t, account.Origins, allowed)
	decisions, err := st.ListOriginDecisions(ctx, in.ownerOne, in.granted)
	require.NoError(t, err)
	require.Len(t, decisions, 2)
	require.Equal(t, other, decisions[0].Origin)
	require.Equal(t, store.DecisionBlock, decisions[0].Decision)
	require.Equal(t, "connection-consent", decisions[1].Source)
}

func TestConnectionConsentCannotRelinkAnAccount(t *testing.T) {
	ro, id, account := newPersonalConnectionsFixture(t)
	ctx := t.Context()
	path := "/api/artifacts/" + id + "/connections"
	const site = "https://reading.example.test"
	require.NoError(t, ro.cfg.Store.DeleteOriginDecision(ctx, 1, id, site))
	consent := map[string]any{"connection_id": account, "approve_origins": []string{site}, "linked_only": true}
	w := doJSON(t, ro, http.MethodPost, path, consent)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	sites, err := ro.cfg.Store.AllowedOrigins(ctx, 1, id)
	require.NoError(t, err)
	require.Equal(t, []string{site}, sites)
	require.NoError(t, ro.cfg.Store.DeleteOriginDecision(ctx, 1, id, site))
	require.NoError(t, ro.cfg.Connections.Ungrant(ctx, 1, id, account))
	w = doJSON(t, ro, http.MethodPost, path, consent)
	require.Equal(t, http.StatusNotFound, w.Code)
	grants, err := ro.cfg.Connections.Grants(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	sites, err = ro.cfg.Store.AllowedOrigins(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, sites)
}
