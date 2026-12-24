package api

import (
	"context"
	"fmt"
	"math"
	"net/http"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/snapshot"
	"github.com/momja/Jigsmith/internal/store"
)

type storageQuotaError struct {
	LimitBytes      int64 `json:"limit_bytes"`
	UsageBytes      int64 `json:"usage_bytes"`
	WriteBytes      int64 `json:"write_bytes"`
	AdditionalBytes int64 `json:"additional_bytes"`
}

func (e *storageQuotaError) Error() string { return e.message(messages.EnglishUS) }

func (e *storageQuotaError) message(loc messages.Locale) string {
	return messages.Text(loc, "server.api.storageQuota.exceeded",
		"limit", messages.Number(loc, e.LimitBytes), "usage", messages.Number(loc, e.UsageBytes),
		"write", messages.Number(loc, e.WriteBytes), "additional", messages.Number(loc, e.AdditionalBytes))
}

func (e *storageQuotaError) respond(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusRequestEntityTooLarge, struct {
		Error string `json:"error"`
		Code  string `json:"code"`
		*storageQuotaError
	}{e.message(requestLocale(r)), "storage_quota_exceeded", e})
}

// snapshotStorageBlobs describes the assembled bytes before any are written.
// Content addresses deduplicate both repeated assets in this write and assets
// this owner already holds (the latter is resolved by ProjectStorageUsage).
func snapshotStorageBlobs(ownerID int64, bodyID, body string, assets []snapshot.RuntimeAsset) map[string]int64 {
	blobs := make(map[string]int64, len(assets)+1)
	if bodyID != "" {
		blobs[bodyID] = int64(len(body))
	}
	for _, asset := range assets {
		blobs[store.AssetBlobID(ownerID, asset.Body)] = int64(len(asset.Body))
	}
	return blobs
}

// beginStorageWrite holds the owner's lock until the caller has committed all
// references. Fetching and assembling snapshots happens before this, so a slow
// source does not block the owner's other saves. Historical versions keep their
// bytes: replacing a body or tile adds its whole size, not the size difference.
func (ro *Router) beginStorageWrite(ctx context.Context, ownerID int64, blobs map[string]int64) (func(), error) {
	return ro.beginStorageWriteChecked(ctx, ownerID, blobs, nil)
}

// preflight runs after acquiring the storage lock, so a writer that advanced
// the content while we waited is rejected before any quota refusal.
func (ro *Router) beginStorageWriteChecked(ctx context.Context, ownerID int64, blobs map[string]int64, preflight func() error) (func(), error) {
	return ro.beginStorageWriteProjected(ctx, ownerID, blobs, preflight, func() (int64, int64, error) {
		return ro.cfg.Store.ProjectStorageUsage(ctx, ownerID, blobs)
	})
}

func (ro *Router) beginAssetReplacementStorageWrite(ctx context.Context, ownerID int64, artifactID string, blobs map[string]int64) (func(), error) {
	return ro.beginStorageWriteProjected(ctx, ownerID, blobs, nil, func() (int64, int64, error) {
		return ro.cfg.Store.ProjectAssetReplacementUsage(ctx, ownerID, artifactID, blobs)
	})
}

func (ro *Router) beginStorageWriteProjected(ctx context.Context, ownerID int64, blobs map[string]int64, preflight func() error, project func() (int64, int64, error)) (func(), error) {
	noop := func() {}
	if !ro.cfg.Entitlements.Enforced {
		return noop, nil
	}
	unlock := ro.cfg.Store.LockStorage(ownerID)
	if preflight != nil {
		if err := preflight(); err != nil {
			unlock()
			return noop, err
		}
	}
	allowance, err := ro.resolveAllowance(ctx, ownerID)
	if err != nil {
		unlock()
		return noop, err
	}
	current, additional, err := project()
	if err != nil {
		unlock()
		return noop, err
	}
	var size int64
	for _, n := range blobs {
		if n < 0 || n > math.MaxInt64-size {
			unlock()
			return noop, fmt.Errorf("%s", messages.Text(messages.EnglishUS, "server.api.storagequota.invalidStorageWriteSize"))
		}
		size += n
	}
	if additional > math.MaxInt64-current || !allowance.Storage.Allows(current+additional) {
		unlock()
		return noop, &storageQuotaError{
			LimitBytes: allowance.Storage.Bytes, UsageBytes: current,
			WriteBytes: size, AdditionalBytes: additional,
		}
	}
	return unlock, nil
}
