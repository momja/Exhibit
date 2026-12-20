package render

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Goldens were measured by substituting serveDoc verbatim from 99452599,
// before running this fixture, and re-measured when every render gained the
// window.exhibit.ai stand-in and the document channels (Exh-zue3). The random
// public link and the channel derived from the fixture's signing key are normalized.
// The artifact and version goldens were re-measured again when framed renders
// gained the artifact bar script (Exh-i8q4); widget and share bytes did not move.
// The artifact golden moved once more when the picker gained Modify's mark
// query bridge (Exh-64uv), and again when that bridge learned to carry a bounded
// picture of the mark's main element (Exh-xj41). The mark bridge is spliced into
// the picker only on the owner's own artifact render, so the other documents are
// unchanged by it.
//
// The three documents that carry the picker — the owner's artifact, a version
// view and a shared artifact — moved once more when the picker's frozen-style
// clone and the mark picture's were merged into one function (Exh-xj41): the
// shared walk lives in the picker, so every document with the picker has it.
// The widget and the shared widget are unframed and carry no picker, which is
// why their bytes are exactly where they were.
//
// All five moved once more when the stand-in's available() gained images:
// false (Exh-v81w), and nothing else.
//
// The artifact and version goldens moved again when the bar script learned to
// drop scroll movement its own resize caused (Exh-zhq4). The widget and share
// documents carry no bar script, so they stayed put.
//
// All five include the storage shim and changed when it began discarding
// snapshots overtaken by local writes (Exh-0179). All five also include the
// original-value check added for simultaneous widget and web edits (Exh-y6or).
//
// Only the live artifact gained a preview version acknowledgement (Exh-tj3z).
//
// All five moved when the message catalogs replaced the embedded JavaScript
// string literals with their JSON-encoded forms (mct-r71q), and the
// geolocation callback error became one whole message. Nothing else changed.
//
// Only the shared artifact changed when its link preview began calling the
// shared item an artifact (Exh-62nw).
//
// All five moved when the storage shim began naming its document on every
// write (Exh-3qkq), and nothing else.
var artifactChannelPattern = regexp.MustCompile(`var ARTIFACT_CHANNEL = "[^"]*";`)

func TestLegacyDocumentBytes(t *testing.T) {
	rd, _, link, _ := newShareWidgetFixture(t)
	private := httptest.NewRecorder()
	rd.ServeArtifact(private, renderRequest("/a/abc", "abc", 1))
	vr, _ := newVersionedRenderer(t)
	cases := map[string]*httptest.ResponseRecorder{
		"artifact-and-direct-open": private,
		"widget":                   serveWidget(t, rd, "abc"),
		"share-widget":             serveShareWidgetRaw(t, rd, link),
		"share":                    serveShare(t, rd, link),
		"version":                  serveVersion(vr, "abc", 1, versionToken("abc", 1, 1)),
	}
	want := map[string]string{
		"artifact-and-direct-open": "c49ad3cdfa729f3929d323b6438c20c1691cdca628e64450de7ef601716c795b",
		"widget":                   "ab9149b2290da7b6e683fa98e3c0bf6bab4fe843ebac62c1f26f228f807e1134",
		"share-widget":             "1dcabe84c491f860f62de662b23560d796a6b23f0ac76ce0ab0c9fb145c1d11a",
		"share":                    "02cc830b333ca797556f56853b7f9412a9e7b10b9a843a8acee58d2395522389",
		"version":                  "4e90cdb0866895c172bb498fd78fab4f117aabd14bd9ccd99add095a61e3e311",
	}
	for name, response := range cases {
		body := artifactChannelPattern.ReplaceAllString(response.Body.String(), `var ARTIFACT_CHANNEL = "CHANNEL";`)
		bytes := strings.ReplaceAll(body, link, "PUBLIC-LINK") + "\n" + fmt.Sprint(response.Header())
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(bytes)))
		assert.Equal(t, want[name], got, name)
	}
}
