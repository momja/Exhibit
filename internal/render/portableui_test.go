package render

// The portable design system's integration with the render surface
// (mct-4egj): versioned class detection, owner look resolution, and
// injection across the live, widget, share and version documents, plus the
// share snapshot cache. Legacy documents keep byte-identical rendering —
// TestLegacyDocumentBytes pins that — so these assert what marked documents
// gain and what unmarked ones do not.

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/blob"
	"github.com/momja/Exhibit/internal/store"
)

const (
	portableMarkedBody   = `<!DOCTYPE html><html><head><meta charset="utf-8"><style>.author{color:blue}</style></head><body><section class="exhibit-ui-v1"><h1>Reading</h1></section></body></html>`
	portableMarkedWidget = `<html><head></head><body><figure class="exhibit-ui-v1"><span>42</span></figure></body></html>`
)

// newPortableFixture builds a renderer holding one artifact with marked
// live and widget bodies, the artifact override and library default given,
// and an anonymous link for the share routes.
func newPortableFixture(t *testing.T, artifactLook, libraryLook string) (*Renderer, *store.SQLiteStore, string) {
	t.Helper()

	dbf, err := os.CreateTemp(t.TempDir(), "portable-*.db")
	if err != nil {
		t.Fatal(err)
	}
	dbf.Close()
	st, err := store.OpenSQLite(dbf.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	bl, err := blob.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := bl.Put(ctx, "abc-body", strings.NewReader(portableMarkedBody)); err != nil {
		t.Fatal(err)
	}
	if err := bl.Put(ctx, "abc-widget", strings.NewReader(portableMarkedWidget)); err != nil {
		t.Fatal(err)
	}
	if err := st.PutArtifact(ctx, &store.Artifact{
		ID: "abc", OwnerID: 1, Title: "t", SourceBlobID: "abc-body", Tier: 1,
		WidgetBlobID: "abc-widget",
		Look:         artifactLook,
	}); err != nil {
		t.Fatal(err)
	}
	if libraryLook != "" {
		if err := st.SetLibraryLook(ctx, store.OwnerID(1), libraryLook); err != nil {
			t.Fatal(err)
		}
	}
	createdLink, err := st.CreateAnonymousLink(ctx, 1, "abc")
	if err != nil {
		t.Fatal(err)
	}

	rd := New(Config{
		Store: st, Blob: bl,
		AppOrigin: "https://app.test", RenderOrigin: "https://render.test",
		Tokens: testTokens,
	})
	rd.cfg.Store = st
	return rd, st, createdLink.ID
}

// The live document resolves artifact override, then library default, then
// built-in folio — through the real route, with the owner's token.
func TestPortableLiveRenderResolvesArtifactThenLibraryThenFolio(t *testing.T) {
	cases := []struct {
		name                  string
		artifact, library     string
		want                  string
	}{
		{"both empty inherits folio", "", "", `data-look="folio"`},
		{"library fills empty override", "", "studio", `data-look="studio"`},
		{"override beats library", "studio", "folio", `data-look="studio"`},
		{"override alone", "folio", "", `data-look="folio"`},
	}
	for _, tc := range cases {
		rd, _, _ := newPortableFixture(t, tc.artifact, tc.library)
		w := httptest.NewRecorder()
		rd.ServeArtifact(w, renderRequest("/a/abc", "abc", 1))
		if w.Code != 200 {
			t.Fatalf("%s: expected 200, got %d: %s", tc.name, w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.Contains(body, tc.want) {
			t.Errorf("%s: live doc lacks %s:\n%s", tc.name, tc.want, body)
		}
		if !strings.Contains(body, "data-exhibit-ui=\"v1\"") {
			t.Errorf("%s: live doc lacks the portable style element", tc.name)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store (look edits must show on next load)", tc.name, cc)
		}
	}
}

// The style element sits at the top of <head> behind the preamble shim
// (which keeps its first-script guarantee — a style is not a script) and
// ahead of author styles (which still win ties), and never before the
// doctype.
func TestPortableStyleSitsAheadOfPreambleAndAuthorStyles(t *testing.T) {
	rd, _, _ := newPortableFixture(t, "studio", "")
	body := serve(t, rd, "abc")

	if !strings.HasPrefix(body, "<!DOCTYPE html>") {
		t.Fatalf("doctype must stay first:\n%s", body)
	}
	styleAt := strings.Index(body, "data-exhibit-ui")
	firstScriptAt := strings.Index(body, "<script")
	authorAt := strings.Index(body, ".author{color:blue}")
	if styleAt < 0 || firstScriptAt < 0 || authorAt < 0 {
		t.Fatalf("missing style (%d), first script (%d) or author rule (%d):\n%s", styleAt, firstScriptAt, authorAt, body)
	}
	if !(firstScriptAt < styleAt && styleAt < authorAt) {
		t.Fatalf("order must be preamble script, portable style, author styles:\n%s", body)
	}
}

// An unmarked document gains nothing, whatever the settings hold: the
// legacy byte contract TestLegacyDocumentBytes pins stays intact.
func TestPortableUnmarkedLiveRenderAddsNothing(t *testing.T) {
	rd, st := newTestRenderer(t, "abc", "<html><head></head><body>legacy</body></html>")
	ctx := context.Background()
	if err := st.SetLibraryLook(ctx, store.OwnerID(1), "studio"); err != nil {
		t.Fatal(err)
	}
	body := serve(t, rd, "abc")
	if strings.Contains(body, "data-exhibit-ui") {
		t.Fatalf("unmarked doc must not gain a style element:\n%s", body)
	}
	if !strings.Contains(body, "window.parent.postMessage") {
		t.Fatalf("preamble must still be injected:\n%s", body)
	}
}

// The widget document carries the look too, without changing what a widget
// is: transparent canvas, no bridges, no persistence, no framing.
func TestPortableWidgetKeepsTheWidgetContract(t *testing.T) {
	rd, _, _ := newPortableFixture(t, "", "studio")

	w := httptest.NewRecorder()
	rd.ServeWidget(w, renderRequest("/w/abc", "abc", 1))
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `data-look="studio"`) {
		t.Fatalf("widget must carry the resolved look:\n%s", body)
	}
	if !strings.Contains(body, "background:transparent") {
		t.Fatalf("widget canvas must stay transparent:\n%s", body)
	}
	if !strings.Contains(body, "var WIDGET = true;") {
		t.Fatalf("widget must render in widget mode:\n%s", body)
	}
	if strings.Contains(body, "__avDownload") {
		t.Fatalf("widget must install no capability bridges:\n%s", body)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("widget doc must be Cache-Control: no-store, got %q", cc)
	}
}

// The shared widget is the same widget document through the share row: the
// owner's look, the owner's state, nothing else.
func TestPortableShareWidgetResolvesTheOwnersLook(t *testing.T) {
	rd, _, link := newPortableFixture(t, "", "studio")

	w := serveShareWidgetRaw(t, rd, link)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `data-look="studio"`) {
		t.Fatalf("shared widget must carry the owner's resolved look:\n%s", body)
	}
	if !strings.Contains(body, "WIDGET-BODY") && !strings.Contains(body, "42") {
		t.Fatalf("shared widget must serve the widget body:\n%s", body)
	}
}

// The share document resolves the owner's settings for anonymous readers:
// nobody's own library default is consulted, because a stranger has none.
func TestPortableShareResolvesTheOwnersLook(t *testing.T) {
	rd, _, link := newPortableFixture(t, "folio", "studio")

	w := serveShare(t, rd, link)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	// The artifact override wins even though the library says studio.
	if !strings.Contains(body, `data-look="folio"`) {
		t.Fatalf("share must carry the owner's resolved look:\n%s", body)
	}
	if !strings.Contains(body, "og:image") {
		t.Fatalf("share must keep its link-preview tags:\n%s", body)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("share doc must be Cache-Control: no-store, got %q", cc)
	}
}

// History follows current owner styling: the historical body renders with
// the live artifact's override, not with whatever it wore when snapshotted.
func TestPortableVersionFollowsCurrentOwnerStyling(t *testing.T) {
	rd, st, _ := newPortableFixture(t, "", "")
	ctx := context.Background()
	// Replace the marked head with a plain one: the marked body the head
	// held becomes v1's snapshot, served beside the data it left behind.
	if err := rd.cfg.Blob.Put(ctx, "abc-body-2", strings.NewReader("<html><head></head><body>NEW-BODY</body></html>")); err != nil {
		t.Fatal(err)
	}
	if err := st.SetState(ctx, 1, "abc", 1, "score", "10"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitVersion(ctx, 1, "abc", store.VersionChange{BodyBlobID: strptr("abc-body-2")}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateArtifact(ctx, 1, "abc", map[string]any{"look": "studio"}); err != nil {
		t.Fatal(err)
	}

	w := serveVersion(rd, "abc", 1, versionToken("abc", 1, 1))
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `data-look="studio"`) {
		t.Fatalf("version must follow the current owner styling:\n%s", body)
	}
	if !strings.Contains(body, `"score"`) {
		t.Fatalf("version must inline the data it left behind:\n%s", body)
	}
	if strings.Contains(body, "NEW-BODY") || !strings.Contains(body, "Reading") {
		t.Fatalf("version must serve the historical body:\n%s", body)
	}
}

// A look read failure degrades to folio rather than failing the render.
type failingLookStore struct {
	store.RenderStore
}

func (failingLookStore) GetLibraryLook(_ context.Context, _ store.OwnerID) (string, error) {
	return "", errors.New("look store unavailable")
}

func TestPortableLibraryFailureDegradesToFolio(t *testing.T) {
	rd, st, _ := newPortableFixture(t, "", "")
	rd.cfg.Store = failingLookStore{RenderStore: st}

	w := httptest.NewRecorder()
	rd.ServeArtifact(w, renderRequest("/a/abc", "abc", 1))
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, `data-look="folio"`) {
		t.Fatalf("look failure must degrade to folio:\n%s", body)
	}
}

// The snapshot cache keys by share and look: a look change re-renders
// instead of serving the previous look until the TTL lapses.
func TestSharePreviewKeyVariesByLook(t *testing.T) {
	folio := sharePreviewKey("link-id", "")
	studio := sharePreviewKey("link-id", "studio")
	again := sharePreviewKey("link-id", "studio")
	other := sharePreviewKey("other-link", "studio")
	if folio == studio {
		t.Fatalf("empty and studio looks must key differently: %q", folio)
	}
	if studio != again {
		t.Fatalf("same share and look must key identically: %q vs %q", studio, again)
	}
	if studio == other {
		t.Fatalf("different shares must key differently: %q", studio)
	}
	if folio != sharePreviewKey("link-id", "folio") {
		t.Fatalf("empty must normalize to folio")
	}
}

// End to end: two unfurls across a look change draw twice; two under one
// look draw once.
func TestSharePreviewImageRerendersAfterLookChange(t *testing.T) {
	snap := &fakeSnapshotter{png: []byte("widget-png")}
	rd, st, link, _ := newPreviewRenderer(t, "t", snap)
	ctx := context.Background()
	if err := st.SetLibraryLook(ctx, store.OwnerID(1), "folio"); err != nil {
		t.Fatal(err)
	}

	if w := servePreviewImage(t, rd, link); w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if w := servePreviewImage(t, rd, link); w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if got := snap.calls.Load(); got != 1 {
		t.Fatalf("same look must answer from cache: %d snapshot calls", got)
	}

	if err := st.SetLibraryLook(ctx, store.OwnerID(1), "studio"); err != nil {
		t.Fatal(err)
	}
	w := servePreviewImage(t, rd, link)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if got := snap.calls.Load(); got != 2 {
		t.Fatalf("look change must re-render the snapshot: %d snapshot calls", got)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("preview image must be Cache-Control: no-store, got %q", cc)
	}
}

func strptr(s string) *string { return &s }
