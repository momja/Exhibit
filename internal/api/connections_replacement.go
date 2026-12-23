package api

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

const replacementCookie = "jigsmith_connection_replacement"

// Only a digest appears in a URL or form. A second sign-in in another tab
// invalidates the first form instead of changing the account it would apply.
func replacementKey(id string) string {
	digest := sha256.Sum256([]byte(id))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func (ro *Router) replacementURL(w http.ResponseWriter, setup *connectors.SetupContext, browser, id string) string {
	http.SetCookie(w, &http.Cookie{Name: replacementCookie, Value: browser + "." + id, Path: "/", MaxAge: 600,
		HttpOnly: true, Secure: ro.cookieSecure(), SameSite: http.SameSiteLaxMode})
	return connectionSetupURL(*setup, url.Values{"reconnect": {setup.ConnectionID}, "replace": {replacementKey(id)}})
}

func (ro *Router) replacementBinding(r *http.Request, key string) (binding, id string) {
	cookie, err := r.Cookie(replacementCookie)
	if err != nil {
		return "", ""
	}
	browser, id, ok := strings.Cut(cookie.Value, ".")
	if !ok || browser == "" || id == "" || replacementKey(id) != key {
		return "", ""
	}
	return ro.connectionOAuthBinding(r, browser), id
}

func (ro *Router) prepareReplacement(r *http.Request, v *connectionPageView) error {
	q := r.URL.Query()
	if !q.Has("replace") || v.ExpiredRequest {
		return nil
	}
	key := q.Get("replace")
	binding, id := ro.replacementBinding(r, key)
	owner := ownerIDFromCtx(r.Context())
	var setup *connectors.SetupContext
	if binding != "" && v.Reconnect != nil && ro.cfg.Connections != nil {
		setup = ro.cfg.Connections.ReplacementSetup(owner, binding, v.Reconnect.ID, id)
	}
	if setup == nil || setup.ArtifactID != q.Get("artifact") || setup.Handoff != q.Get("handoff") ||
		setup.RequestID != q.Get("request") || (setup.Review != nil) != (v.ArtifactReview != nil) ||
		setup.Review != nil && *setup.Review != v.ArtifactReview.SetupReview {
		v.ExpiredRequest = true
		v.Notice = messages.Text(v.loc, "server.api.connectionsPage.interrupted")
		v.SetupFailed = true
		return nil
	}
	// Show the impact across all linked artifacts, even when the repair
	// started in the review for just one of them.
	if v.ArtifactReview != nil {
		usage, err := ro.cfg.Connections.Usage(r.Context(), owner, v.Reconnect.ID)
		if err != nil {
			return err
		}
		v.Reconnect.Usage = usage
	}
	v.ReplacementKey = key
	return nil
}

func (ro *Router) decideReplacement(w http.ResponseWriter, r *http.Request, account, key string, confirm bool) {
	binding, id := ro.replacementBinding(r, key)
	if binding == "" {
		connectionError(w, store.ErrSetupConflict)
		return
	}
	owner := ownerIDFromCtx(r.Context())
	c, setup, err := ro.cfg.Connections.DecideReplacement(r.Context(), owner, binding, account, id, confirm)
	if err != nil {
		connectionError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: replacementCookie, Path: "/", MaxAge: -1, HttpOnly: true,
		Secure: ro.cookieSecure(), SameSite: http.SameSiteLaxMode})
	if !confirm {
		writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":     "connected",
		"return_url": connectionSetupURL(*setup, url.Values{"connection": {c.ID}, "connected": {"1"}}),
	})
}
