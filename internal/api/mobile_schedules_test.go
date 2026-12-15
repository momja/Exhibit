package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func TestMobileScheduleScopeAndRedaction(t *testing.T) {
	f := newHomeFixture(t)
	owner, stranger := f.pair(f.ownerTwo), f.pair(f.ownerOne)
	s := f.ro.cfg.Store.(store.RelayStore)
	ctx := t.Context()
	job := store.RelaySchedule{ID: uuid.NewString(), ArtifactID: f.artifactTwo, ViewerID: f.ownerTwo, StateKey: "water.v1", URL: "https://private.invalid/never-show", IntervalSeconds: 3600, Enabled: true}
	require.NoError(t, s.PutRelaySchedule(ctx, job, 1))
	require.NoError(t, s.FinishRelaySchedule(ctx, job, 0, "never-show"))
	path := "/library/" + f.artifactTwo + "/schedules"
	result := f.call(owner, "GET", path, nil)
	require.Equal(t, 200, result.Code)
	require.False(t, strings.Contains(result.Body.String(), "never-show"))
	require.Contains(t, result.Body.String(), `"failed":true`)
	require.Contains(t, result.Body.String(), "water.v1")
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		target := path
		if method == http.MethodDelete {
			target += "/" + job.ID
		}
		require.Equal(t, 404, f.call(stranger, method, target, nil).Code)
		require.Equal(t, 403, doWithToken(t, f.ro, method, mobileRoot+target, owner.Widget.Access, nil).Code)
	}
	require.Equal(t, 403, doWithToken(t, f.ro, "GET", "/api/artifacts/"+f.artifactTwo+"/relay-schedules", owner.App.Access, nil).Code)
	require.Contains(t, f.call(owner, "GET", path, nil).Body.String(), job.ID)
	require.Equal(t, 204, f.call(owner, "DELETE", path+"/"+job.ID, nil).Code)
	require.JSONEq(t, `{"schedules":[]}`, f.call(owner, "GET", path, nil).Body.String())
}
