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
// window.jigsmith.ai stand-in and the document channels (Exh-zue3). The random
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
// The phone scroll reporter changed only the artifact and version (Exh-vv0w).
//
// Only the artifact moved when the mark bridge learned to choose what a ring
// fits best (Exh-0n8d).
//
// All five moved when the storage shim began naming its document on every
// write, on its resync reply and to the host when asked, and telling the host
// when a document starts (Exh-3qkq), and nothing else.
//
// Only the owner's live artifact gained preview diagnostics (Exh-nyjz).
// Its new listener uses the same viewer channel as the existing bridge
// and discounts only the edits before an inline failure.
//
// All five moved when Exhibit became Jigsmith and every render gained the
// window.exhibit alias (Exh-i55c). The three with an icon link also got the new
// icon, and the two with the bar script learned to accept its old names.
var artifactChannelPattern = regexp.MustCompile(`var ARTIFACT_CHANNEL = "([^"]+)";`)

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
		"artifact-and-direct-open": "e66309cdd86d75cab8d68dd1bd85df74dbc0ec6bff20936411aa32a3befde9fb",
		"widget":                   "1e5c73ed1faed62c3eaad5c091d883596f1653f40c453c13c4cec131b5b0a03d",
		"share-widget":             "e0b3b841cda7fd129694c5acd3aa3f93d667617015885823c819898e01ce2f30",
		"share":                    "23fbe2da7f8533af19778571a01798a005ab3a4c949c57caae25c7bf4f0bdacf",
		"version":                  "7996b87114f0c2f41c56c00cff7f433b4dc8762f82a334c664cc25d3618d1f73",
	}
	for name, response := range cases {
		body := response.Body.String()
		if match := artifactChannelPattern.FindStringSubmatch(body); match != nil {
			body = strings.ReplaceAll(body, match[1], "CHANNEL")
		}
		bytes := strings.ReplaceAll(body, link, "PUBLIC-LINK") + "\n" + fmt.Sprint(response.Header())
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(bytes)))
		assert.Equal(t, want[name], got, name)
	}
}
