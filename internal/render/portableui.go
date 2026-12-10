package render

import (
	"context"
	"log/slog"

	"github.com/momja/Exhibit/internal/portableui"
	"github.com/momja/Exhibit/internal/store"
)

// libraryLookStore is the owner-default look surface (mct-4egj). It is
// asserted against Config.Store rather than added to RenderStore: the
// render surface must keep rendering when its store predates the look
// columns, and a look must never fail a document — an unknown store reads
// as inherit, exactly like an owner who never chose.
type libraryLookStore interface {
	GetLibraryLook(ctx context.Context, ownerID store.OwnerID) (string, error)
}

// portableLibraryLook resolves the artifact owner's library-default look.
// Absence or read failure degrades to inherit (built-in Folio), the same
// direction every other optional render read degrades.
func (rd *Renderer) portableLibraryLook(ctx context.Context, ownerID int64) string {
	s, ok := rd.cfg.Store.(libraryLookStore)
	if !ok {
		return ""
	}
	look, err := s.GetLibraryLook(ctx, store.OwnerID(ownerID))
	if err != nil {
		slog.WarnContext(ctx, "render library look read failed",
			slog.Int64("owner", ownerID), slog.String("err", err.Error()))
		return ""
	}
	return look
}

// portableStyled applies the portable design system to a document about to
// be served: the artifact's override, then its owner's library default,
// then built-in Folio. Shared views resolve through the artifact's owner,
// so an anonymous or recipient reader sees the owner's presentation rather
// than their own (or nobody's). Documents without the opt-in class pass
// through byte-identical — legacy bytes are never rewritten.
func (rd *Renderer) portableStyled(ctx context.Context, body string, a *store.Artifact) string {
	if !portableui.HasUI(body) {
		return body
	}
	return portableui.Apply(body, a.Look, rd.portableLibraryLook(ctx, a.OwnerID))
}

// sharePreviewKey keeps one og snapshot per share per look, so a look change
// is visible on the next unfurl instead of lingering for the snapshot TTL.
// The share row is still resolved before the cache is consulted, so a
// revoked link stops yielding its picture on the very next request.
func sharePreviewKey(shareID, look string) string {
	return shareID + "\x00" + store.ResolveLook(look, "")
}
