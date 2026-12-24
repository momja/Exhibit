package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/logging"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/origin"
	"github.com/momja/Jigsmith/internal/scanner"
	"github.com/momja/Jigsmith/internal/snapshot"
	"github.com/momja/Jigsmith/internal/store"
	"golang.org/x/net/html"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	// Marks this sentence as ours: mutation readers trust a 5xx reason
	// only under this mark, never a proxy's bare status phrase.
	exhibitcompat.SetHeader(w.Header(), "X-Jigsmith-Error", "true")
	writeJSON(w, status, map[string]string{"error": msg})
}

// serverError keeps diagnostics in the log. Private routes also omit the
// original error and user-supplied path from the log.
func serverError(w http.ResponseWriter, r *http.Request, label string, err error) {
	if route := logging.PrivateRoute(r); route != "" {
		slog.ErrorContext(r.Context(), label, "method", r.Method, "path", route, "error_type", fmt.Sprintf("%T", err))
		writeError(w, http.StatusInternalServerError, messages.Text(requestLocale(r), "server.api.artifacts.requestFailed"))
		return
	}
	slog.ErrorContext(r.Context(), label,
		slog.String("err", err.Error()),
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
	)
	http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.requestFailed"), http.StatusInternalServerError)
}

// writeArtifactError maps a store error from an artifact mutation to a
// response. ErrNotFound becomes 404, never 403: the store reports an id
// outside the caller's library exactly as it reports one that doesn't exist,
// and the handler must not undo that by answering differently (av-ep8k).
func writeArtifactError(w http.ResponseWriter, r *http.Request, label string, err error) {
	if errors.Is(err, store.ErrConnectionSharing) {
		connectionError(w, err)
		return
	}
	var resource, message string
	switch {
	case errors.Is(err, store.ErrSourceChanged):
		resource, message = "source", messages.Text(requestLocale(r), "server.api.artifacts.sourceConflict")
	case errors.Is(err, store.ErrWidgetChanged):
		// Keep the resource and code stable for clients that edit glances.
		resource, message = "widget", messages.Text(requestLocale(r), "server.api.artifacts.glanceConflict")
	}
	if resource != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": message, "code": resource + "_conflict", "resource": resource})
		return
	}
	var quota *storageQuotaError
	if errors.As(err, &quota) {
		quota.respond(w, r)
		return
	}
	if errors.Is(err, store.ErrActionRequired) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": messages.Text(requestLocale(r), "server.api.artifacts.actionRequired"), "code": "action_required"})
		return
	}
	if errors.Is(err, store.ErrStateChanged) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": messages.Text(requestLocale(r), "server.api.artifacts.dataChanged"), "code": "state_changed"})
		return
	}
	if errors.Is(err, store.ErrVersionChanged) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": messages.Text(requestLocale(r), "server.api.artifacts.versionChanged"), "code": "version_changed"})
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return
	}
	if errors.Is(err, store.ErrNotUpdatable) {
		http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.fieldReadOnly"), http.StatusBadRequest)
		return
	}
	serverError(w, r, label, err)
}

func (ro *Router) listArtifacts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := store.ListOptions{
		OwnerID: ownerIDFromCtx(r.Context()),
		Query:   q.Get("q"),
		Offset:  0,
		Limit:   50,
	}
	if l := q.Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil {
			opts.Limit = n
		}
	}
	if o := q.Get("offset"); o != "" {
		if n, err := strconv.Atoi(o); err == nil {
			opts.Offset = n
		}
	}
	if tags := q.Get("tags"); tags != "" {
		opts.Tags = strings.Split(tags, ",")
	}
	if cols := q.Get("collections"); cols != "" {
		opts.Collections = strings.Split(cols, ",")
	}

	artifacts, err := ro.cfg.Store.ListArtifacts(r.Context(), opts)
	if err != nil {
		serverError(w, r, "list artifacts", err)
		return
	}
	if artifacts == nil {
		artifacts = []*store.Artifact{}
	}
	writeJSON(w, http.StatusOK, artifacts)
}

type createArtifactRequest struct {
	Title            string     `json:"title"`
	Body             string     `json:"body"`
	URL              string     `json:"url"`
	Snapshot         bool       `json:"snapshot"`
	Tier             store.Tier `json:"tier"`
	NetworkAllowlist []string   `json:"network_allowlist"`
}

// extractTitle pulls the text content of the first <title> element from HTML.
func extractTitle(body string) string {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return ""
	}
	var title string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "title" && n.FirstChild != nil {
			title = n.FirstChild.Data
			return
		}
		for c := n.FirstChild; c != nil && title == ""; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return strings.TrimSpace(title)
}

type createArtifactResponse struct {
	*mcpSourceMetadata
	Artifact         *store.Artifact   `json:"artifact"`
	NetworkFootprint []string          `json:"network_footprint"`
	NetworkWarnings  []scanner.Warning `json:"network_warnings"`
	Snapshot         *snapshotReport   `json:"snapshot,omitempty"`
	RenderURL        string            `json:"render_url"`
}

// snapshotReport tells the caller what the snapshot transform did with their
// URL ingest: which assets were vendored into the document, which references
// still point at the network, and which assets could not be inlined. Partial
// failure is data here, never an ingest error — the user always gets a usable
// artifact plus this report (exhibit-lwb.6). ResidualOrigins duplicates the
// response's network_footprint so the report is self-contained; those origins
// feed the same explicit-approval flow and never seed the allowlist.
type snapshotReport struct {
	Applied         bool              `json:"applied"`
	Error           string            `json:"error,omitempty"` // why Applied is false
	VendoredURLs    []string          `json:"vendored_urls"`
	VendoredBytes   int64             `json:"vendored_bytes"`
	ResidualOrigins []string          `json:"residual_origins"`
	Failures        []snapshotFailure `json:"failures,omitempty"`
}

// snapshotFailure identifies a file left at its original address. An
// asset_store failure covers the whole batch and has no file reference.
type snapshotFailure struct {
	Ref    string `json:"ref"`
	URL    string `json:"url,omitempty"`
	Kind   string `json:"kind"`
	Detail string `json:"detail,omitempty"`
}

// newSnapshotFetcher builds the bounded asset fetcher for one snapshot run.
// It is a seam for ingest tests, which swap in snapshot.NewFetcherForTests:
// the production fetcher's SSRF dial guard refuses non-public addresses, and
// httptest fixture servers live on loopback.
var newSnapshotFetcher = func(pageURL string) (*snapshot.Fetcher, error) {
	return snapshot.NewFetcher(pageURL, snapshot.DefaultLimits())
}

// snapshotBody vendors body's external assets into the document so the stored
// artifact is self-contained (exhibit-lwb). It never fails the ingest: on a
// transform-level error the original body comes back with Applied=false and
// the caller's <base href> fallback keeps relative references resolving, while
// per-asset failures are recorded in the report with the rest of the page
// still vendored. ResidualOrigins is left for the caller, which computes it
// from the final document.
// Vendored payloads come back separately, to be stored as blobs of their own
// once the artifact row exists rather than folded into the body. They arrive by
// two routes, because the two passes cannot substitute the same way: the markup
// walker rewrites its references through `sink` as it goes (an <img src> is not
// fetch-loaded, so there is nothing to intercept), while the runtime pass leaves
// the document untouched and is redirected at render.
func snapshotBody(ctx context.Context, pageURL, body string, sink snapshot.AssetSink) (string, []snapshot.RuntimeAsset, *snapshotReport) {
	var assets []snapshot.RuntimeAsset
	report := &snapshotReport{VendoredURLs: []string{}}
	f, err := newSnapshotFetcher(pageURL)
	if err != nil {
		report.Error = err.Error()
		return body, nil, report
	}
	out, fetchErrs, err := snapshot.InlineHTMLAssets(ctx, f, body, sink)
	if err != nil {
		report.Error = err.Error()
		return body, nil, report
	}
	// Second pass, on the same fetcher so both share one budget, one dedupe
	// cache and one Vendored() total: collect the binary payloads the page
	// fetches from JavaScript, which the markup walker above cannot see.
	//
	// Unlike the markup pass this one does not touch the document (av-20fk).
	// The payloads become blobs of their own and the render surface injects
	// the manifest that redirects the fetch, so the stored body keeps the
	// literals it was ingested with. A transform error here is not fatal
	// either — keep the markup-vendored document and report the failures.
	if collected, runtimeErrs, rerr := snapshot.CollectRuntimeAssets(ctx, f, out); rerr == nil {
		assets = collected
		fetchErrs = append(fetchErrs, runtimeErrs...)
	} else {
		report.Error = rerr.Error()
	}
	report.Applied = true
	report.VendoredURLs, report.VendoredBytes = f.Vendored()
	for _, fe := range fetchErrs {
		fail := snapshotFailure{Ref: fe.Ref, URL: fe.URL, Kind: string(fe.Kind)}
		if fe.Err != nil {
			fail.Detail = fe.Err.Error()
		}
		report.Failures = append(report.Failures, fail)
	}
	return out, assets, report
}

// persistRuntimeAssets stores each collected payload as its own blob and makes
// them the artifact's current asset generation, draining whatever the previous
// generation left behind.
//
// It runs after the artifact row exists, because an asset row references it.
// A failure here is reported but never fails the ingest: the artifact is
// already stored and usable, and an asset that did not land shows up the same
// way an un-vendored one always has — the page's own fetch reaches the network
// and the allowlist governs it.
func (ro *Router) persistRuntimeAssets(ctx context.Context, ownerID int64, artifactID string, collected []snapshot.RuntimeAsset) error {
	if len(collected) == 0 {
		return nil
	}
	generationID, err := store.NewGenerationID()
	if err != nil {
		return err
	}

	// Content-addressed per owner, so one library that loads the same wasm
	// from two artifacts stores it once — and so deleting one owner's account
	// can never reach another's bytes.
	blobIDs := make([]string, len(collected))
	for i, c := range collected {
		blobIDs[i] = store.AssetBlobID(ownerID, c.Body)
	}
	if ro.cfg.Entitlements.Enforced {
		defer func() {
			if err := ro.reclaimBlobs(context.WithoutCancel(ctx), blobIDs); err != nil {
				slog.WarnContext(ctx, "reclaim staged ingest assets", slog.String("err", err.Error()))
			}
		}()
	}

	// Held from the first byte written to the commit that references it. A
	// content address is exactly the id the deletion queue may be holding from
	// an earlier generation, and the drain's recheck-then-unlink is not atomic
	// with respect to this write: without the lock a drain can pass its
	// recheck, watch this ingest commit, and then delete the payload the new
	// row names (store/bloblock.go). The reclaim below is deliberately outside
	// it — that is the drain, and it takes the same locks.
	queued, err := func() ([]string, error) {
		unlock := ro.cfg.Store.LockBlobs(blobIDs...)
		defer unlock()
		if ro.cfg.Entitlements.Enforced {
			if _, err := ro.cfg.Store.QueueUnreferencedBlobs(ctx, blobIDs); err != nil {
				return nil, err
			}
		}

		rows, err := ro.writeRuntimeAssets(ctx, ownerID, collected)
		if err != nil {
			return nil, err
		}
		return ro.cfg.Store.ReplaceArtifactAssets(ctx, ownerID, artifactID, generationID, rows)
	}()
	if err != nil {
		return err
	}
	// Logged, not returned: the superseded bytes are still condemned in the
	// queue and the next startup finishes the job, so failing the ingest over
	// them would trade a stored artifact for a delayed unlink.
	if err := ro.reclaimBlobs(ctx, queued); err != nil {
		slog.WarnContext(ctx, "reclaim superseded asset blobs",
			slog.String("artifact_id", artifactID), slog.String("err", err.Error()))
	}
	return nil
}

// writeRuntimeAssets stages asset blobs without changing any artifact rows.
// The caller holds the blob locks through the transaction that references them.
func (ro *Router) writeRuntimeAssets(ctx context.Context, ownerID int64, collected []snapshot.RuntimeAsset) ([]store.ArtifactAsset, error) {
	rows := make([]store.ArtifactAsset, 0, len(collected))
	for _, c := range collected {
		// The markup pass already minted one, because the URL it wrote into
		// the document contains it; the runtime pass takes one here.
		assetID := c.AssetID
		if assetID == "" {
			minted, err := store.NewAssetID()
			if err != nil {
				return nil, err
			}
			assetID = minted
		}
		// Through the write funnel like every other blob, so the payload is
		// charged to whoever stored it (av-fw1b). An asset is the one blob
		// whose length is not the artifact's own, and it is by far the
		// largest — a vendored wasm module is most of what a snapshot
		// weighs — so a write that skipped the funnel here would leave the
		// number wrong by more than everything else combined.
		blobID := store.AssetBlobID(ownerID, c.Body)
		if err := ro.putBlob(ctx, blobID, bytes.NewReader(c.Body)); err != nil {
			return nil, fmt.Errorf("store asset %s: %w", c.SourceURL, err)
		}
		rows = append(rows, store.ArtifactAsset{
			ID:          assetID,
			SourceURL:   c.SourceURL,
			BlobID:      blobID,
			ContentType: c.ContentType,
			SizeBytes:   int64(len(c.Body)),
		})
	}
	return rows, nil
}

func (ro *Router) createArtifact(w http.ResponseWriter, r *http.Request) {
	var req createArtifactRequest
	setup, ok := ro.decodeArtifactSave(w, r, &req)
	if !ok {
		return
	}

	// Fetch from URL if no body provided
	if req.URL != "" && req.Body == "" {
		resp, err := http.Get(req.URL) //nolint:noctx
		if err != nil {
			slog.WarnContext(r.Context(), "ingest fetch failed", slog.String("url", req.URL), slog.String("err", err.Error()))
			http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.failedToFetchURL", "error", err.Error()), http.StatusBadRequest)
			return
		}
		defer resp.Body.Close()
		fetched, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
		if err != nil {
			http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.failedToReadURLContent", "error", err.Error()), http.StatusBadRequest)
			return
		}
		req.Body = string(fetched)
		if req.Title == "" {
			if t := extractTitle(req.Body); t != "" {
				req.Title = t
			} else {
				req.Title = req.URL
			}
		}
	}

	if req.Body == "" {
		http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.bodyUrlRequired"), http.StatusBadRequest)
		return
	}
	if req.Snapshot && req.URL == "" {
		http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.snapshotRequiresSourceUrl"), http.StatusBadRequest)
		return
	}
	if req.Tier == 0 {
		req.Tier = store.Tier1
	}

	// The artifact id is minted here rather than after the transform, because
	// the markup pass rewrites references to their final asset URLs as it
	// walks — and those URLs contain this id. Nothing is persisted under it
	// until PutArtifact below, so an ingest that fails leaves nothing behind.
	ownerID := ownerIDFromCtx(r.Context())
	id := uuid.New().String()

	var snapReport *snapshotReport
	var runtimeAssets []snapshot.RuntimeAsset
	collector := newAssetCollector(ro.cfg.RenderOrigin, id)
	if req.Snapshot {
		req.Body, runtimeAssets, snapReport = snapshotBody(r.Context(), req.URL, req.Body, collector.sink)
	}

	// Relative references that survive ingest would otherwise resolve against
	// the render origin. The injected base points them at the source site. A
	// page that declares its own base keeps it.
	if req.URL != "" {
		req.Body = snapshot.InjectBaseHref(req.Body, req.URL)
	}
	// Scan the body as it will be stored, so ingest and later edits resolve
	// relatives through the same base.
	footprint := networkFootprint(req.Body, ro.cfg.RenderOrigin)
	if snapReport != nil {
		snapReport.ResidualOrigins = footprint
	}

	blobID := uuid.New().String()
	collected := collector.merge(runtimeAssets)
	unlock, err := ro.beginStorageWrite(r.Context(), ownerID, snapshotStorageBlobs(ownerID, blobID, req.Body, collected))
	if err != nil {
		writeArtifactError(w, r, "check artifact storage quota", err)
		return
	}
	defer unlock()

	// The allowlist holds only origins the user has explicitly approved; it is
	// NEVER seeded from the scan. The scanned footprint is returned to the
	// caller (network_footprint) as transparency so the user can review and
	// approve origins before any network access is granted. Until an origin is
	// approved the render CSP stays connect-src 'none' and the artifact is
	// network-inert. See spec §6.2 ("Nothing is rendered with network access
	// until they decide").
	// Whatever the caller approved must be an origin before it is stored: the
	// allowlist is pasted verbatim into the render CSP, where a path-bearing or
	// oddly-spelled entry means something other than what the approval UI showed
	// (av-i7hd). Rejecting names the value so the client can point at it.
	allowlist, err := origin.NormalizeOrigins(req.NetworkAllowlist)
	if err != nil {
		// JSON, like every other client-facing error the gallery pages read:
		// the page shows data.error, so the named entry reaches the user.
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// After normalization, because that is what makes the comparison exact.
	// Dropped rather than refused: an allow row for the render origin would
	// widen the CSP from this artifact's own asset path to the whole origin
	// (withoutRenderOrigin), and a client that sent one was echoing a
	// footprint rather than asking for cross-artifact reach.
	allowlist = ro.withoutRenderOrigin(allowlist)

	now := time.Now().UTC()
	a := &store.Artifact{
		ID:               id,
		OwnerID:          ownerID,
		Title:            req.Title,
		SourceBlobID:     blobID,
		SourceURL:        req.URL,
		Tier:             req.Tier,
		NetworkAllowlist: allowlist,
		CreatedAt:        now,
		UpdatedAt:        now,
		SourceText:       store.ExtractSearchText(req.Body),
		InitialSetup:     setupForSource(r, setup, true, footprint),
	}
	// An agent that creates an artifact is the author of its first version; an
	// ordinary ingest leaves the default ("initial").
	if g := agentGrantFromCtx(r.Context()); g != nil {
		a.Provenance = versionProvenance(r, store.VersionInitial)
	}

	if err := ro.storeInitialArtifact(r.Context(), a, req.Body); err != nil {
		serverError(w, r, "store artifact", err)
		return
	}

	a.SourceRevision = store.ContentRevision(a.SourceBlobID)
	a.WidgetRevision = store.ContentRevision(a.WidgetBlobID)

	// Assets go after the row they reference. Never fatal (av-20fk): a
	// payload that did not land leaves the page's own fetch to reach the
	// network, which is exactly where it was before any of this existed.
	if err := ro.persistRuntimeAssets(r.Context(), ownerID, id, collected); err != nil {
		slog.WarnContext(r.Context(), "store runtime assets",
			slog.String("artifact_id", id), slog.String("err", err.Error()))
		if snapReport != nil {
			snapReport.Failures = append(snapReport.Failures, snapshotFailure{
				Kind: "asset_store", Detail: err.Error(),
			})
		}
	}

	// A create-mode agent session binds here, to the id this handler just
	// wrote (av-e0yj). Binding from the row rather than from the tool result
	// the model sees is what makes the scope unforgeable; from here the
	// session's credential reaches this artifact and nothing else.
	if g := agentGrantFromCtx(r.Context()); g != nil && !g.Scope().Library {
		g.BindArtifact(id)
		slog.InfoContext(r.Context(), "agent session bound to the artifact it created",
			slog.String("artifact_id", id))
	}

	slog.DebugContext(r.Context(), "artifact created",
		slog.String("id", id),
		slog.String("title", req.Title),
		slog.Int("body_bytes", len(req.Body)),
		slog.Any("footprint", footprint),
		slog.Any("allowlist", allowlist),
		slog.Int("tier", int(req.Tier)),
	)

	resp := createArtifactResponse{
		mcpSourceMetadata: ro.mcpSaveReceipt(r.Context(), a, req.Body, a.InitialSetup),
		Artifact:          a,
		NetworkFootprint:  footprint,
		NetworkWarnings:   scanner.Warnings(req.Body, req.URL),
		Snapshot:          snapReport,
		RenderURL:         ro.cfg.RenderOrigin + "/a/" + id,
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (ro *Router) getArtifact(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")
	ownerID := ownerIDFromCtx(r.Context())
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "get artifact", err)
		return
	}
	if a == nil {
		slog.DebugContext(r.Context(), "artifact not found", slog.String("id", id))
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return
	}

	// Attach the artifact body if requested.
	includeBody := r.URL.Query().Get("body") == "true"
	var body string
	if includeBody {
		rc, err := ro.cfg.Blob.Get(r.Context(), a.SourceBlobID)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.artifacts.sourceBodyNotFound"))
			} else {
				serverError(w, r, "get source body", err)
			}
			return
		}
		data, readErr := io.ReadAll(rc)
		rc.Close()
		if readErr != nil {
			serverError(w, r, "read source body", readErr)
			return
		}
		body = string(data)
	}
	meta, err := ro.mcpSourceResponse(r.Context(), a, body, nil)
	if err != nil {
		writeArtifactError(w, r, "load artifact setup", err)
		return
	}
	type artifactResponse struct {
		*store.Artifact
		*mcpSourceMetadata
		Body             *string            `json:"body,omitempty"`
		NetworkWarnings  *[]scanner.Warning `json:"network_warnings,omitempty"`
		NetworkFootprint *[]string          `json:"network_footprint,omitempty"`
	}
	resp := artifactResponse{Artifact: a, mcpSourceMetadata: meta}
	if includeBody {
		warnings := scanner.Warnings(body, a.SourceURL)
		resp.Body, resp.NetworkWarnings = &body, &warnings
		// The owner's edit page rebuilds its site review from this
		// footprint after a save whose answer was lost (the same scan
		// a PATCH answer carries). It is the owner's read only: an
		// agent grant gets its body without the footprint.
		if p := principalFromCtx(r.Context()); p.Kind != PrincipalAgentGrant && p.Kind != PrincipalPublic && !p.ReadOnly {
			footprint := networkFootprint(body, ro.cfg.RenderOrigin)
			if footprint == nil {
				footprint = []string{}
			}
			resp.NetworkFootprint = &footprint
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (ro *Router) updateArtifact(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")
	ownerID := ownerIDFromCtx(r.Context())

	var updates map[string]any
	setup, ok := ro.decodeArtifactSave(w, r, &updates)
	if !ok {
		return
	}

	if grant := agentGrantFromCtx(r.Context()); grant != nil && grant.Scope().Document == agentscope.ThemeSource {
		_, edits := updates["edits"]
		_, revision := updates["expected_source_revision"]
		if !edits || !revision || len(updates) != 2 {
			writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.artifacts.themeUpdateEditsOnly"))
			return
		}
	}

	// An agent session may rewrite its own artifact's body, but it may not
	// decide whose state rows a recipient writes. That is a sharing-policy
	// answer — one board or several — reserved for the owner, for the same
	// reason shares and origin decisions are outside the grant's reach
	// (middleware.go:agentSubResources). The key's presence is the refusal,
	// whatever its value: a session that could set it could also flip it.
	if _, ok := updates["share_state_mode"]; ok && principalFromCtx(r.Context()).Kind == PrincipalAgentGrant {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.shareStateModeSetArtifactS"))
		return
	}
	// Portable-UI look (mct-4egj): the owner's presentation decision, never an
	// agent's. Presence is the refusal, as with share_state_mode.
	if v, ok := updates["look"]; ok {
		if principalFromCtx(r.Context()).Kind == PrincipalAgentGrant {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.lookSetByOwner"))
			return
		}
		mode, isString := v.(string)
		if !isString || !store.ValidLook(mode) {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.lookUnsupported"))
			return
		}
	}

	// The capability-bridge approval flags are strict booleans; reject anything
	// else up front so a bad PATCH is a 400, not a stored value that later
	// fails to scan. The list is store.ApprovalColumns rather than a literal
	// repeated here: the store refuses a non-bool for exactly these columns, and
	// a capability added to one list but not the other would be accepted by this
	// handler and then rejected (or stored) one layer down.
	for _, field := range store.ApprovalColumns {
		if v, ok := updates[field]; ok {
			if _, isBool := v.(bool); !isBool {
				http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.fieldMustBeBoolean", "field", field), http.StatusBadRequest)
				return
			}
		}
	}

	// AI is the one approval that spends money — the viewer's — so it is the
	// owner's own decision in Jigsmith's chrome, never an agent's (Exh-zbwk).
	if _, ok := updates["inference_approved"]; ok {
		if principalFromCtx(r.Context()).Kind == PrincipalAgentGrant {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.inferenceApprovedSetArtifactSOwner"))
			return
		}
		if !ro.fromAppPage(r) {
			writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.artifacts.inferenceApprovedSetOnlyJigsmithItself"))
			return
		}
		// The bridge supplies its page-load identity. The manual editor can
		// save this field on an artifact owned by the current account.
		if r.Header.Get(inferenceChannelHeader) != "" && !ro.inferenceViewerMatches(r, id) {
			writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.artifacts.reloadPageChangeAIApprovalSigned"))
			return
		}
	}
	// Switching the allowlist off is the widest network grant an artifact can
	// hold (Exh-rxbp), so like inference_approved it is the owner's decision in
	// Jigsmith's own chrome: never an agent's, and never a cross-site request's.
	if v, ok := updates["network_unrestricted"]; ok {
		if _, isBool := v.(bool); !isBool {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.networkUnrestrictedBoolean"))
			return
		}
		if principalFromCtx(r.Context()).Kind == PrincipalAgentGrant {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.networkUnrestrictedSetArtifactSOwner"))
			return
		}
		if !ro.fromAppPage(r) {
			writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.artifacts.networkUnrestrictedSetOnlyJigsmithItself"))
			return
		}
	}
	// Keeping saved data from agents (Exh-uf6a) is decided by the owner in
	// Jigsmith's own page. An agent that could clear it would hand itself the
	// data it was kept from.
	if v, ok := updates["agent_state_private"]; ok {
		if _, isBool := v.(bool); !isBool {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.agentStatePrivateBoolean"))
			return
		}
		if principalFromCtx(r.Context()).Kind == PrincipalAgentGrant {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.agentStatePrivateSetByOwner"))
			return
		}
		if !ro.fromAppPage(r) {
			writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.artifacts.agentStatePrivateSetOnlyJigsmithItself"))
			return
		}
	}
	if v, ok := updates["share_attribution"]; ok {
		if principalFromCtx(r.Context()).Kind == PrincipalAgentGrant {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.shareAttributionSetOwner"))
			return
		}
		mode, isString := v.(string)
		if !isString || !store.ValidShareAttribution(mode) {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.shareAttributionInheritShowHide"))
			return
		}
	}
	// The render path branches on this enum to choose whose state rows a
	// recipient writes. Reject an unrecognized mode here and in the store.
	if v, ok := updates["share_state_mode"]; ok {
		mode, isString := v.(string)
		if !isString || !store.ValidShareStateMode(mode) {
			writeError(w, http.StatusBadRequest,
				`share_state_mode must be "`+store.ShareStateOwn+`" or "`+store.ShareStateShared+`"`)
			return
		}
	}

	// The allowlist goes through the same origin normalization as ingest, for
	// the same reason: this is the single write path, and the values land in a
	// CSP header (av-i7hd). A rejected entry is named in the 400 so the edit
	// page can point at the row the user typed.
	if v, ok := updates["network_allowlist"]; ok {
		raw, ok := allowlistStrings(v)
		if !ok {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.networkAllowlistArrayStrings"))
			return
		}
		normalized, err := origin.NormalizeOrigins(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		updates["network_allowlist"] = ro.withoutRenderOrigin(normalized)
	}

	// Verify the artifact exists *in this owner's library*. Another owner's
	// id reads back as nil here, exactly like an unknown one, so the 404
	// below reveals nothing about which ids exist (av-ep8k).
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "get artifact for update", err)
		return
	}
	if a == nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return
	}

	if !ro.expandSourceEdits(w, r, a, updates, false) {
		return
	}
	if body, _ := updates["body"].(string); setup != nil && body == "" {
		writeError(w, http.StatusBadRequest, "Include setup with a nonempty body or source edits and expected_source_revision.")
		return
	}
	_, bodyPresent := updates["body"]
	_, preconditionPresent := updates["expected_source_revision"]
	_, setupPreconditionPresent := updates["expected_setup_revision"]
	expected, ok := contentPrecondition(w, r, updates, "expected_source_revision", a.SourceRevision, bodyPresent || setupPreconditionPresent)
	if !ok {
		return
	}
	delete(updates, "expected_source_revision")
	if _, changing := updates["agent_state_private"]; changing && ro.cfg.Agent != nil {
		resume := ro.cfg.Agent.PauseDiagnostics(id)
		defer resume()
	}
	// The AI bridge answers one first-use prompt. Keep it separate from a
	// settings save, which can deliberately replace earlier decisions.
	runtimeAI := r.Header.Get(inferenceChannelHeader) != "" && updates["inference_approved"] == true
	if runtimeAI && len(updates) != 1 {
		writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.accessReview.changed"))
		return
	}
	var savedBodyBlobID string

	// Handle body update: read the previous body (so the post-edit can be diffed
	// against it), and when the body actually changed record it as a new
	// version. The previous body is never overwritten — the version history
	// names it — so the new one goes to a blob of its own.
	var newBody, oldBody string
	var savedSetup *store.ArtifactSetup
	var footprint []string
	bodySet, baselineLost := false, false
	if bodyVal, ok := updates["body"]; ok {
		if bodyStr, ok := bodyVal.(string); ok && bodyStr != "" {
			newBody = bodyStr
			bodySet = true
			// Read the previous body so the edit dialog can tell whether the
			// network footprint actually changed. A missing body can't be
			// compared, but this rewrite repairs it, so go ahead and report the
			// footprint as changed. Any other read failure aborts before anything
			// is written. (av-wu9d)
			rc, gerr := ro.cfg.Blob.Get(r.Context(), a.SourceBlobID)
			switch {
			case errors.Is(gerr, fs.ErrNotExist):
				baselineLost = true
				slog.WarnContext(r.Context(), "previous artifact body missing; rewriting with no footprint baseline",
					slog.String("id", id), slog.String("blob_id", a.SourceBlobID))
			case gerr != nil:
				serverError(w, r, "read previous artifact body", gerr)
				return
			default:
				prev, perr := io.ReadAll(rc)
				rc.Close()
				if perr != nil {
					serverError(w, r, "read previous artifact body", perr)
					return
				}
				oldBody = string(prev)
			}
			// Even an identical body must validate the read snapshot atomically.
			changed := baselineLost || newBody != oldBody
			expectedSetup, ok := ro.mcpSetupPrecondition(w, r, a, updates, setup != nil, changed)
			if !ok {
				return
			}
			metadata := make(map[string]any, len(updates))
			for key, value := range updates {
				if key != "body" {
					metadata[key] = value
				}
			}
			if changed || setup != nil {
				footprint = networkFootprint(newBody, ro.cfg.RenderOrigin)
			}
			savedSetup = setupForSource(r, setup, changed, footprint)
			version, err := ro.storeVersionContent(r.Context(), ownerID, id, newBody, false, store.VersionChange{
				Provenance: versionProvenance(r, store.VersionEdit), ExpectedSourceRevision: expected,
				CheckOnly: !changed, Updates: metadata, Setup: savedSetup, ExpectedSetupRevision: expectedSetup,
			})
			if err != nil {
				writeArtifactError(w, r, "record artifact version", err)
				return
			}
			savedBodyBlobID = version.BodyBlobID
			if savedSetup != nil {
				ro.setupFeed.Publish(id, ownerID)
			}
		}
		delete(updates, "body")
	}

	if !bodySet {
		if runtimeAI {
			if !ro.approveRuntimePrompt(w, r, id, "ai") {
				return
			}
		} else if bodyPresent || preconditionPresent || setupPreconditionPresent {
			expectedSetup, ok := ro.mcpSetupPrecondition(w, r, a, updates, false, false)
			if !ok {
				return
			}
			// Empty bodies retain the legacy "leave source alone" behavior, but a
			// supplied precondition still guards this no-op and bundled metadata.
			version, err := ro.cfg.Store.CommitVersion(r.Context(), ownerID, id, store.VersionChange{
				ExpectedSourceRevision: expected, ExpectedSetupRevision: expectedSetup, CheckOnly: true, Updates: updates,
			})
			if err != nil {
				writeArtifactError(w, r, "check artifact update", err)
				return
			}
			savedBodyBlobID = version.BodyBlobID
		} else if err := ro.cfg.Store.UpdateArtifact(r.Context(), ownerID, id, updates); err != nil {
			writeArtifactError(w, r, "update artifact", err)
			return
		}
	}

	// A Modify conversation that made no choice follows this default; its
	// pages are told as soon as it is saved, so none goes on showing the old
	// one even if this answer fails.
	if _, changed := updates["agent_state_private"]; changed && ro.cfg.Agent != nil {
		ro.cfg.Agent.ArtifactStatePrivateChanged(ownerID, id, func() (bool, error) {
			return ro.cfg.Store.AgentStatePrivate(context.Background(), ownerID, id)
		})
	}

	a, err = ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "reload artifact after update", err)
		return
	}
	if a == nil {
		serverError(w, r, "reload artifact after update", errors.New("artifact vanished after update"))
		return
	}

	if savedBodyBlobID != "" {
		a.SourceBlobID = savedBodyBlobID
		a.SourceRevision = store.ContentRevision(savedBodyBlobID)
	}

	// Re-execute the network scan when the body actually changed (a diff
	// against the previous version), and surface the footprint — and whether
	// it differs from before — so the edit dialog can re-run the explicit
	// approval flow the way ingest does. Edits that don't touch the body, or
	// that leave the network footprint unchanged, report no change and stay on
	// the existing allowlist. A missing previous body counts as a change. The
	// allowlist itself is never seeded from here.
	footprintChanged := false
	if bodySet && newBody != oldBody {
		footprintChanged = baselineLost ||
			!sameOrigins(footprint, networkFootprint(oldBody, ro.cfg.RenderOrigin))
	}
	if footprint == nil {
		footprint = []string{}
	}

	// The library default may have changed on another device while this
	// editor was open. Return it with the owner's saved override.
	var libraryLook string
	if _, changed := updates["look"]; changed {
		libraryLook, err = ro.libraryTheme(r)
		if err != nil {
			slog.WarnContext(r.Context(), "refresh library theme after save", "error", err)
		}
	}
	writeJSON(w, http.StatusOK, updateArtifactResponse{
		mcpSourceMetadata: ro.mcpSaveReceipt(r.Context(), a, newBody, savedSetup),
		LibraryLook:       libraryLook,
		Artifact:          a,
		NetworkFootprint:  footprint,
		NetworkWarnings:   scanner.Warnings(newBody, a.SourceURL),
		FootprintChanged:  footprintChanged,
	})
}

// updateArtifactResponse is the PATCH /api/artifacts/:id body. The artifact
// is always present; network_footprint/footprint_changed are only meaningful
// when the request rewrote the body. They let the edit dialog re-run the
// explicit-origin approval flow when an edit changes the network footprint,
// mirroring the two-step ingest scan→approval gate (spec §6.2) without ever
// seeding the allowlist from a scan.
type updateArtifactResponse struct {
	*mcpSourceMetadata
	LibraryLook      string            `json:"library_look,omitempty"`
	Artifact         *store.Artifact   `json:"artifact"`
	NetworkFootprint []string          `json:"network_footprint"`
	NetworkWarnings  []scanner.Warning `json:"network_warnings"`
	FootprintChanged bool              `json:"footprint_changed"`
}

// allowlistStrings reads the network_allowlist value out of a decoded PATCH
// body, which arrives as []interface{} from JSON (or []string from Go code in
// tests). A non-list — JSON null included — or a list with a non-string in it
// is the caller's error: clearing the allowlist takes an explicit empty array,
// so a null can never silently wipe it.
func allowlistStrings(v any) ([]string, bool) {
	switch list := v.(type) {
	case []string:
		return list, true
	case []interface{}:
		out := make([]string, 0, len(list))
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// sameOrigins reports whether two origin lists describe the same set,
// disregarding order and duplicates — used to tell whether an edit changed the
// network footprint at all, so an unchanged origin set doesn't re-prompt.
func sameOrigins(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]struct{}, len(a))
	for _, o := range a {
		seen[o] = struct{}{}
	}
	for _, o := range b {
		if _, ok := seen[o]; !ok {
			return false
		}
	}
	return true
}

// refetchArtifactResponse is the POST /api/artifacts/:id/refetch body. The
// artifact is always present; network_footprint/footprint_changed carry the
// same contract as the PATCH path, so newly observed origins reach the
// approval flow's UI instead of being written to the allowlist (av-b17a).
// UndecidedOrigins is the part of the footprint nobody has answered for,
// allowed or refused: the origins the runtime prompt will still ask about.
// Updated says whether anything was written at all, so the page can tell an
// update from a source that has not changed. Snapshot reports what the re-run
// of the ingest pipeline did, mirroring create.
type refetchArtifactResponse struct {
	Artifact         *store.Artifact   `json:"artifact"`
	Updated          bool              `json:"updated"`
	NetworkFootprint []string          `json:"network_footprint"`
	NetworkWarnings  []scanner.Warning `json:"network_warnings"`
	FootprintChanged bool              `json:"footprint_changed"`
	UndecidedOrigins []string          `json:"undecided_origins"`
	Snapshot         *snapshotReport   `json:"snapshot,omitempty"`
}

// refetchArtifact re-fetches an artifact's source URL and replaces the stored
// body with that fresh snapshot (av-reo3, av-b17a).
//
// Three protocol-level guards run before anything is written, and each leaves
// the artifact byte-identical: a non-2xx status (the server is saying "this
// is not the resource"), an empty body, and a non-HTML content type. None of
// these can be an artifact, and all three are read off the response — never
// inferred from the content. A source that serves a *different but valid*
// page is serving a different page: that refetch succeeds, because telling
// "replaced" from "redesigned" would mean judging intent from content,
// which this system does not do.
//
// The write itself is new-blob-then-repoint, never an in-place overwrite: the
// fresh body lands under a new blob id, the row is repointed to it, and the
// previous body remains referenced by its historical version. A crash mid-refetch leaves
// the artifact on its previous body. The allowlist is never written — new
// origins surface via the footprint for explicit approval (spec §6.2).
//
// The snapshot pipeline runs on every refetch, including for an artifact
// ingested with snapshot off: nothing records that choice, and skipping it
// would silently de-vendor every artifact that did have it. The body and the
// assets are compared separately, because a runtime payload never appears in
// the body (av-20fk) — a new app.wasm behind the same HTML is an update too.
// A refetch that produces no assets leaves the existing asset generation
// untouched: no assets is not superseded assets.
func (ro *Router) refetchArtifact(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")
	ownerID := ownerIDFromCtx(r.Context())

	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "get artifact for refetch", err)
		return
	}
	if a == nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return
	}
	if a.SourceURL == "" {
		http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.artifactHasNoSourceURLRe"), http.StatusBadRequest)
		return
	}

	fields := map[string]any{}
	if r.ContentLength != 0 {
		if !decodeJSON(w, r, &fields) {
			return
		}
	}
	expected, ok := contentPrecondition(w, r, fields, "expected_source_revision", a.SourceRevision, true)
	if !ok {
		return
	}

	// Fetch the latest content, mirroring the createArtifact fetch pattern.
	resp, err := http.Get(a.SourceURL) //nolint:noctx
	if err != nil {
		slog.WarnContext(r.Context(), "refetch failed", slog.String("id", id), slog.String("url", a.SourceURL), slog.String("err", err.Error()))
		http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.failedToFetchURL", "error", err.Error()), http.StatusBadRequest)
		return
	}
	defer resp.Body.Close()
	// The server answered with something that is not the resource. Store the
	// error page and the artifact becomes the error page.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.refetchSourceReturnedStatus", "status", resp.Status), http.StatusBadRequest)
		return
	}
	fetched, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.failedToReadURLContent", "error", err.Error()), http.StatusBadRequest)
		return
	}
	if len(fetched) == 0 {
		http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.refetchSourceReturnedEmptyBodyArtifact"), http.StatusBadRequest)
		return
	}
	// Read off the header, not the bytes: anything explicitly not-HTML is
	// not a page. An absent header is allowed through — that is a missing
	// claim, not a contrary one — and the status and empty guards above
	// still hold.
	if ctype := resp.Header.Get("Content-Type"); ctype != "" {
		if mt, _, merr := mime.ParseMediaType(ctype); merr != nil || (mt != "text/html" && mt != "application/xhtml+xml") {
			http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.refetchSourceReturnedContentType", "type", strconv.Quote(ctype)), http.StatusBadRequest)
			return
		}
	}

	// Read the previous body before anything is written, for the footprint
	// diff below. A missing body still proceeds — the rewrite repairs it —
	// and counts as changed, the way the PATCH path treats an unknown
	// baseline (av-wu9d). Any other read failure aborts before writing.
	var oldBody string
	baselineLost := false
	rc, gerr := ro.cfg.Blob.Get(r.Context(), a.SourceBlobID)
	switch {
	case errors.Is(gerr, fs.ErrNotExist):
		baselineLost = true
		slog.WarnContext(r.Context(), "refetch found no previous body; rewriting with no footprint baseline",
			slog.String("id", id), slog.String("blob_id", a.SourceBlobID))
	case gerr != nil:
		serverError(w, r, "read previous artifact body", gerr)
		return
	default:
		prev, perr := io.ReadAll(rc)
		rc.Close()
		if perr != nil {
			serverError(w, r, "read previous artifact body", perr)
			return
		}
		oldBody = string(prev)
	}

	// The same snapshot pipeline as ingest (av-b17a): vendor into a
	// self-contained document, inject the <base href> fallback, and report
	// what vendoring did. Refetching a page must not silently de-vendor it.
	collector := newAssetCollector(ro.cfg.RenderOrigin, id)
	newBody, runtimeAssets, snapReport := snapshotBody(r.Context(), a.SourceURL, string(fetched), collector.sink)
	newBody = snapshot.InjectBaseHref(newBody, a.SourceURL)
	footprint := networkFootprint(newBody, ro.cfg.RenderOrigin)
	if footprint == nil {
		footprint = []string{}
	}
	if snapReport != nil {
		snapReport.ResidualOrigins = footprint
	}
	// Read before anything is written, like the old body: a refetch never
	// changes a decision, so this is also what holds after it.
	decisions, err := ro.cfg.Store.ListOriginDecisions(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "list origin decisions for refetch", err)
		return
	}
	decided := make([]string, len(decisions))
	for i, d := range decisions {
		decided[i] = d.Origin
	}
	undecided := diffOrigins(footprint, decided)

	// The walk mints every markup asset a fresh id, so a page with any differs
	// in both body and assets and always takes the write path. Runtime
	// payloads are compared by content, and are what can change on their own.
	collected := collector.merge(runtimeAssets)
	current, err := ro.cfg.Store.ListArtifactAssets(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "list assets for refetch", err)
		return
	}
	// Incomplete discovery cannot prove that an omitted payload was superseded:
	// a failed stylesheet, for example, hides the fonts it used to reference.
	// Refuse before writing if any failure would make us lose a saved asset.
	if len(snapReport.Failures) > 0 {
		refreshed := make(map[string]bool, len(collected))
		for _, asset := range collected {
			refreshed[asset.SourceURL] = true
		}
		for _, asset := range current {
			if !refreshed[asset.SourceURL] {
				http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.refetchCouldNotRefreshAsset", "url", asset.SourceURL), http.StatusBadRequest)
				return
			}
		}
	}
	if snapReport.Error != "" && len(current) > 0 {
		http.Error(w, messages.Text(requestLocale(r), "server.api.artifacts.refetchSnapshotFailed", "error", snapReport.Error), http.StatusBadRequest)
		return
	}
	assetsChanged := len(collected) > 0 && !sameAssetGeneration(ownerID, collected, current)
	bodyChanged := baselineLost || newBody != oldBody

	respond := func(artifact *store.Artifact, updated, footprintChanged bool) {
		writeJSON(w, http.StatusOK, refetchArtifactResponse{
			Artifact:         artifact,
			Updated:          updated,
			NetworkFootprint: footprint,
			NetworkWarnings:  scanner.Warnings(newBody, a.SourceURL),
			FootprintChanged: footprintChanged,
			UndecidedOrigins: undecided,
			Snapshot:         snapReport,
		})
	}

	if !bodyChanged && !assetsChanged {
		if _, err := ro.cfg.Store.CommitVersion(r.Context(), ownerID, id, store.VersionChange{
			ExpectedSourceRevision: expected, CheckOnly: true,
		}); err != nil {
			writeArtifactError(w, r, "check unchanged refetch", err)
			return
		}
		slog.DebugContext(r.Context(), "artifact refetch unchanged",
			slog.String("id", id), slog.Int("body_bytes", len(newBody)))
		respond(a, false, false)
		return
	}

	footprintChanged := bodyChanged && (baselineLost || !sameOrigins(footprint, networkFootprint(oldBody, ro.cfg.RenderOrigin)))
	var replacementAssets []snapshot.RuntimeAsset
	if assetsChanged {
		replacementAssets = collected
	}
	provenance := versionProvenance(r, store.VersionRefetch)
	provenance.Message = a.SourceURL
	originalBodyBlobID := a.SourceBlobID
	savedBodyBlobID, err := ro.storeRefetchedSnapshot(r.Context(), ownerID, id, newBody, bodyChanged, replacementAssets, *expected, provenance)
	if err != nil {
		var quota *storageQuotaError
		if errors.As(err, &quota) {
			// Report the complete assembled snapshot even when only the body
			// or the assets changed and would have needed new storage.
			quota.WriteBytes = 0
			for _, n := range snapshotStorageBlobs(ownerID, "body", newBody, collected) {
				quota.WriteBytes += n
			}
		}
		writeArtifactError(w, r, "refetch store snapshot", err)
		return
	}

	slog.InfoContext(r.Context(), "artifact refetched", slog.String("id", id),
		slog.Bool("body_changed", bodyChanged), slog.Bool("assets_changed", assetsChanged),
		slog.Int("body_bytes", len(newBody)))

	a, err = ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "reload artifact after refetch", err)
		return
	}
	if a == nil {
		serverError(w, r, "reload artifact after refetch", errors.New("artifact vanished after refetch"))
		return
	}
	if savedBodyBlobID == "" {
		savedBodyBlobID = originalBodyBlobID
	}
	a.SourceBlobID = savedBodyBlobID
	a.SourceRevision = store.ContentRevision(savedBodyBlobID)
	respond(a, true, footprintChanged)
}

// sameAssetGeneration reports whether storing collected would reproduce the
// artifact's current assets exactly: the same source URLs, the same bytes
// (asset blob ids are content addresses), and for a markup asset the same
// id, since the document names it by that id.
func sameAssetGeneration(ownerID int64, collected []snapshot.RuntimeAsset, current []store.ArtifactAsset) bool {
	if len(collected) != len(current) {
		return false
	}
	byURL := make(map[string]store.ArtifactAsset, len(current))
	for _, row := range current {
		byURL[row.SourceURL] = row
	}
	for _, c := range collected {
		row, ok := byURL[c.SourceURL]
		if !ok || row.BlobID != store.AssetBlobID(ownerID, c.Body) {
			return false
		}
		if c.AssetID != "" && c.AssetID != row.ID {
			return false
		}
	}
	return true
}

func (ro *Router) deleteArtifact(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")
	ownerID := ownerIDFromCtx(r.Context())

	// No pre-read to establish that the artifact exists: the delete itself
	// answers ErrNotFound (as 404) for an id this owner cannot see, and the
	// blob ids the handler needs come back from the same call rather than from
	// a row it looked up beforehand — which is also what keeps them consistent
	// with what the transaction actually removed.
	queued, err := ro.cfg.Store.DeleteArtifact(r.Context(), ownerID, id)
	if err != nil {
		writeArtifactError(w, r, "delete artifact", err)
		return
	}

	slog.InfoContext(r.Context(), "artifact deleted", slog.String("id", id))

	// The rows are gone and the bytes are condemned in writing; now remove
	// them (av-8gyd). A 500 here reports a delete that only half happened —
	// the artifact has left the library but its file is still on disk — and
	// that is the honest status even though retrying the request now 404s.
	// What it no longer reports is a *permanent* leak: the queue row survives
	// the failure, so the next startup finishes the job whether or not anybody
	// reads the log.
	if err := ro.reclaimBlobs(r.Context(), queued); err != nil {
		serverError(w, r, "delete artifact blobs", err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// reclaimBlobs removes the bytes of the ids a delete operation just queued,
// and retires their queue rows. Call it *after* the transaction that condemned
// them committed.
//
// That ordering is the decision, and it turns on an asymmetry between the two
// failure modes:
//
//   - Bytes first, and a failing row delete leaves a live artifact pointing at
//     a body that no longer exists. It renders an error forever and nothing on
//     the instance can repair it, because the blob was the only copy.
//   - Rows first, and a failing blob delete leaves bytes nobody references.
//     That breaks no row, and since av-8gyd it is not even a leak: the ids sit
//     in pending_blob_deletions until a drain succeeds.
//
// Prefer the recoverable failure: the rows go first. The blob failure is still
// returned rather than swallowed — a deletion that left the bytes on disk must
// not report success.
//
// Only this operation's own ids are passed, never the whole queue, so no
// request ever walks a backlog; the backlog is the startup drain's job
// (cmd/server/main.go).
func (ro *Router) reclaimBlobs(ctx context.Context, queued []string) error {
	if len(queued) == 0 {
		return nil
	}
	_, err := ro.cfg.Store.DrainBlobDeletions(ctx, ro.cfg.Blob, queued)
	return err
}

// withoutRenderOrigin drops the render origin from a scan result.
//
// The scan reports what a body will try to contact, and since av-oz40 a body
// can legitimately contain URLs on the render origin: a markup asset over the
// inlining threshold is rewritten in place to its asset route, so an <img src>
// that used to name a third-party CDN now names us. (The runtime pass leaves
// the body alone, which is why av-20fk alone never hit this.)
//
// Reporting that origin is wrong twice over.
//
// It is not a decision. The artifact's own asset path is a *system* source the
// render surface adds unconditionally (render.go's buildCSP), path-scoped to
// this artifact's id, and it is exactly the bytes that used to sit in the
// document as data: URIs at no approval cost — moving them one hop away changed
// the addressing and nothing else. So the footprint would be asking the user
// about something they cannot meaningfully refuse: saying no changes no
// behaviour, because the CSP source does not come from the allowlist.
//
// And saying *yes* is worse than meaningless. An allow row for the render
// origin widens every directive from `RENDER_ORIGIN/a/<this id>/assets/` to the
// whole origin, which would let the artifact fetch any *other* artifact's
// render document and assets — a cross-artifact read the path scoping exists to
// prevent, arrived at by a user answering a question the UI should never have
// asked.
//
// Applied at every point a scan result becomes a footprint or an allowlist, so
// there is no path — ingest, edit, or refetch — by which the origin can reach
// artifact_network_origins. That keeps architecture.md §3.2's claim true as
// written: a fully vendored artifact keeps an empty footprint, and there is no
// row a user can revoke to break their own artifact.
// Both sides are compared as canonical origin spellings, because the
// configured value is an operator's string and the scanned one is the
// scanner's: `https://X:443/` and `https://x` are one origin and must not
// differ here.
//
// canonicalOrigin rather than origin.NormalizeOrigin, and the difference
// matters: NormalizeOrigin enforces allowlist *policy* — no plaintext http
// off loopback — and a render origin served over http behind an operator's
// proxy is a legal configuration that policy would refuse, leaving this
// comparison unable to run on exactly the instance that needs it. What is
// wanted here is spelling, not permission.
func (ro *Router) withoutRenderOrigin(origins []string) []string {
	return withoutOrigin(origins, ro.cfg.RenderOrigin)
}

// withoutOrigin is withoutRenderOrigin for callers without a Router.
func withoutOrigin(origins []string, renderOrigin string) []string {
	render := canonicalOrigin(renderOrigin)
	if render == "" {
		return origins
	}
	out := origins[:0:0] // never alias the caller's backing array
	for _, o := range origins {
		if canonicalOrigin(o) == render {
			continue
		}
		out = append(out, o)
	}
	return out
}

// networkFootprint returns the origins a stored body will contact. Relative
// references resolve through the body's own <base>, and the render origin is
// left out. Ingest, PATCH, the edit page and the widget routes all use it, so
// they report the same footprint for the same body. (av-wu9d)
func networkFootprint(body, renderOrigin string) []string {
	return withoutOrigin(scanner.ScanDoc(body), renderOrigin)
}

// canonicalOrigin reduces a URL to `scheme://host[:port]`, lowercased, with a
// trailing dot and a default port dropped — the same spelling the scanner
// produces, which is what makes the comparison above exact rather than
// approximate. Returns "" for anything with no origin in it.
func canonicalOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !u.IsAbs() || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return ""
	}
	if strings.Contains(host, ":") { // IPv6 literal keeps its brackets
		host = "[" + host + "]"
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + host + ":" + port
	}
	return scheme + "://" + host
}
