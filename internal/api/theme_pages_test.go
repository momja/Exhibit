package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assertThemedPage(t *testing.T, body, theme, page string) {
	t.Helper()
	assert.Contains(t, body, `<html lang="en-US" data-gallery-theme="`+theme+`">`, page)
	assert.Contains(t, body, `<link rel="stylesheet" href="`+assetURL("gallery/themes.css")+`">`, page)
	chrome := portableui.Chrome(theme)
	assert.Contains(t, body, `<meta name="theme-color" media="(prefers-color-scheme: light)" content="`+chrome.Light+`">`, page)
	assert.Contains(t, body, `<meta name="theme-color" media="(prefers-color-scheme: dark)" content="`+chrome.Dark+`">`, page)
}

func TestAdminPageWearsTheAdminsTheme(t *testing.T) {
	in := newAdminInstance(t)
	require.NoError(t, in.ro.cfg.Store.SetLibraryLook(context.Background(), store.OwnerID(in.admin.ID), store.LookGrove))
	w := in.do(t, http.MethodGet, "/admin/users", in.adminCookie, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assertThemedPage(t, w.Body.String(), store.LookGrove, "/admin/users")
}

func TestAgentConsentWearsTheOwnersTheme(t *testing.T) {
	in := newOAuthInstance(t)
	require.NoError(t, in.ro.cfg.Store.SetLibraryLook(context.Background(), store.OwnerID(in.ownerOne), store.LookKiln))
	_, challenge := pkcePair()
	q := in.authorizeQuery(in.clientID(t), challenge)
	req, err := http.NewRequest(http.MethodGet, in.srv.URL+"/oauth/authorize?"+q.Encode(), nil)
	require.NoError(t, err)
	req.AddCookie(in.cookieOne)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	page := readBody(t, resp)
	require.Equal(t, http.StatusOK, resp.StatusCode, page)
	assertThemedPage(t, page, store.LookKiln, "/oauth/authorize")
}
