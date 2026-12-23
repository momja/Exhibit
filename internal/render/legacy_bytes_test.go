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
		"artifact-and-direct-open": "9eff22eaac1a2bd0ec3eb84e451fc0fa0451b5bb8b3a641f42db9ffdc54fe3f7",
		"widget":                   "173f81d4e9d926bbe5146ffe1b0b1b24afce51794817f7424a097e0e7c89d9fc",
		"share-widget":             "c7d0f348cbe0b2a71d4cf0186fdfe82118808b649cc6c6ac4776a53c6e517c34",
		"share":                    "0bee6fa6c589ec2873baaad62e38a5f2ea014f189340218b54e7b625123ea2cc",
		"version":                  "856a095102bcc8c08f4f6d5cb754ce5981ea746637255d5e472b84ccb4576d86",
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
