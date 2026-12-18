package api

import (
	"net/http"
	"testing"

	"github.com/momja/Exhibit/internal/connectors"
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

func TestConnectionConsentShowsPartialSiteAccessBeforeAndAfterLink(t *testing.T) {
	in := newGrantedInstance(t)
	ctx := t.Context()
	const allowed, blocked = "https://read.example.test", "https://write.example.test"
	st := in.ro.cfg.Store.(*store.SQLiteStore)
	service := connectors.New(connectors.Config{
		Store: st, Box: in.ro.cfg.Secrets, VendorEnabled: true,
		Vendor: connectors.VendorConfig{SecretKey: "test", Providers: map[string]connectors.VendorProvider{
			"notes": {Name: "Notes", Toolkit: "notes", Origins: []string{allowed, blocked}},
		}},
	})
	in.ro.cfg.Connections = service
	require.NoError(t, st.SetOriginDecision(ctx, in.ownerOne, in.granted, allowed, store.DecisionAllow, "runtime"))
	for _, who := range []struct {
		id     string
		owner  int64
		cookie *http.Cookie
	}{{"mine", in.ownerOne, in.cookieOne}, {"shared", in.ownerTwo, in.cookieTwo}} {
		secret, err := in.ro.cfg.Secrets.Encrypt(`{"vendor_connection_id":"private-` + who.id + `"}`)
		require.NoError(t, err)
		record := &store.ConnectionRecord{
			ID: who.id, OwnerID: who.owner, Name: "My notes", Provider: "notes", Kind: "vendor", Engine: "nango",
			RecipeJSON:      `{"origins":["https://read.example.test","https://write.example.test"],"vendor_provider":"notes"}`,
			EncryptedSecret: secret,
		}
		require.NoError(t, st.CreateConnection(ctx, record, -1))
		get := func() string {
			t.Helper()
			w := in.get(t, "/connections?artifact="+in.granted+"&connection="+who.id, who.cookie)
			require.Equal(t, http.StatusOK, w.Code)
			return w.Body.String()
		}
		before := get()
		require.Contains(t, before, "Once linked, this artifact can use your account right away")
		require.Contains(t, before, "<code>"+allowed+"</code>")
		require.NotContains(t, before, "Required to use this account")
		require.NotContains(t, before, "Ask the owner to let this artifact contact the service")
		if who.owner == in.ownerOne {
			require.Contains(t, before, `name="origin" value="`+blocked+`"`)
			require.NotContains(t, before, `name="origin" value="`+allowed+`"`)
		} else {
			require.Contains(t, before, "Only the owner can allow")
			require.NotContains(t, before, `name="approve_origins"`)
		}
		_, err = service.Grant(ctx, who.owner, in.granted, connectors.GrantRequest{ConnectionID: who.id})
		require.NoError(t, err)
		after := get()
		require.Contains(t, after, "This artifact can already use your account")
		require.NotContains(t, after, "needs permission to use this account")
		require.NotContains(t, after, "Build with connection")
	}
}
