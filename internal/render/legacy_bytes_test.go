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
		"artifact-and-direct-open": "14443af87390efbac0eda0254ce0c568a96f6138f50edfe663e82fbc5ed81a8a",
		"widget":                   "526e074baa3fd13477053722f726b6f5c85ef8fc1f1eb0ee71eb3127f673f2a6",
		"share-widget":             "2d6d9e886e40d1ebc782f221c7a55e548b154fd205a8ceb28df549c676dd84a0",
		"share":                    "95a95da07180e5c142f141639da953befa6bcaaa30ab846e15bcfe15863c9d17",
		"version":                  "40410abd5839919bd366bfef73b98479be45bb674b752a63ec04b2d5d98863d3",
	}
	for name, response := range cases {
		body := artifactChannelPattern.ReplaceAllString(response.Body.String(), `var ARTIFACT_CHANNEL = "CHANNEL";`)
		bytes := strings.ReplaceAll(body, link, "PUBLIC-LINK") + "\n" + fmt.Sprint(response.Header())
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(bytes)))
		assert.Equal(t, want[name], got, name)
	}
}
