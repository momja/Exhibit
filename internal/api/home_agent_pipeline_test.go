package api

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/homewidget"
	"github.com/stretchr/testify/require"
)

// Keep the provider deterministic while exercising the real Pi process,
// scoped extension, authenticated edit routes, versioning and save events.
func homeAgentTurn(t *testing.T, h *piHarness, session, message string) (string, homeDocument) {
	t.Helper()
	r := h.router
	s := r.cfg.Agent.Get(defaultOwnerID, session)
	require.NotNil(t, s)
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	var since uint64
	if message != "" {
		since = s.AttachmentState().Sequence
		post := doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": message})
		require.Equal(t, 202, post.Code, post.Body.String())
	}
	deadline := time.After(60 * time.Second)
	var saved []string
	for {
		select {
		case event, ok := <-events:
			require.True(t, ok)
			if event.Sequence <= since {
				continue
			}
			var body struct{ Type, ArtifactID string }
			if json.Unmarshal(event.Data, &body) != nil {
				continue
			}
			switch body.Type {
			case "jigsmith_home_widget_saved":
				saved = append(saved, body.ArtifactID)
			case "agent_settled":
				id := s.ArtifactID()
				require.NotEmpty(t, id, "tools %v", h.llm.toolCallNames())
				require.Equal(t, []string{id}, saved, "tools %v", h.llm.toolCallNames())
				got := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
				doc := homeJSON[homeDocument](t, got, 200)
				require.True(t, doc.Compatible)
				require.NotEmpty(t, doc.HomeRevision)
				return id, doc
			}
		case <-deadline:
			t.Fatalf("turn did not settle after tools %v", h.llm.toolCallNames())
		}
	}
}

func TestPiHomeWebBuildFromPlaceholder(t *testing.T) {
	h := newPlatformPiHarness(t)
	id := createArtifact(t, h.router, map[string]any{"title": "Water", "body": "<!doctype html><title>Waiting for its first build</title>"})
	session := startSessionFor(t, h.router, id)
	path := "/api/agent/sessions/" + session
	require.Equal(t, 404, doJSON(t, h.router, "DELETE", path+"?stream_id=older", nil).Code)
	got, doc := homeAgentTurn(t, h, session, "Build this artifact, replacing the placeholder page.\n\nMake me a water tracker with a goal of eight glasses and a one-tap button")
	require.Equal(t, id, got)
	require.Contains(t, artifactBody(t, h.router, id), "water.v1")
	require.Contains(t, doc.Body, "water.v1")
	require.Equal(t, 3, doc.HeadSeq)
	require.Equal(t, 204, doJSON(t, h.router, "DELETE", path+"?stream_id="+h.router.cfg.Agent.Get(defaultOwnerID, session).StreamID, nil).Code)
}

func TestPiHomeWaterAndRevision(t *testing.T) {
	h := newPlatformPiHarness(t)
	session := startSessionFor(t, h.router, "")
	id, first := homeAgentTurn(t, h, session, "Make me a water tracker with a goal of eight glasses and a one-tap button")
	require.Contains(t, artifactBody(t, h.router, id), "water.v1")
	require.Contains(t, artifactBody(t, h.router, id), "addEventListener('storage'")
	require.Equal(t, 2, first.HeadSeq)
	putState(t, h.router, id, "water.v1", `{"glasses":{"2024-03-09":4,"2024-03-10":2},"extra":{"value":12345678901234567890}}`)
	nextID, next := homeAgentTurn(t, h, session, "Make the goal ten and show this week.")
	require.Equal(t, id, nextID)
	require.Equal(t, first.SourceRevision, next.SourceRevision)
	require.NotEqual(t, first.HomeRevision, next.HomeRevision)
	require.Equal(t, 3, next.HeadSeq)
	require.Contains(t, getState(t, h.router, id)["water.v1"], "12345678901234567890")
	require.JSONEq(t, `{"glasses":{"2024-03-09":4,"2024-03-10":2},"extra":{"value":12345678901234567890},"goal":10}`, getState(t, h.router, id)["water.v1"])
	d, err := homewidget.Parse([]byte(next.Body))
	require.NoError(t, err)
	require.Contains(t, d.Layouts["medium"], "days")
	initial, err := homewidget.Parse([]byte(first.Body))
	require.NoError(t, err)
	require.Equal(t, initial.Scope(), d.Scope())
	require.Equal(t, 3, keptConversation(t, h.router, id, session, 2).VersionSeq)
}

func TestPiHomeOneShotReadingAndFollowUp(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	source, err := os.ReadFile("../../dev/samples/reading-list/artifact.html")
	require.NoError(t, err)
	id := createArtifact(t, r, map[string]any{"title": "My books", "body": string(source)})
	path := "/api/artifacts/" + id
	before := artifactBody(t, r, id)
	saved := `{"books":[{"id":"b1","read":142,"pages":190,"title":"Novel","current":true,"status":"reading"}]}`
	putState(t, r, id, "jigsmith.reading-list.v1", saved)
	response := doJSON(t, r, "POST", path+"/home-widget/generate", map[string]string{"prompt": "change the source"})
	job := homeJSON[struct {
		ID string `json:"session_id"`
	}](t, response, 202)
	defer r.cfg.Agent.Close(defaultOwnerID, job.ID)
	gotID, doc := homeAgentTurn(t, h, job.ID, "")
	require.Equal(t, id, gotID)
	require.Contains(t, doc.Body, "jigsmith.reading-list.v1")
	for _, tools := range h.llm.declaredToolSets() {
		for _, name := range tools {
			require.Contains(t, []string{"get_artifact", "get_state", "get_home_widget", "set_home_widget", "get_current_time"}, name)
		}
	}
	session := startSessionFor(t, r, id)
	_, next := homeAgentTurn(t, h, session, "Make the Home Screen progress a ring.")
	require.NotEqual(t, doc.HomeRevision, next.HomeRevision)
	require.Contains(t, next.Body, `"style": "ring"`)
	require.Equal(t, before, artifactBody(t, r, id))
	require.Equal(t, saved, getState(t, r, id)["jigsmith.reading-list.v1"])
}

func TestPiHomeOutsideTemplates(t *testing.T) {
	h := newPlatformPiHarness(t)
	session := startSessionFor(t, h.router, "")
	id, doc := homeAgentTurn(t, h, session, "Make a fictional savings goal with two fixed deposit buttons and a seven-day trend")
	d, err := homewidget.Parse([]byte(doc.Body))
	require.NoError(t, err)
	state := getState(t, h.router, id)
	o := homewidget.Options{Now: time.Now(), Signer: homewidget.Signer{Key: []byte("test")}}
	for i, amount := range []string{"5", "20"} {
		p, err := d.Project(state, o)
		require.NoError(t, err)
		controls := p.Layouts["medium"][1].Children
		require.Len(t, controls, 2)
		c := controls[i].Control
		require.Equal(t, "Log "+amount+" credits", c.Label)
		key, value, err := d.Apply(state, o, c.ActionRef, amount)
		require.NoError(t, err)
		state[key] = value
	}
	p, err := d.Project(state, o)
	require.NoError(t, err)
	require.Equal(t, float64(25), *p.Layouts["large"][0].Number)
	require.Equal(t, []float64{0, 0, 0, 0, 0, 0, 25}, p.Layouts["large"][3].Points)
}
