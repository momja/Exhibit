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
// write, on its resync reply and to the host when asked (Exh-3qkq), and
// nothing else.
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
		"artifact-and-direct-open": "3dceb0d4176db2735c05820833edbaa307dcedea375558892893ce3e58551c8e",
		"widget":                   "9bf58444aeb5b3d307a5fb11c5b8a1bf42127cb4ae5a03899712b6d65a31cbd8",
		"share-widget":             "a099e789ccd3b2a239bc2e51d04a07cd79e52a73bcdb4d608313ed8002d078d9",
		"share":                    "f8907f2b6d29f29c287ee10132d1eeeb9a6248f1b96ab18a7999b8d03378eb9f",
		"version":                  "e2a04d4d5cf154fb070d246834d70cf2de504a355b9fd4e29d2d6989315f76ff",
	}
	for name, response := range cases {
		body := artifactChannelPattern.ReplaceAllString(response.Body.String(), `var ARTIFACT_CHANNEL = "CHANNEL";`)
		bytes := strings.ReplaceAll(body, link, "PUBLIC-LINK") + "\n" + fmt.Sprint(response.Header())
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(bytes)))
		assert.Equal(t, want[name], got, name)
	}
}
