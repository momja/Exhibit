package render

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

// directive returns one directive of a CSP header, or "" when absent.
func cspDirective(csp, name string) string {
	for _, d := range strings.Split(csp, ";") {
		d = strings.TrimSpace(d)
		if d == name || strings.HasPrefix(d, name+" ") {
			return d
		}
	}
	return ""
}

func serveCSP(t *testing.T, rd *Renderer, id string) string {
	t.Helper()
	w := httptest.NewRecorder()
	rd.ServeArtifact(w, renderRequest("/a/"+id, id, 1))
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	return w.Header().Get("Content-Security-Policy")
}

// Exh-rxbp: an owner who switched the allowlist off gets a policy that admits
// any network request, under exactly the directives the allowlist builds, and
// nothing else changes: default-src stays 'none' and framing is untouched.
func TestUnrestrictedArtifactCSPAllowsEveryNetworkScheme(t *testing.T) {
	rd, st := newTestRenderer(t, "abc", "<html><head></head><body>hi</body></html>")
	ctx := context.Background()
	if err := st.UpdateArtifact(ctx, 1, "abc", map[string]any{"network_allowlist": []string{"https://cdn.example.com"}}); err != nil {
		t.Fatal(err)
	}

	restricted := serveCSP(t, rd, "abc")
	if got := cspDirective(restricted, "connect-src"); got != "connect-src blob: data: https://cdn.example.com" {
		t.Fatalf("restricted connect-src = %q", got)
	}

	if err := st.UpdateArtifact(ctx, 1, "abc", map[string]any{"network_unrestricted": true}); err != nil {
		t.Fatal(err)
	}
	csp := serveCSP(t, rd, "abc")

	for _, name := range []string{"script-src", "worker-src", "style-src", "img-src", "font-src", "media-src", "connect-src", "form-action"} {
		got := cspDirective(csp, name)
		if !strings.HasSuffix(got, " http: https: ws: wss:") {
			t.Errorf("%s must admit every network scheme, got %q", name, got)
		}
		if strings.Contains(got, "cdn.example.com") {
			t.Errorf("%s must not carry the kept allowlist while unrestricted, got %q", name, got)
		}
	}
	if got := cspDirective(csp, "default-src"); got != "default-src 'none'" {
		t.Errorf("default-src = %q", got)
	}
	if cspDirective(csp, "frame-ancestors") != cspDirective(restricted, "frame-ancestors") {
		t.Errorf("framing must not change: %q vs %q", cspDirective(csp, "frame-ancestors"), cspDirective(restricted, "frame-ancestors"))
	}

	// Switching it back restores the allowlist that was kept all along.
	if err := st.UpdateArtifact(ctx, 1, "abc", map[string]any{"network_unrestricted": false}); err != nil {
		t.Fatal(err)
	}
	if got := serveCSP(t, rd, "abc"); got != restricted {
		t.Fatalf("turning approval back on must restore the previous policy:\n got %q\nwant %q", got, restricted)
	}
}

func TestUnrestrictedFlagRejectsNonBoolean(t *testing.T) {
	_, st := newTestRenderer(t, "abc", "<html></html>")
	if err := st.UpdateArtifact(context.Background(), 1, "abc", map[string]any{"network_unrestricted": "yes"}); err == nil {
		t.Fatal("a non-boolean network_unrestricted must be refused by the store")
	}
}
