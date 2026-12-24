package portableui

import (
	"context"
	"io"
	"log/slog"
	"sync"

	"github.com/momja/Jigsmith/internal/blob"
	"github.com/momja/Jigsmith/internal/store"
	"golang.org/x/net/html"
)

// SourceThemes resolves the theme for surfaces that don't have the artifact
// HTML in hand (the viewer toolbar, widget and preview image). Blob IDs are
// immutable. Cache only compatibility, never a preference or source bytes.
type SourceThemes struct {
	mu        sync.Mutex
	supported map[string]bool
}

func (s *SourceThemes) Look(ctx context.Context, library libraryLooks, blobs blob.Store, a *store.Artifact) string {
	if a.Look != "" && s.supports(ctx, blobs, a.SourceBlobID) {
		return ownerLook(ctx, library, a)
	}
	return libraryLook(ctx, library, a.OwnerID)
}

func (s *SourceThemes) supports(ctx context.Context, blobs blob.Store, id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	supported, ok := s.supported[id]
	s.mu.Unlock()
	if ok {
		return supported
	}

	supported, err := sourceSupportsThemes(ctx, blobs, id)
	if err != nil {
		slog.WarnContext(ctx, "check artifact theme support", "error", err)
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.supported == nil || len(s.supported) >= 1024 {
		s.supported = make(map[string]bool)
	}
	s.supported[id] = supported
	return supported
}

// Stop at the first marked element, normally the opening html tag.
func sourceSupportsThemes(ctx context.Context, blobs blob.Store, id string) (bool, error) {
	r, err := blobs.Get(ctx, id)
	if err != nil {
		return false, err
	}
	defer r.Close()
	z := html.NewTokenizer(r)
	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() == io.EOF {
				return false, nil
			}
			return false, z.Err()
		case html.StartTagToken, html.SelfClosingTagToken:
			if marked, _ := markedElement(z.Token()); marked {
				return true, nil
			}
		}
	}
}

// MaterializeWidget checks the widget's own opt-in before resolving the main
// artifact's theme. An unmarked widget still requires no preference lookup.
func (s *SourceThemes) MaterializeWidget(ctx context.Context, library libraryLooks, blobs blob.Store, a *store.Artifact, body string) string {
	return rewrite(body, func() string {
		look := s.Look(ctx, library, blobs, a)
		return styleElement(look, Styles(look))
	})
}
