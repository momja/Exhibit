package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

type homeFixture struct {
	t *testing.T
	twoOwnerInstance
	document homeDocument
}

func homeJSON[T any](t *testing.T, w *httptest.ResponseRecorder, status int) T {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	var value T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &value))
	return value
}

func (f homeFixture) edit(method string, body any) *httptest.ResponseRecorder {
	return doWithCookie(f.t, f.ro, method, "/api/artifacts/"+f.artifactTwo+"/home-widget", f.cookieTwo, body)
}

func (f *homeFixture) save(raw string) {
	f.t.Helper()
	change := homeDraft{Body: raw, ExpectedHome: &f.document.HomeRevision, ExpectedSource: &f.document.SourceRevision}
	f.document = homeJSON[homeDocument](f.t, f.edit("PUT", change), 200)
}

func newHomeFixture(t *testing.T) *homeFixture {
	t.Helper()
	f := &homeFixture{t: t, twoOwnerInstance: newTwoOwnerInstance(t)}
	f.document = homeJSON[homeDocument](t, f.edit("GET", nil), 200)
	require.Empty(t, f.document.Body)
	require.NotEmpty(t, f.document.HomeRevision)
	require.Equal(t, 428, f.edit("PUT", homeDraft{}).Code)
	require.Equal(t, 428, f.edit("DELETE", homeDraft{}).Code)
	raw, err := os.ReadFile("../homewidget/examples/water.json")
	require.NoError(t, err)
	f.save(string(raw))
	require.Equal(t, 3, f.document.HeadSeq)
	f.seed(f.ownerTwo, 3)
	return f
}

func (f *homeFixture) seed(owner int64, count int) {
	f.t.Helper()
	raw := `{"glasses":` + strconv.Itoa(count) + `,"goal":8,"notes":"private","balance":9007199254740997}`
	require.NoError(f.t, f.ro.cfg.Store.SetState(context.Background(), store.OwnerID(f.ownerTwo), f.artifactTwo, store.ViewerID(owner), "water.v1", raw))
}

func (f *homeFixture) pair(owner int64) store.MobileGrant {
	f.t.Helper()
	g, err := f.ro.cfg.Store.EnrollDevice(context.Background(), store.MobileEnrollment{Issuer: f.ro.cfg.AppOrigin, OwnerID: owner, Label: "Test iPhone"})
	require.NoError(f.t, err)
	return g
}

func (f *homeFixture) call(g store.MobileGrant, method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	token := g.App.Access
	if strings.HasSuffix(path, "/actions") || strings.HasSuffix(path, "/projection") || strings.Contains(path, "/operations/") || path == "/picker" {
		token = g.Widget.Access
	}
	return doWithToken(f.t, f.ro, method, mobileRoot+path, token, body)
}

func (f *homeFixture) review(g store.MobileGrant) store.HomeResult {
	f.t.Helper()
	w := f.call(g, "GET", "/library/"+f.artifactTwo+"/review", nil)
	require.NotContains(f.t, w.Body.String(), "action_ref")
	require.NotContains(f.t, w.Body.String(), "private")
	return homeJSON[store.HomeResult](f.t, w, 200)
}
func (f *homeFixture) approve(g store.MobileGrant, token string) *httptest.ResponseRecorder {
	return f.call(g, "POST", "/bindings", map[string]string{"artifact_id": f.artifactTwo, "review_token": token})
}

func (f *homeFixture) install(g store.MobileGrant) string {
	f.t.Helper()
	token := f.review(g).Review.Token
	require.NotEmpty(f.t, token)
	result := homeJSON[store.HomeResult](f.t, f.approve(g, token), 200)
	require.Equal(f.t, 409, f.approve(g, token).Code)
	return "/bindings/" + result.Binding.ID
}

func (f *homeFixture) command(g store.MobileGrant, path string, count int) store.HomeCommand {
	f.t.Helper()
	w := f.call(g, "GET", path+"/projection", nil)
	p := homeJSON[store.HomeResult](f.t, w, 200).Projection
	for _, secret := range []string{"water.v1", "notes", "private", "balance", "9007199254740997", "target"} {
		require.NotContains(f.t, w.Body.String(), secret)
	}
	require.Equal(f.t, float64(count), *p.Layouts["small"][0].Number)
	return store.HomeCommand{OperationID: uuid.NewString(), ActionRef: p.Layouts["small"][1].Control.ActionRef, HeadSeq: p.HeadSeq, AccessGeneration: p.AccessGeneration}
}

func TestHomeTwoClientsAndLostReply(t *testing.T) {
	f := newHomeFixture(t)
	a, b := f.pair(f.ownerTwo), f.pair(f.ownerTwo)
	pa, pb := f.install(a), f.install(b)
	ca, cb := f.command(a, pa, 3), f.command(b, pb, 3)
	require.NotEqual(t, ca.ActionRef, cb.ActionRef)
	require.Equal(t, 404, f.call(b, "GET", pa+"/projection", nil).Code)
	require.Equal(t, 409, f.call(a, "POST", pa+"/actions", cb).Code)
	require.Equal(t, 400, f.call(a, "POST", pa+"/actions", map[string]any{"key": "water.v1", "delta": 27}).Code)
	require.Equal(t, 403, doWithToken(t, f.ro, "POST", mobileRoot+pa+"/actions", a.App.Access, ca).Code)
	require.Equal(t, 403, doWithToken(t, f.ro, "POST", mobileRoot+"/bindings", a.Widget.Access, ca).Code)
	require.Equal(t, 401, doWithCookie(t, f.ro, "POST", mobileRoot+pa+"/actions", f.cookieTwo, ca).Code)
	notices := make(chan int64, 6)
	f.ro.cfg.Store.(*store.SQLiteStore).OnStateChange(func(id string, p int64) {
		if id == f.artifactTwo {
			notices <- p
		}
	})
	first := homeJSON[store.HomeResult](t, f.call(a, "POST", pa+"/actions", ca), 200)
	require.Equal(t, 4.0, *first.Projection.Layouts["small"][0].Number)
	latest := homeJSON[store.HomeResult](t, f.call(b, "POST", pb+"/actions", cb), 200)
	require.Equal(t, 5.0, *latest.Projection.Layouts["small"][0].Number)
	require.Greater(t, latest.Receipt.CommittedGeneration, first.Receipt.CommittedGeneration)
	for _, w := range []*httptest.ResponseRecorder{f.call(a, "GET", pa+"/operations/"+ca.OperationID, nil), f.call(a, "POST", pa+"/actions", ca)} {
		replay := homeJSON[store.HomeResult](t, w, 200)
		require.Equal(t, first.Receipt, replay.Receipt)
		require.Equal(t, latest.Projection.DataGeneration, replay.Projection.DataGeneration)
		require.Equal(t, 5.0, *replay.Projection.Layouts["small"][0].Number)
	}
	require.Len(t, notices, 2)
	require.Equal(t, f.ownerTwo, <-notices)
	ca.HeadSeq++
	require.Equal(t, 409, f.call(a, "POST", pa+"/actions", ca).Code)
	ca.HeadSeq--
	require.NoError(t, f.ro.cfg.Store.RevokeDevice(context.Background(), f.ownerTwo, a.Device.ID))
	require.Equal(t, 401, f.call(a, "POST", pa+"/actions", ca).Code)
	require.Equal(t, 401, f.call(a, "GET", pa+"/operations/"+ca.OperationID, nil).Code)
	state, err := f.ro.cfg.Store.GetStateAsViewer(context.Background(), store.ViewerID(f.ownerTwo), f.artifactTwo)
	require.NoError(t, err)
	require.Contains(t, state["water.v1"], `"balance":9007199254740997`)
	require.Contains(t, state["water.v1"], `"notes":"private"`)
}

func TestHomeConcurrentTapsAndIdempotency(t *testing.T) {
	f := newHomeFixture(t)
	a, b := f.pair(f.ownerTwo), f.pair(f.ownerTwo)
	pa, pb := f.install(a), f.install(b)
	ca, cb := f.command(a, pa, 3), f.command(b, pb, 3)
	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 12)
	for range 6 {
		wg.Go(func() { results <- f.call(a, "POST", pa+"/actions", ca) })
		wg.Go(func() { results <- f.call(b, "POST", pb+"/actions", cb) })
	}
	wg.Wait()
	close(results)
	for w := range results {
		require.Equal(t, 200, w.Code, w.Body.String())
	}
	f.command(a, pa, 5)
	ca.OperationID = uuid.NewString()
	require.Equal(t, 200, f.call(a, "POST", pa+"/actions", ca).Code)
	f.command(b, pb, 6)
}

func TestHomeReviewAndGrantFences(t *testing.T) {
	ctx := context.Background()
	f := newHomeFixture(t)
	a, owner := f.pair(f.ownerOne), f.pair(f.ownerTwo)
	reviewPath := "/library/" + f.artifactTwo + "/review"
	require.Equal(t, 404, f.call(a, "GET", reviewPath, nil).Code)
	grant := func() {
		_, err := f.ro.cfg.Store.CreateGrant(ctx, f.ownerTwo, f.artifactTwo, f.ownerOne)
		require.NoError(t, err)
	}
	unshare := func() { require.NoError(t, f.ro.cfg.Store.DeleteGrant(ctx, f.ownerTwo, f.artifactTwo, f.ownerOne)) }
	grant()
	f.seed(f.ownerOne, 17)
	stale := f.review(a)
	require.Equal(t, 17.0, *stale.Projection.Layouts["small"][0].Number)
	require.Equal(t, 409, f.approve(owner, stale.Review.Token).Code)
	unshare()
	grant()
	require.Equal(t, 409, f.approve(a, stale.Review.Token).Code)
	pa, po := f.install(a), f.install(owner)
	private := f.command(a, pa, 17)
	require.Equal(t, 200, f.call(a, "POST", pa+"/actions", private).Code)
	f.command(owner, po, 3)
	review := f.review(a)
	mode := func(m string) {
		require.NoError(t, f.ro.cfg.Store.UpdateArtifact(ctx, f.ownerTwo, f.artifactTwo, map[string]any{"share_state_mode": m}))
	}
	mode("shared")
	require.Equal(t, 409, f.approve(a, review.Review.Token).Code)
	require.Equal(t, 409, f.call(a, "POST", pa+"/actions", private).Code)
	require.Equal(t, pa, f.install(a))
	require.Equal(t, po, f.install(owner))
	shared := f.command(a, pa, 3)
	require.Equal(t, 200, f.call(a, "POST", pa+"/actions", shared).Code)
	f.command(owner, po, 4)
	shared.OperationID = uuid.NewString()
	mode("own")
	require.Equal(t, 409, f.call(a, "POST", pa+"/actions", shared).Code)
	require.Equal(t, pa, f.install(a))
	f.command(a, pa, 18)
	unshare()
	require.Equal(t, 404, f.call(a, "GET", pa+"/projection", nil).Code)
	require.Equal(t, 404, f.call(a, "POST", pa+"/actions", private).Code)
	grant()
	require.Equal(t, 404, f.call(a, "GET", pa+"/projection", nil).Code)
	require.NotEqual(t, pa, f.install(a))
}

func TestHomeEditsRestoreAndRemoval(t *testing.T) {
	f := newHomeFixture(t)
	g := f.pair(f.ownerTwo)
	path := f.install(g)
	original := f.document
	old := f.command(g, path, 3)
	f.save(original.Body)
	require.Equal(t, original, f.document)
	inert := doWithCookie(t, f.ro, "POST", "/api/artifacts/"+f.artifactTwo+"/home-widget/preview", f.cookieTwo, homeDraft{Body: original.Body})
	require.Equal(t, 200, inert.Code, inert.Body.String())
	require.NotContains(t, inert.Body.String(), "action_ref")
	f.save(strings.Replace(original.Body, "Water", "Hydration", 1))
	require.Equal(t, 409, f.edit("PUT", homeDraft{Body: original.Body, ExpectedHome: &original.HomeRevision, ExpectedSource: &original.SourceRevision}).Code)
	require.Equal(t, 409, f.call(g, "POST", path+"/actions", old).Code)
	next := f.command(g, path, 3)
	require.Equal(t, old.AccessGeneration, next.AccessGeneration)
	require.Equal(t, 200, f.call(g, "POST", path+"/actions", next).Code)
	f.save(strings.Replace(f.document.Body, `"by": 1`, `"by": 2`, 1))
	require.Equal(t, 409, f.call(g, "GET", path+"/projection", nil).Code)
	require.Equal(t, path, f.install(g))
	changed := f.command(g, path, 4)
	require.Greater(t, changed.AccessGeneration, old.AccessGeneration)
	restore := func(seq int) {
		w := doWithCookie(t, f.ro, "POST", "/api/artifacts/"+f.artifactTwo+"/versions/"+strconv.Itoa(seq)+"/restore", f.cookieTwo, nil)
		require.Equal(t, 200, w.Code, w.Body.String())
		f.document = homeJSON[homeDocument](t, f.edit("GET", nil), 200)
	}
	restore(original.HeadSeq)
	require.Equal(t, original.Body, f.document.Body)
	require.Equal(t, 409, f.call(g, "POST", path+"/actions", changed).Code)
	require.Equal(t, path, f.install(g))
	f.command(g, path, 3)
	clone := homeJSON[store.Artifact](t, doWithCookie(t, f.ro, "POST", "/api/artifacts/"+f.artifactTwo+"/duplicate", f.cookieTwo, map[string]any{"title": "Clone", "request_id": uuid.NewString(), "copy_data": true}), 201)
	copy := homeJSON[homeDocument](t, doWithCookie(t, f.ro, "GET", "/api/artifacts/"+clone.ID+"/home-widget", f.cookieTwo, nil), 200)
	require.Equal(t, original.Body, copy.Body)
	require.NotEqual(t, original.HomeRevision, copy.HomeRevision)
	require.NotContains(t, f.call(g, "GET", "/bindings", nil).Body.String(), clone.ID)
	require.Equal(t, 204, f.call(g, "POST", path+"/pause", nil).Code)
	require.Equal(t, 409, f.call(g, "GET", path+"/projection", nil).Code)
	require.Equal(t, path, f.install(g))
	require.Equal(t, 204, f.call(g, "DELETE", path, nil).Code)
	require.Equal(t, 404, f.call(g, "GET", path+"/projection", nil).Code)
	require.NotEqual(t, path, f.install(g))
	doc := homeJSON[homeDocument](t, f.edit("DELETE", homeDraft{ExpectedHome: &f.document.HomeRevision}), 200)
	require.Empty(t, doc.Body)
	require.Equal(t, 200, doWithCookie(t, f.ro, "GET", "/api/artifacts/"+f.artifactTwo+"/widget", f.cookieTwo, nil).Code)
	restore(3)
	require.JSONEq(t, `{"bindings":[]}`, f.call(g, "GET", "/bindings", nil).Body.String())
	restore(1)
	require.Empty(t, f.document.Body)
}

func TestHomeOwnerScopeAndSourceCompatibility(t *testing.T) {
	f := newHomeFixture(t)
	for _, method := range []string{"GET", "PUT", "DELETE", "POST"} {
		url := "/api/artifacts/" + f.artifactOne + "/home-widget"
		if method == "POST" {
			url += "/preview"
		}
		require.Equal(t, 404, doWithCookie(t, f.ro, method, url, f.cookieTwo, homeDraft{Body: f.document.Body, ExpectedHome: &f.document.HomeRevision}).Code)
	}
	g := f.pair(f.ownerTwo)
	path := f.install(g)
	stale := f.review(g)
	source := "changed"
	_, err := f.ro.cfg.Store.CommitVersion(context.Background(), f.ownerTwo, f.artifactTwo, store.VersionChange{BodyBlobID: &source})
	require.NoError(t, err)
	require.Equal(t, 409, f.approve(g, stale.Review.Token).Code)
	require.Equal(t, 409, f.call(g, "GET", path+"/projection", nil).Code)
	require.Empty(t, f.review(g).Review.Token)
	doc := homeJSON[homeDocument](t, f.edit("GET", nil), 200)
	require.False(t, doc.Compatible)
	r := homeDraft{Body: doc.Body, ExpectedHome: &doc.HomeRevision, ExpectedSource: &doc.SourceRevision, ConfirmSource: true}
	confirmed := homeJSON[homeDocument](t, f.edit("PUT", r), 200)
	require.True(t, confirmed.Compatible)
	require.Equal(t, doc.HeadSeq, confirmed.HeadSeq)
	require.Equal(t, 409, f.call(g, "GET", path+"/projection", nil).Code)
	require.Equal(t, path, f.install(g))
}
