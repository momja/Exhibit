package render

import (
	"context"
	"crypto/sha256"
	"fmt"
	"html"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestShareAttributionOwnerChoiceAndLegacyBytes(t *testing.T) {
	rd, st := newTestRenderer(t, "attribution", `<!doctype html><html><head><title>Tool</title></head><body><button>Run</button></body></html>`)
	link, err := st.CreateAnonymousLink(context.Background(), 1, "attribution")
	require.NoError(t, err)
	baseline := serveShare(t, rd, link.ID)
	// The legacy body hash includes the English link preview description
	// and the messages embedded in the runtime scripts.
	baselineBody := strings.ReplaceAll(baseline.Body.String(), link.ID, "public")
	require.Equal(t, "0092e4cc77690fcab1d04b7d15729c6385a15418fa633f0f636f746c127818fe", fmt.Sprintf("%x", sha256.Sum256([]byte(baselineBody))), "re-measured when the storage shim began naming its document (Exh-3qkq)")
	require.Equal(t, "31b51fb4673416e2c321dae18b3e0f5e9a456a4df42f02d0ada2e094dc5198f9", fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprint(baseline.Header())))))
	private := serve(t, rd, "attribution")
	for _, instance := range []bool{false, true} {
		rd.cfg.ShareAttributionEnabled = instance
		for _, mode := range []string{"inherit", "show", "hide"} {
			require.NoError(t, st.UpdateArtifact(context.Background(), 1, "attribution", map[string]any{"share_attribution": mode}))
			got := serveShare(t, rd, link.ID)
			show := mode == "show" || mode == "inherit" && instance
			if show {
				require.Contains(t, got.Body.String(), `id="jigsmith-attribution" href="`+JigsmithProductOrigin+`"`)
				require.Contains(t, got.Body.String(), `sandbox="allow-scripts allow-forms" allow="fullscreen *; clipboard-write *"`)
				require.Contains(t, got.Header().Get("Content-Security-Policy"), versionSandbox)
				require.NotContains(t, got.Header().Get("Content-Security-Policy"), "frame-src")
			} else {
				require.Equal(t, baseline.Body.String(), got.Body.String())
				require.Equal(t, baseline.Header(), got.Header())
			}
			require.Equal(t, private, serve(t, rd, "attribution"))
		}
	}
}

// Every document route besides the live share ignores both branding controls.
func TestAttributionDoesNotChangeOtherRenderDocuments(t *testing.T) {
	rd, st, link, _ := newShareWidgetFixture(t)
	snapshot := func() []string {
		widget := serveWidget(t, rd, "abc")
		sharedWidget := serveShareWidgetRaw(t, rd, link)
		return []string{serve(t, rd, "abc"), widget.Body.String(), fmt.Sprint(widget.Header()), sharedWidget.Body.String(), fmt.Sprint(sharedWidget.Header())}
	}
	before := snapshot()
	rd.cfg.ShareAttributionEnabled = true
	require.NoError(t, st.UpdateArtifact(context.Background(), 1, "abc", map[string]any{"share_attribution": "show"}))
	require.Equal(t, before, snapshot())
	versioned, versions := newVersionedRenderer(t)
	old := serveVersion(versioned, "abc", 1, versionToken("abc", 1, 1))
	versioned.cfg.ShareAttributionEnabled = true
	require.NoError(t, versions.UpdateArtifact(context.Background(), 1, "abc", map[string]any{"share_attribution": "show"}))
	now := serveVersion(versioned, "abc", 1, versionToken("abc", 1, 1))
	require.Equal(t, old.Body.String(), now.Body.String())
	require.Equal(t, old.Header(), now.Header())
}

// Preview metadata belongs only to the outer crawler-visible head. The tool
// retains its own title; the wrapper uses the escaped artifact record title.
func TestAttributedShareMetadataAndTitles(t *testing.T) {
	rd, st := newTestRenderer(t, "meta", `<!doctype html><html><head><title>Tool title</title></head><body>Tool</body></html>`)
	title := `Record "</title><script>alert('x')</script>&`
	require.NoError(t, st.UpdateArtifact(context.Background(), 1, "meta", map[string]any{"title": title, "share_attribution": "show"}))
	link, err := st.CreateAnonymousLink(context.Background(), 1, "meta")
	require.NoError(t, err)
	body := serveShare(t, rd, link.ID).Body.String()
	require.Contains(t, body, `<head><meta property="og:type"`)
	require.Equal(t, 1, strings.Count(body, `property="og:title"`))
	require.NotContains(t, body, `property=&#34;og:title&#34;`)
	require.Contains(t, body, "<title>"+html.EscapeString(title)+"</title>")
	require.Contains(t, body, `title="`+html.EscapeString(title)+`" sandbox=`)
	require.Contains(t, body, html.EscapeString("<title>Tool title</title>"))
	require.NotContains(t, body, "<script>alert('x')</script>")
}

// The public share shell is Jigsmith's chrome around a shared artifact, so it
// wears the same look as the frame it holds: the artifact's override, then its
// owner's library default. The reported defect is a violet (Iris) tool under a
// cream bar; the bar follows the same resolution the framed document does.
func TestPublicShareShellFollowsTheArtifactLook(t *testing.T) {
	rd, st := newTestRenderer(t, "shell", portableMarkedBody)
	require.NoError(t, st.UpdateArtifact(context.Background(), 1, "shell", map[string]any{"share_attribution": "show"}))
	link, err := st.CreateAnonymousLink(context.Background(), 1, "shell")
	require.NoError(t, err)

	// The owner's default paints the shell when the artifact declares none.
	require.NoError(t, st.SetLibraryLook(context.Background(), 1, store.LookIris))
	body := serveShare(t, rd, link.ID).Body.String()
	require.Contains(t, body, `<html lang="en-US" class="jigsmith-ui-v1" data-look="iris">`)
	require.Contains(t, body, "--ex-surface:#f3f1fa")
	require.Contains(t, body, "background:var(--ex-surface)")
	require.NotContains(t, body, "--ex-surface:#faf5e9", "Folio's paper must not paint an Iris share")

	// An artifact override wins over the owner default, exactly as in the frame.
	require.NoError(t, st.UpdateArtifact(context.Background(), 1, "shell", map[string]any{"look": store.LookKiln}))
	body = serveShare(t, rd, link.ID).Body.String()
	require.Contains(t, body, `data-look="kiln"`)
	require.Contains(t, body, "--ex-surface:#faf3ea")
	require.NotContains(t, body, "--ex-surface:#f3f1fa")
}

// A marked widget may outlive the main document's opt-in. Neither the
// public shell nor the widget should expose the inactive override.
func TestPublicShareAndWidgetFollowCurrentThemeSupport(t *testing.T) {
	rd, st, link := newPortableFixture(t, "iris", "grove")
	rd.cfg.ShareAttributionEnabled = true
	ctx := t.Context()
	unmarked := "plain-body"
	require.NoError(t, rd.cfg.Blob.Put(ctx, unmarked, strings.NewReader(`<style>.jigsmith-ui-v1{}</style><main>Notes</main>`)))
	for _, tc := range []struct{ source, look string }{
		{"abc-body", "iris"}, {unmarked, "grove"}, {"abc-body", "iris"},
	} {
		_, err := st.CommitVersion(ctx, 1, "abc", store.VersionChange{BodyBlobID: &tc.source})
		require.NoError(t, err)
		want := `data-look="` + tc.look + `"`
		require.Contains(t, serveShare(t, rd, link).Body.String(), `<html lang="en-US" class="jigsmith-ui-v1" `+want)
		require.Contains(t, serveShareWidgetRaw(t, rd, link).Body.String(), want)
	}
}

func TestPublicShareShellFallsBackToFolio(t *testing.T) {
	rd, st := newTestRenderer(t, "shell", "<p>Tool</p>")
	require.NoError(t, st.UpdateArtifact(context.Background(), 1, "shell", map[string]any{"share_attribution": "show"}))
	link, err := st.CreateAnonymousLink(context.Background(), 1, "shell")
	require.NoError(t, err)
	body := serveShare(t, rd, link.ID).Body.String()
	require.Contains(t, body, `data-look="folio"`)
	require.Contains(t, body, "--ex-surface:#faf5e9")
}

// Public navigation must not borrow a credentialed host's authority.
func TestPublicShareNavigationEligibility(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		approved, configured, private bool
		policyErr                     error
		allowed                       bool
	}{
		{name: "approved public", approved: true, configured: true, allowed: true},
		{name: "unapproved", configured: true},
		{name: "missing resolver", approved: true},
		{name: "retained connection data", approved: true, configured: true, private: true},
		{name: "resolver failure", approved: true, configured: true, policyErr: fmt.Errorf("unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rd, st := newTestRenderer(t, "nav", "<p>Tool</p>")
			require.NoError(t, st.UpdateArtifact(context.Background(), 1, "nav", map[string]any{"share_attribution": "show", "links_approved": tc.approved}))
			link, err := st.CreateAnonymousLink(context.Background(), 1, "nav")
			require.NoError(t, err)
			if tc.configured {
				rd.cfg.DocumentPolicy = func(context.Context, int64, string) (string, bool, error) { return "", tc.private, tc.policyErr }
			}
			got := serveShare(t, rd, link.ID)
			require.Equal(t, 200, got.Code)
			require.Equal(t, tc.allowed, strings.Contains(got.Body.String(), "const tool=document.querySelector('iframe')"))
			require.NotContains(t, got.Header().Get("Content-Security-Policy"), "frame-src")
			if tc.policyErr == nil {
				require.NotContains(t, serve(t, rd, "nav"), "jigsmithPublicNavigate")
			}
		})
	}
}
