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
		"artifact-and-direct-open": "05cd9f7388efad3d7c82ee2660807c6e28c74aa4cb13cdcebaa6055c047221a1",
		"widget":                   "9f0d692319a6ad19e2d94c6cf1cea63721e74ca7130a98ea34ee593048d497bc",
		"share-widget":             "94b0683d5a6b51dabf24ebf68ea19d44920969df1d98a634be65e94ff8c8008d",
		"share":                    "78f7bbe2ca32f0e90398d4e466c670472605506b9839838b965cb48b693143ac",
		"version":                  "f00c65eac9c695ba93d475f4a47f7a142ae5ae49269ab64b2f0f7d5d4ceb16ab",
	}
	for name, response := range cases {
		body := artifactChannelPattern.ReplaceAllString(response.Body.String(), `var ARTIFACT_CHANNEL = "CHANNEL";`)
		bytes := strings.ReplaceAll(body, link, "PUBLIC-LINK") + "\n" + fmt.Sprint(response.Header())
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(bytes)))
		assert.Equal(t, want[name], got, name)
	}
}
