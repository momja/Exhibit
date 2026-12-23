package portableui

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"golang.org/x/net/html"

	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/store"
)

type libraryLooks interface {
	GetLibraryLook(context.Context, store.OwnerID) (string, error)
}

// ownerLook resolves the override for a compatible document.
func ownerLook(ctx context.Context, library libraryLooks, a *store.Artifact) string {
	if a.Look != "" && store.ValidLook(a.Look) {
		return a.Look
	}
	return libraryLook(ctx, library, a.OwnerID)
}

func libraryLook(ctx context.Context, library libraryLooks, ownerID int64) string {
	look, err := library.GetLibraryLook(ctx, store.OwnerID(ownerID))
	if err != nil {
		slog.WarnContext(ctx, "reading artifact owner's default look", "owner", ownerID, "error", err)
		return store.LookFolio
	}
	return store.ResolveLook("", look)
}

func Materialize(ctx context.Context, library libraryLooks, a *store.Artifact, body string) string {
	page, _ := materialize(ctx, library, a, body)
	return page
}

// MaterializeWithChrome also resolves the theme for a share or bundle toolbar.
// Unmarked pages keep their own styles and use the library for the toolbar.
func MaterializeWithChrome(ctx context.Context, library libraryLooks, a *store.Artifact, body string) (string, string) {
	page, look := materialize(ctx, library, a, body)
	if look == "" {
		look = libraryLook(ctx, library, a.OwnerID)
	}
	return page, look
}

func materialize(ctx context.Context, library libraryLooks, a *store.Artifact, body string) (string, string) {
	var look string
	page := rewrite(body, func() string {
		look = ownerLook(ctx, library, a)
		return styleElement(look, Styles(look))
	})
	return page, look
}

// SupportsThemes reports whether the renderer would apply a portable theme.
func SupportsThemes(body string) bool {
	_, _, marked, _ := scanDocument(body)
	return marked
}

func styleElement(look, css string) string {
	return "<style data-jigsmith-ui=\"v1\" data-look=\"" + look + "\">\n" + css + "\n</style>"
}

type byteRange struct{ start, end int }

func classSeparator(r rune) bool { return r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\f' }

// markedElement reports whether an element opts in, and whether it does so
// under the class's old name.
func markedElement(tag html.Token) (marked, oldName bool) {
	for _, attr := range tag.Attr {
		if attr.Key == "class" {
			classes := strings.FieldsFunc(attr.Val, classSeparator)
			oldName = slices.Contains(classes, exhibitcompat.UIClass)
			return oldName || slices.Contains(classes, Class), oldName
		}
	}
	return false, false
}

// Retain source bytes and the doctype. A charset declaration must stay
// ahead of the embedded stylesheet for offline encoding detection.
func scanDocument(body string) (insert int, stale []byteRange, marked, oldName bool) {
	if !strings.Contains(body, Class) && !strings.Contains(body, exhibitcompat.UIClass) && !strings.Contains(body, "&") {
		return
	}
	z := html.NewTokenizer(strings.NewReader(body))
	offset, styleStart := 0, -1
	inPreamble := true
	templateDepth := 0
	// Foreign subtrees inside an inert template cannot contribute document
	// head tokens. Ignore their contents for template nesting, including SVG
	// self-closing elements whose HTML namesakes would stay open.
	var foreignRoots []string
	for {
		kind := z.Next()
		start := offset
		offset += len(z.Raw())
		switch kind {
		case html.ErrorToken:
			if styleStart >= 0 {
				stale = append(stale, byteRange{styleStart, len(body)})
			}
			return
		case html.DoctypeToken:
			if inPreamble && templateDepth == 0 {
				insert = offset
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "style":
				if styleStart >= 0 {
					end := offset
					if strings.HasPrefix(body[end:], "\n") {
						end++
					}
					stale = append(stale, byteRange{styleStart, end})
					styleStart = -1
				}
			case "svg", "math":
				if n := len(foreignRoots); n > 0 && string(name) == foreignRoots[n-1] {
					foreignRoots = foreignRoots[:n-1]
				}
			case "template":
				if templateDepth > 0 && len(foreignRoots) == 0 {
					templateDepth--
				}
			case "head":
				if templateDepth == 0 {
					inPreamble = false
				}
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tag := z.Token()
			switch tag.Data {
			case "head", "html":
				if inPreamble && templateDepth == 0 {
					insert = offset
				}
			case "svg", "math":
				if templateDepth > 0 && kind == html.StartTagToken {
					foreignRoots = append(foreignRoots, tag.Data)
				}
			case "template":
				if len(foreignRoots) == 0 {
					templateDepth++
				}
			case "body":
				if templateDepth == 0 {
					inPreamble = false
				}
			}
			tagMarked, tagOldName := markedElement(tag)
			marked, oldName = marked || tagMarked, oldName || tagOldName
			for _, attr := range tag.Attr {
				switch attr.Key {
				case "data-jigsmith-ui", exhibitcompat.UIStyleAttr:
					if tag.Data == "style" && attr.Val == "v1" {
						styleStart = start
					}
				case "charset", "http-equiv":
					if inPreamble && templateDepth == 0 && tag.Data == "meta" && (attr.Key == "charset" || strings.EqualFold(attr.Val, "content-type")) {
						insert = offset
					}
				}
			}
		}
	}
}

// Resolve the look only after detecting opt-in. Legacy documents incur no
// preference query. Reimport replaces the v1 styles previously generated by
// Jigsmith while preserving author styles and other contract versions.
func rewrite(body string, stylesheet func() string) string {
	insert, stale, marked, oldName := scanDocument(body)
	if !marked {
		return body
	}
	var out strings.Builder
	cursor := 0
	writeThrough := func(end int) {
		if cursor <= insert && insert <= end {
			out.WriteString(body[cursor:insert])
			css := stylesheet()
			if oldName {
				css = exhibitcompat.UIStyles(css, Class)
			}
			out.WriteString(css)
			out.WriteByte('\n')
			cursor = insert
			insert = -1
		}
		out.WriteString(body[cursor:end])
	}
	for _, r := range stale {
		writeThrough(r.start)
		cursor = r.end
	}
	writeThrough(len(body))
	return out.String()
}
