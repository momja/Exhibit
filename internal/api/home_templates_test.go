package api

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/momja/Jigsmith/internal/homewidget"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestHomeTemplatesMobileAndWeb(t *testing.T) {
	f := newHomeFixture(t)
	owner := f.pair(f.ownerTwo)
	stranger := f.pair(f.ownerOne)
	index := homeJSON[struct{ Templates []homewidget.Starter }](t, f.call(owner, "GET", "/templates", nil), 200)
	require.Len(t, index.Templates, 4)
	require.Equal(t, 200, doWithCookie(t, f.ro, "GET", "/api/home-templates", f.cookieTwo, nil).Code)
	require.Equal(t, 403, doWithToken(t, f.ro, "GET", mobileRoot+"/templates", owner.Widget.Access, nil).Code)
	for _, design := range index.Templates {
		t.Run(design.Kind, func(t *testing.T) {
			in := homewidget.StarterInput{Kind: design.Kind, Title: "New " + design.Title, Goal: design.Goal}
			created := homeJSON[struct{ Tool store.MobileTool }](t, f.call(owner, "POST", "/templates", in), 201).Tool
			require.True(t, created.HasHomeWidget)
			require.Equal(t, in.Title, created.Title)
			base := "/library/" + created.ID
			versions := homeJSON[versionsResponse](t, f.call(owner, "GET", base+"/versions", nil), 200)
			require.Len(t, versions.Versions, 1)
			doc := homeJSON[homeDocument](t, f.call(owner, "GET", base+"/home-widget", nil), 200)
			require.True(t, doc.Compatible)
			require.Equal(t, doc.HomeRevision, versions.Versions[0].HomeRevision)
			for _, suffix := range []string{"/home-widget", "/versions", "/review"} {
				require.Equal(t, 404, f.call(stranger, "GET", base+suffix, nil).Code)
				require.Equal(t, 403, doWithToken(t, f.ro, "GET", mobileRoot+base+suffix, owner.Widget.Access, nil).Code)
			}
			preview := f.call(owner, "POST", base+"/home-widget/preview", homeDraft{Body: doc.Body, ExpectedSource: &doc.SourceRevision})
			require.Equal(t, 200, preview.Code, preview.Body.String())
			require.NotContains(t, preview.Body.String(), "action_ref")
			read := homeJSON[store.HomeResult](t, f.call(owner, "GET", base+"/review", nil), 200)
			require.NotEmpty(t, read.Review.Token)
			require.Equal(t, design.Kind == "daily" || design.Kind == "trend", read.Projection.Status == "ready")
			if design.Goal == 0 {
				return
			}
			control := read.Projection.Layouts["small"][1].Control
			require.Positive(t, control.Preview)
			query := fmt.Sprintf("?simulate=%d&freshness=%s", control.Preview, read.Projection.Freshness)
			simulated := f.call(owner, "GET", base+"/review"+query, nil)
			require.NotContains(t, simulated.Body.String(), "review_token")
			require.NotContains(t, simulated.Body.String(), "action_ref")
			shown := homeJSON[store.HomeResult](t, simulated, 200)
			require.Equal(t, float64(1), *shown.Projection.Layouts["small"][0].Number)
			require.Equal(t, 409, f.call(owner, "GET", base+"/review?simulate=3", nil).Code)
			approve := map[string]string{"artifact_id": created.ID, "review_token": read.Review.Token}
			accepted := homeJSON[store.HomeResult](t, f.call(owner, "POST", "/bindings", approve), 200)
			path := "/bindings/" + accepted.Binding.ID
			command := f.command(owner, path, 0)
			result := homeJSON[store.HomeResult](t, f.call(owner, "POST", path+"/actions", command), 200)
			require.Equal(t, "applied", result.Receipt.Status)
			state := homeJSON[map[string]string](t, doWithCookie(t, f.ro, "GET", "/api/artifacts/"+created.ID+"/state", f.cookieTwo, nil), 200)
			var saved struct{ Glasses map[string]int }
			require.NoError(t, json.Unmarshal([]byte(state["water.v1"]), &saved))
			require.Equal(t, map[string]int{result.Projection.Day: 1}, saved.Glasses)
			require.Equal(t, 403, doWithToken(t, f.ro, "DELETE", mobileRoot+base+"/home-widget", owner.Widget.Access, nil).Code)
			remove := homeDraft{ExpectedHome: &doc.HomeRevision}
			require.Equal(t, 404, f.call(stranger, "DELETE", base+"/home-widget", remove).Code)
			require.Equal(t, 200, f.call(owner, "DELETE", base+"/home-widget", remove).Code)
			restore := base + "/versions/1/restore"
			require.Equal(t, 428, f.call(owner, "POST", restore, nil).Code)
			require.Equal(t, 409, f.call(owner, "POST", restore+"?expected_head=1", nil).Code)
			require.Equal(t, 200, f.call(owner, "POST", restore+"?expected_head=2", nil).Code)
			require.Equal(t, 404, f.call(owner, "GET", path+"/projection", nil).Code)
		})
	}
	require.Equal(t, 422, f.call(owner, "POST", "/templates", homewidget.StarterInput{Kind: "../elsewhere"}).Code)
	require.Equal(t, 400, f.call(owner, "POST", "/templates", map[string]string{"kind": "daily", "html": "<unsafe>"}).Code)
}
