package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/messages"
)

const (
	mobileClient      = "com.momja.Jigsmith"
	mobileCallback    = "com.momja.jigsmith:/authorize"
	mobileConsentPath = "/mobile/authorize"
)

// mobileCallbackOf is the only callback a client may use, and "" for a client
// Jigsmith does not know. The app from before the rename keeps its own pair.
func mobileCallbackOf(client string) string {
	switch client {
	case mobileClient:
		return mobileCallback
	case exhibitcompat.MobileClient:
		return exhibitcompat.MobileCallback
	}
	return ""
}

func validMobileLabel(label string) bool { return label == "iPhone" || label == "iPad" }

func (ro *Router) validMobileRequest(q url.Values) bool {
	callback := mobileCallbackOf(q.Get("client_id"))
	if callback == "" {
		return false
	}
	required := map[string]string{"redirect_uri": callback, "response_type": "code",
		"resource": ro.cfg.AppOrigin + mobileRoot, "issuer": ro.cfg.AppOrigin, "code_challenge_method": "S256"}
	if len(q) != len(required)+4 {
		return false
	}
	for k, v := range q {
		if len(v) != 1 || v[0] == "" {
			return false
		}
		if expected, ok := required[k]; ok && v[0] != expected {
			return false
		}
	}
	for k := range required {
		if !q.Has(k) {
			return false
		}
	}
	return validMobileLabel(q.Get("device")) && validPKCEChallenge(q.Get("state")) && validPKCEChallenge(q.Get("code_challenge"))
}

// Seal the exact request shown and the signed-in viewer. A changed query,
// expired form or a browser that switched accounts requires another review.
func (ro *Router) mobileForm(owner, expires int64, request string) string {
	mac := hmac.New(sha256.New, ro.mobile.formKey[:])
	fmt.Fprintf(mac, "mobile-consent:%d:%d:%s", owner, expires, request)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (ro *Router) mobileConsent(w http.ResponseWriter, r *http.Request) {
	// WebKit uses a null Origin on a form submitted under no-referrer.
	// Send the origin only to this server and keep the query out of referrers.
	w.Header().Set("Referrer-Policy", "origin")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'none'")
	if ro.mobileMode() != "browser" || !sessionAuthed(r.Context()) || r.Header.Get("Authorization") != "" {
		writeError(w, 403, messages.Text(requestLocale(r), "server.api.mobileconsent.signIn"))
		return
	}
	owner := ownerIDFromCtx(r.Context())
	request := r.URL.RawQuery
	if r.Method == http.MethodPost {
		narrowBody(w, r, 4096)
		if !ro.sameMobileOrigin(r) || r.ParseForm() != nil {
			writeError(w, 403, messages.Text(requestLocale(r), "server.api.mobileconsent.invalidOrigin"))
			return
		}
		request = r.PostForm.Get("request")
		expires, err := strconv.ParseInt(r.PostForm.Get("expires"), 10, 64)
		if err != nil || expires <= time.Now().Unix() || !hmac.Equal([]byte(r.PostForm.Get("proof")), []byte(ro.mobileForm(owner, expires, request))) {
			writeError(w, 403, messages.Text(requestLocale(r), "server.api.mobileconsent.expired"))
			return
		}
	}
	q, err := url.ParseQuery(request)
	if err != nil || len(request) > 2048 || !ro.validMobileRequest(q) {
		writeError(w, 400, messages.Text(requestLocale(r), "server.api.mobileconsent.invalidRequest"))
		return
	}
	if r.Method == http.MethodGet {
		name, err := ro.mobileName(r, owner)
		if err != nil {
			mobileError(w, r, err)
			return
		}
		expires := time.Now().Add(5 * time.Minute).Unix()
		html, err := renderPage(requestLocale(r), "mobilePage", map[string]any{
			"Unavailable": false,
			"Header":      authPageHeader(messages.Text(requestLocale(r), "server.api.mobileconsent.title")), "Clerk": ro.clerkView(r), "Issuer": ro.cfg.AppOrigin, "Account": name,
			"Device": q.Get("device"), "Request": request, "Expires": expires, "Proof": ro.mobileForm(owner, expires, request),
		})
		if err != nil {
			serverError(w, r, "render device consent", err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, html)
		return
	}
	client, callback := q.Get("client_id"), q.Get("redirect_uri") // a pair validMobileRequest accepted
	response := url.Values{"state": {q.Get("state")}, "iss": {ro.cfg.AppOrigin}}
	if r.PostForm.Get("decision") == "allow" {
		code, err := ro.mobile.codes.issue(oauthCode{ownerID: owner, clientID: client, label: q.Get("device"),
			redirectURI: callback, challenge: q.Get("code_challenge"), resource: q.Get("resource")})
		if err != nil {
			writeError(w, 429, messages.Text(requestLocale(r), "server.api.mobileconsent.wait"))
			return
		}
		response.Set("code", code)
	} else {
		response.Set("error", "access_denied")
	}
	http.Redirect(w, r, callback+"?"+response.Encode(), http.StatusSeeOther)
}
