package api

import (
	"os"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/stretchr/testify/require"
)

func TestHomeOneShotCannotRewriteOrConsent(t *testing.T) {
	r, registry := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Daily", "body": "<html>Daily</html>"})
	other := createArtifact(t, r, map[string]any{"title": "Other", "body": "<html>Other</html>"})
	base := "/api/artifacts/" + id
	raw, err := os.ReadFile("../homewidget/examples/daily.json")
	require.NoError(t, err)
	for _, doc := range []string{agentscope.Home, agentscope.Gallery} {
		g, err := registry.IssueDocument(1, id, "generator", doc)
		require.NoError(t, err)
		path := base + "/" + doc
		otherDoc := agentscope.Home
		if doc == otherDoc {
			otherDoc = agentscope.Gallery
		}
		for _, bad := range [][2]string{
			{"POST", "/api/artifacts"}, {"PATCH", base}, {"DELETE", base}, {"PUT", base + "/state"},
			{"DELETE", base + "/state"}, {"GET", base + "/" + otherDoc}, {"PUT", base + "/" + otherDoc},
			{"GET", "/api/artifacts/" + other + "/" + doc}, {"POST", path + "/generate"}, {"DELETE", path},
			{"POST", base + "/home-widget/preview"}, {"POST", base + "/agent-connections"},
			{"POST", mobileRoot + "/bindings"}, {"POST", mobileRoot + "/bindings/id/actions"},
			{"POST", "/api/agent/sessions"}, {"GET", "/api/devices"},
		} {
			res := doWithToken(t, r, bad[0], bad[1], g.Token(), nil)
			require.Contains(t, []int{401, 403}, res.Code, "%s %s", bad[0], bad[1])
		}
		for _, path := range []string{base, base + "/state", base + "/assets"} {
			require.Equal(t, 200, doWithToken(t, r, "GET", path, g.Token(), nil).Code)
		}
		if doc == agentscope.Home {
			read := homeJSON[homeDocument](t, doWithToken(t, r, "GET", path, g.Token(), nil), 200)
			draft := homeDraft{Body: string(raw), ExpectedHome: &read.HomeRevision, ExpectedSource: &read.SourceRevision, ConfirmSource: true}
			require.Equal(t, 403, doWithToken(t, r, "PUT", path, g.Token(), draft).Code)
			draft.ConfirmSource = false
			require.Equal(t, 200, doWithToken(t, r, "PUT", path, g.Token(), draft).Code)
			require.Equal(t, 409, doWithToken(t, r, "PUT", path, g.Token(), draft).Code)
			require.Equal(t, 403, doWithToken(t, r, "GET", path+"?version=1", g.Token(), nil).Code)
		}
	}
}

func TestMCPHomeReadIsPerArtifactAndPerConnection(t *testing.T) {
	h := newMCPToolsHarness(t)
	peer := h
	peer.session = newMCPHarness(t, h.api)
	other := createArtifact(t, h.r, map[string]any{"title": "Elsewhere", "body": "<html>Other</html>"})
	raw, err := os.ReadFile("../homewidget/examples/daily.json")
	require.NoError(t, err)
	payload := map[string]any{"body": string(raw)}
	read := func(client mcpHarness) string {
		text, failed := client.call(t, "get_home_widget", nil)
		require.False(t, failed, text)
		return text
	}
	save := func(client mcpHarness, body map[string]any, fail bool) string {
		text, failed := client.call(t, "set_home_widget", body)
		require.Equal(t, fail, failed, text)
		return text
	}
	require.Contains(t, read(h), "no Home Screen")
	require.Contains(t, save(peer, payload, true), "get_home_widget")
	save(h, map[string]any{"artifact_id": other, "body": string(raw)}, true)
	read(peer)
	save(h, payload, false)
	require.Contains(t, save(peer, payload, true), "changed")
	require.Contains(t, save(peer, payload, true), "get_home_widget")
	require.Contains(t, read(peer), "water.v1")
	require.Contains(t, h.body(t), "Count")
	source, failed := h.call(t, "get_artifact", nil)
	require.False(t, failed, source)
	_, failed = h.call(t, "write_artifact", map[string]any{"body": "<html><p>revised</p></html>"})
	require.False(t, failed)
	require.Contains(t, save(peer, payload, true), "changed")
	read(peer)
	save(peer, map[string]any{"body": strings.Replace(string(raw), "Water", "Hydration", 1)}, false)
	require.Contains(t, read(peer), "Hydration")
	require.Contains(t, h.body(t), "revised")
}
