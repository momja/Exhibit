package api

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/auth"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Follow each deployed browser adapter all the way to an app token. In
// particular, nested percent escapes in next must survive the IdP round trip.
func TestMobileLoginAdapters(t *testing.T) {
	for _, mode := range []string{"password", "OIDC", "Clerk"} {
		t.Run(mode, func(t *testing.T) {
			var ro *Router
			idp := &stubProvider{loginURL: "https://idp.test/authorize", identities: []auth.Identity{{ExternalID: "mobile-owner", Email: "mobile@example.test"}}}
			switch mode {
			case "password":
				ro, _ = newLocalLoginRouter(t)
			case "OIDC":
				ro, _ = newLoginTestRouter(t, idp, nil)
			case "Clerk":
				ro, _ = newLoginTestRouter(t, nil, nil, func(c *Config) {
					c.Clerk = hostedLoginStub{}
					c.ClerkPublishableKey = "pk_test_example"
					c.ClerkFrontendAPI = "https://example.clerk.accounts.dev"
				})
			}
			require.Empty(t, ro.cfg.MCPURL)
			destination := mobileConsentPath + "?" + mobileRequest(ro).Encode()
			target := oauthLoginStart(t, ro, destination)
			login := httptest.NewRecorder()
			ro.ServeHTTP(login, httptest.NewRequest("GET", ro.cfg.AppOrigin+target, nil))
			var session *http.Cookie
			if mode == "Clerk" {
				require.Equal(t, 200, login.Code)
				field := regexp.MustCompile(`data-clerk-next-value="([^"]*)"`).FindStringSubmatch(login.Body.String())
				require.Len(t, field, 2)
				require.Equal(t, destination, html.UnescapeString(field[1]))
			} else {
				var complete *httptest.ResponseRecorder
				if mode == "password" {
					field := regexp.MustCompile(`name="next" value="([^"]*)"`).FindStringSubmatch(login.Body.String())
					require.Len(t, field, 2)
					complete = submitLogin(t, ro, testUsername, testPassword, html.UnescapeString(field[1]))
				} else {
					require.Equal(t, 302, login.Code)
					flow := cookiesFrom(login)
					callback := httptest.NewRequest("GET", "/auth/callback?code=local-test&state="+url.QueryEscape(flow[stateCookieName].Value), nil)
					callback.AddCookie(flow[stateCookieName])
					callback.AddCookie(flow[verifierCookieName])
					complete = httptest.NewRecorder()
					ro.ServeHTTP(complete, callback)
					require.Equal(t, 1, idp.exchanges)
				}
				require.Equal(t, destination, complete.Header().Get("Location"))
				session = cookiesFrom(complete)[sessionCookieName]
				require.NotNil(t, session)
			}
			asOwner := func(req *http.Request, status int) *httptest.ResponseRecorder {
				if mode == "Clerk" {
					req.Header.Set("Test-Clerk-Subject", "clerk:mobile-owner")
				} else {
					req.AddCookie(session)
				}
				w := httptest.NewRecorder()
				ro.ServeHTTP(w, req)
				require.Equal(t, status, w.Code)
				return w
			}
			page := asOwner(httptest.NewRequest("GET", ro.cfg.AppOrigin+destination, nil), 200)
			if mode == "Clerk" {
				require.Contains(t, page.Body.String(), "/gallery/clerk.js")
			}
			form := consentForm(t, page.Body.String())
			approve := httptest.NewRequest("POST", ro.cfg.AppOrigin+mobileConsentPath, strings.NewReader(form.Encode()))
			approve.Header.Set("Origin", ro.cfg.AppOrigin)
			approve.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			redirect, err := url.Parse(asOwner(approve, 303).Header().Get("Location"))
			require.NoError(t, err)
			require.Equal(t, mobileCallback, strings.Split(redirect.String(), "?")[0])
			require.Equal(t, mobileRequest(ro).Get("state"), redirect.Query().Get("state"))
			request := map[string]string{"grant_type": "authorization_code", "code": redirect.Query().Get("code"), "code_verifier": testVerifier,
				"redirect_uri": mobileCallback, "client_id": mobileClient, "issuer": ro.cfg.AppOrigin, "resource": ro.cfg.AppOrigin + mobileRoot}
			grant := homeJSON[store.MobileGrant](t, doWithCookie(t, ro, "POST", mobileRoot+"/token", nil, request), 200)
			require.Equal(t, 200, doWithToken(t, ro, "GET", mobileRoot+"/library", grant.App.Access, nil).Code)
			require.Equal(t, 403, doWithToken(t, ro, "GET", mobileRoot+"/library", grant.Widget.Access, nil).Code)
		})
	}
}
