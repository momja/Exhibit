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
		"artifact-and-direct-open": "b755b21175918b94a0a3840cf56a81e7710310e5fe681784ce3a80ed3aa3eb3d",
		"widget":                   "f6c61534b9c32d02bc90adeb38a3c9402ba95e06f1eb60ea9cd3211604280893",
		"share-widget":             "f073709dfcc88b981565a63fd47a10604f6d5a4bfe2d6e88536428cf48c2ea36",
		"share":                    "c6edb17829cf6802fb6e5277aacf2691e004a298ca6034409d93f1830cf67136",
		"version":                  "0159ea741269e9f780cc26b8ac7056816aeb349250d3f4ee42227fa08a866cfc",
	}
	for name, response := range cases {
		body := artifactChannelPattern.ReplaceAllString(response.Body.String(), `var ARTIFACT_CHANNEL = "CHANNEL";`)
		bytes := strings.ReplaceAll(body, link, "PUBLIC-LINK") + "\n" + fmt.Sprint(response.Header())
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(bytes)))
		assert.Equal(t, want[name], got, name)
	}
}
