// Package exhibitcompat accepts the names Jigsmith used when it was called
// Exhibit (Exh-i55c). Saved artifacts, exported bundles, browsers and
// deployments still carry them. Jigsmith reads the old names and documents
// only the new ones. It writes an old name only where something from before the
// rename still reads it, as with SetHeader and Script.
//
// docs/deployment.md lists what an operator can rename, and when.
package exhibitcompat

import (
	"cmp"
	"net/http"
	"os"
	"strings"
)

// Names in artifact source. An artifact keeps working unedited, so these have
// no planned end.
const (
	UIClass        = "exhibit-ui-v1"
	UIStyleAttr    = "data-exhibit-ui"
	ActionsID      = "exhibit-actions"
	HandlersID     = "exhibit-handlers"
	BundleManifest = "exhibit.json"
	BundleFormat   = "exhibit-relay"
)

// How a stored conversation marks that the source was read, or a theme card
// opened. Jigsmith still writes these, so that a server rolled back to before
// the rename shows the history. They have no planned end.
const (
	SourceReadEntry   = "exhibit_source_read"
	ThemeRequestEntry = "exhibit_theme_request"
)

// The iOS app from before the rename identifies itself with this pair. It has no
// planned end either: nothing updates an app that is already installed.
const (
	MobileClient   = "com.momja.Exhibit"
	MobileCallback = "com.momja.exhibit:/authorize"
)

// HandshakeStateParam carries a credential in the URL of a sign-in that was in
// flight during the upgrade. Such a sign-in is not completed: logging redacts
// the parameter, and the Clerk middleware drops it from the address.
const HandshakeStateParam = "__exhibit_hs"

// The mock provider and its model were renamed with everything else.
// Configuration and saved agent keys may still name them.
var renamedModelIDs = map[string]string{"exhibit-mock": "jigsmith-mock", "exhibit-mock-1": "jigsmith-mock-1"}

// ModelID is the current form of a provider or model ID.
func ModelID(id string) string {
	return cmp.Or(renamedModelIDs[id], id)
}

const (
	envPrefix, oldEnvPrefix       = "JIGSMITH_", "EXHIBIT_"
	headerPrefix, oldHeaderPrefix = "X-Jigsmith-", "X-Exhibit-"
	cookiePrefix, oldCookiePrefix = "jigsmith_", "exhibit_"
)

// Getenv reads a JIGSMITH_ variable, or its EXHIBIT_ predecessor when the new
// one is unset or empty.
func Getenv(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	if suffix, ok := strings.CutPrefix(name, envPrefix); ok {
		return os.Getenv(oldEnvPrefix + suffix)
	}
	return ""
}

// CookieNames lists the names a browser may hold a cookie under, the current
// one first. Whatever ends a cookie's use, such as signing out, covers each.
func CookieNames(name string) []string {
	if suffix, ok := strings.CutPrefix(name, cookiePrefix); ok {
		return []string{name, oldCookiePrefix + suffix}
	}
	return []string{name}
}

// SetHeader sets a response header that page or app code reads, also under its
// old name for one that was loaded or installed before the upgrade.
func SetHeader(h http.Header, name, value string) {
	h.Set(name, value)
	h.Set(strings.Replace(name, "Jigsmith-", "Exhibit-", 1), value)
}

// Requests presents old cookies and headers under their new names, so handlers
// know only the new ones. A new name in the request always wins.
//
// The headers matter for a page that was open during the upgrade: its writes
// still name the version they expect, which is what stops them overwriting
// newer data.
func Requests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name, values := range r.Header {
			if suffix, ok := strings.CutPrefix(name, oldHeaderPrefix); ok {
				if _, exists := r.Header[headerPrefix+suffix]; !exists {
					r.Header[headerPrefix+suffix] = values
				}
				delete(r.Header, name)
			}
		}
		for _, c := range r.Cookies() {
			if suffix, ok := strings.CutPrefix(c.Name, oldCookiePrefix); ok {
				if _, err := r.Cookie(cookiePrefix + suffix); err != nil {
					r.AddCookie(&http.Cookie{Name: cookiePrefix + suffix, Value: c.Value})
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// UIStyles widens the portable stylesheet to match documents that opted in
// with the old class.
func UIStyles(css, class string) string {
	return strings.ReplaceAll(css, "."+class, ":is(."+class+",."+UIClass+")")
}

// Script defines window.exhibit in an artifact. It forwards to window.jigsmith,
// whose parts are installed later and depend on the kind of render. Artifacts
// were told to recognize AI errors by the name ExhibitAIError, so calls made
// through the old object still reject with it.
const Script = `
  (function() {
    function ai(method) {
      return function(request) {
        var result = window.jigsmith.ai[method](request);
        if (!result || typeof result.catch !== 'function') return result;
        return result.catch(function(e) {
          if (e && e.name === 'JigsmithAIError') e.name = 'ExhibitAIError';
          throw e;
        });
      };
    }
    window.exhibit = {
      ai: {
        available: ai('available'),
        complete: ai('complete'),
        decide: ai('decide')
      },
      get connections() { return window.jigsmith.connections; },
      get actions() { return window.jigsmith.actions; }
    };
  })();
`
