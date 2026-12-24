package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

const testVerifier = "abcABC0123456789012345678901234567890123456789"

func mobileRequest(ro *Router) url.Values {
	hash := sha256.Sum256([]byte(testVerifier))
	return url.Values{
		"client_id": {mobileClient}, "redirect_uri": {mobileCallback}, "response_type": {"code"},
		"resource": {ro.cfg.AppOrigin + mobileRoot}, "issuer": {ro.cfg.AppOrigin}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}, "state": {strings.Repeat("A", 43)}, "device": {"iPhone"}}
}

func consentForm(t *testing.T, body string) url.Values {
	t.Helper()
	fields := url.Values{"decision": {"allow"}}
	for _, field := range []string{"proof", "expires", "request"} {
		match := regexp.MustCompile(`name="` + field + `" value="([^"]+)"`).FindStringSubmatch(body)
		require.Len(t, match, 2, field)
		fields.Set(field, html.UnescapeString(match[1]))
	}
	return fields
}

func TestMobileConsentAndRevocation(t *testing.T) {
	in := newTwoOwnerInstance(t)
	ro := in.ro
	require.Empty(t, ro.cfg.MCPURL)
	q := mobileRequest(ro)
	w := in.get(t, mobileConsentPath+"?"+q.Encode(), in.cookieTwo)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "two@example.test")
	require.Contains(t, w.Body.String(), "<bdi>"+ro.cfg.AppOrigin+"</bdi>")
	require.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	require.Equal(t, "origin", w.Header().Get("Referrer-Policy"))
	form := consentForm(t, w.Body.String())
	submit := func(origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", mobileConsentPath, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.AddCookie(in.cookieTwo)
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, 403, submit(ro.cfg.RenderOrigin).Code)
	form.Set("request", q.Encode()+"&device=iPad")
	require.Equal(t, 403, submit(ro.cfg.AppOrigin).Code)
	form.Set("request", q.Encode())
	exchange := func(verifier string) map[string]string {
		redirect := submit(ro.cfg.AppOrigin)
		require.Equal(t, 303, redirect.Code)
		callback, err := url.Parse(redirect.Header().Get("Location"))
		require.NoError(t, err)
		require.Equal(t, mobileCallback, strings.Split(callback.String(), "?")[0])
		require.Equal(t, q.Get("state"), callback.Query().Get("state"))
		require.Equal(t, ro.cfg.AppOrigin, callback.Query().Get("iss"))
		return map[string]string{"grant_type": "authorization_code", "code": callback.Query().Get("code"),
			"client_id": mobileClient, "issuer": ro.cfg.AppOrigin, "resource": ro.cfg.AppOrigin + mobileRoot,
			"redirect_uri": mobileCallback, "code_verifier": verifier}
	}
	redeem := func(req map[string]string) *httptest.ResponseRecorder {
		return doWithCookie(t, ro, "POST", mobileRoot+"/token", nil, req)
	}
	bad := exchange(testVerifier + "x")
	require.Equal(t, 401, redeem(bad).Code)
	bad["code_verifier"] = testVerifier
	require.Equal(t, 401, redeem(bad).Code)
	req := exchange(testVerifier)
	w = redeem(req)
	require.Equal(t, 200, w.Code)
	var g store.MobileGrant
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &g))
	require.Equal(t, 401, redeem(req).Code)
	library := func(token string) *httptest.ResponseRecorder {
		return doWithToken(t, ro, "GET", mobileRoot+"/library", token, nil)
	}
	require.Equal(t, 403, library(g.Widget.Access).Code)
	require.Equal(t, 401, library(ro.cfg.AuthToken).Code)
	require.Equal(t, 401, in.get(t, mobileRoot+"/library", in.cookieTwo).Code)
	w = library(g.App.Access)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), ownerTwoTitle)
	require.NotContains(t, w.Body.String(), ownerOneTitle)
	require.NotContains(t, w.Body.String(), ownerTwoState)
	for _, path := range []string{"/", "/api/artifacts", "/api/devices", "/api/agent-grants", "/settings"} {
		request := httptest.NewRequest("GET", path, nil)
		request.AddCookie(in.cookieTwo)
		request.Header.Set("Authorization", "Bearer "+g.App.Access)
		w = httptest.NewRecorder()
		ro.ServeHTTP(w, request)
		require.Equal(t, 403, w.Code, path)
	}
	require.Contains(t, in.get(t, "/api/devices", in.cookieTwo).Body.String(), g.Device.ID)
	request := httptest.NewRequest("DELETE", "/api/devices/"+g.Device.ID, nil)
	request.AddCookie(in.cookieTwo)
	request.Header.Set("Origin", ro.cfg.AppOrigin)
	w = httptest.NewRecorder()
	ro.ServeHTTP(w, request)
	require.Equal(t, 204, w.Code)
	require.Equal(t, 401, library(g.App.Access).Code)
	_, err := ro.cfg.Store.RefreshMobile(context.Background(), ro.cfg.AppOrigin, g.Widget.Refresh, false)
	require.ErrorIs(t, err, store.ErrMobileDenied)
}

// An installed app from before the rename keeps its client ID and callback. The
// two belong together, and a code goes only to the pair it was issued to
// (Exh-i55c).
func TestMobileAcceptsTheAppFromBeforeTheRename(t *testing.T) {
	in := newTwoOwnerInstance(t)
	ro := in.ro
	type app struct{ client, callback string }
	old := app{"com.momja.Exhibit", "com.momja.exhibit:/authorize"}
	current := app{"com.momja.Jigsmith", "com.momja.jigsmith:/authorize"}
	mixed := []app{{old.client, current.callback}, {current.client, old.callback}}
	query := func(a app) url.Values {
		q := mobileRequest(ro)
		q.Set("client_id", a.client)
		q.Set("redirect_uri", a.callback)
		return q
	}
	authorize := func(a app) string {
		page := in.get(t, mobileConsentPath+"?"+query(a).Encode(), in.cookieTwo)
		require.Equal(t, 200, page.Code, a.client)
		req := httptest.NewRequest("POST", mobileConsentPath, strings.NewReader(consentForm(t, page.Body.String()).Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", ro.cfg.AppOrigin)
		req.AddCookie(in.cookieTwo)
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, req)
		require.Equal(t, 303, w.Code)
		redirect := w.Header().Get("Location")
		require.True(t, strings.HasPrefix(redirect, a.callback+"?"), redirect)
		callback, err := url.Parse(redirect)
		require.NoError(t, err)
		return callback.Query().Get("code")
	}
	token := func(a app, fields map[string]string) *httptest.ResponseRecorder {
		fields["client_id"], fields["issuer"], fields["resource"] = a.client, ro.cfg.AppOrigin, ro.cfg.AppOrigin+mobileRoot
		return doWithCookie(t, ro, "POST", mobileRoot+"/token", nil, fields)
	}
	redeem := func(code string, a app) *httptest.ResponseRecorder {
		return token(a, map[string]string{"grant_type": "authorization_code", "code": code, "redirect_uri": a.callback, "code_verifier": testVerifier})
	}

	for _, pair := range mixed {
		require.Equal(t, 400, in.get(t, mobileConsentPath+"?"+query(pair).Encode(), in.cookieTwo).Code, pair)
		require.Equal(t, 401, redeem(authorize(old), pair).Code, pair)
	}
	require.Equal(t, 401, redeem(authorize(old), current).Code, "a code issued to the old app")
	require.Equal(t, 401, redeem(authorize(current), old).Code, "a code issued to the new app")

	w := redeem(authorize(old), old)
	require.Equal(t, 200, w.Code, w.Body.String())
	var grant store.MobileGrant
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &grant))
	for _, refresh := range []string{grant.App.Refresh, grant.Widget.Refresh} {
		w = token(old, map[string]string{"grant_type": "refresh_token", "refresh_token": refresh})
		require.Equal(t, 200, w.Code, w.Body.String())
	}
}

func TestMobileRequestBinding(t *testing.T) {
	in := newTwoOwnerInstance(t)
	for _, k := range []string{"client_id", "response_type", "redirect_uri", "resource", "issuer", "code_challenge_method", "state", "code_challenge", "device"} {
		q := mobileRequest(in.ro)
		q.Set(k, "unexpected")
		require.Equal(t, 400, in.get(t, mobileConsentPath+"?"+q.Encode(), in.cookieTwo).Code, k)
	}
	require.Equal(t, 302, in.get(t, mobileConsentPath, nil).Code)
	ro, _ := newLoginTestRouter(t, nil, nil, func(c *Config) {
		c.Clerk = hostedLoginStub{}
		c.ClerkPublishableKey = "pk_test_example"
		c.ClerkFrontendAPI = "https://example.clerk.accounts.dev"
	})
	request := httptest.NewRequest("GET", mobileConsentPath+"?"+mobileRequest(ro).Encode(), nil)
	request.Header.Set("Test-Clerk-Subject", "clerk:user_test")
	w := httptest.NewRecorder()
	ro.ServeHTTP(w, request)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "person@example.com")
}

func pairLegacyDevice(t *testing.T, r *Router) store.MobileGrant {
	t.Helper()
	r.cfg.AppOrigin = "https://app.test"
	r.cfg.Mobile.LegacyPairing = true
	db := r.cfg.Store.(*store.SQLiteStore)
	code, err := db.CreatePairingCode(t.Context(), r.cfg.AppOrigin)
	require.NoError(t, err)
	grant, err := db.EnrollDevice(t.Context(), store.MobileEnrollment{Issuer: r.cfg.AppOrigin, OwnerID: defaultOwnerID, Label: "iPhone", PairingCode: code})
	require.NoError(t, err)
	return grant
}

func TestMobilePairingWithoutLogin(t *testing.T) {
	ro, st := newLoginTestRouter(t, nil, nil)
	q := mobileRequest(ro)
	require.Equal(t, 403, doWithCookie(t, ro, "GET", mobileConsentPath+"?"+q.Encode(), nil, nil).Code)
	code, err := st.(*store.SQLiteStore).CreatePairingCode(context.Background(), ro.cfg.AppOrigin)
	require.NoError(t, err)
	payload := map[string]string{"grant_type": "pairing_code", "device": "iPad", "code": code, "client_id": mobileClient, "issuer": ro.cfg.AppOrigin, "resource": ro.cfg.AppOrigin + mobileRoot}
	pair := func() int { return doWithCookie(t, ro, "POST", mobileRoot+"/token", nil, payload).Code }
	require.Equal(t, 401, pair())
	ro.cfg.Mobile.LegacyPairing = true
	require.Equal(t, 200, pair())
	require.Equal(t, 401, pair())
	for range 10 {
		require.Equal(t, 401, pair())
	}
	require.Equal(t, 429, pair())
	require.Equal(t, 401, doWithCookie(t, ro, "GET", "/api/devices", nil, nil).Code)
	require.Equal(t, 403, doWithToken(t, ro, "GET", "/api/devices", ro.cfg.AuthToken, nil).Code)
}
