package render

import (
	"bytes"
	"encoding/xml"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"golang.org/x/net/html"

	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/rendertoken"
)

// WidgetImages remembers only a rendering hint per immutable blob. Never make
// the gallery read blobs (potentially remote) to decide which element to emit.
// After restart an unknown glance uses its regular frame once, which teaches
// us the same hint as a save. Authorization and conversion always run anew.
type WidgetImages struct {
	mu     sync.RWMutex
	static map[string]bool
}

func (images *WidgetImages) Eligible(id string) bool {
	images.mu.RLock()
	defer images.mu.RUnlock()
	return images.static[id]
}

func (images *WidgetImages) Observe(id string, body []byte) {
	if images == nil || len(body) > maxWidgetImageBytes || bytes.Contains(bytes.ToLower(body), []byte("<script")) {
		return
	}
	if _, ok := widgetImage(body); !ok {
		return
	}
	images.mu.Lock()
	defer images.mu.Unlock()
	if images.static == nil || len(images.static) >= 4096 {
		images.static = make(map[string]bool)
	}
	images.static[id] = true
}

// ServeWidgetImage serves only to the app's image element. The browser's
// non-interactive SVG image mode and the response CSP enforce isolation.
// Never send HTML, state, a preamble or a redirect on this route.
func (rd *Renderer) ServeWidgetImage(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("Permissions-Policy", buildPermissionsPolicy(devicePolicy{}))
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get("Sec-Fetch-Dest") != "image" || r.Referer() != strings.TrimSuffix(rd.cfg.AppOrigin, "/")+"/" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	id := chi.URLParam(r, "artifactID")
	a, viewer, ok := rd.authorizeScope(w, r, id, rendertoken.WidgetImageScope(id))
	if !ok {
		return
	}
	if rd.cfg.ConnectionProtected != nil && !viewer.Anonymous {
		protected, err := rd.cfg.ConnectionProtected(r.Context(), viewer.ViewerID, id, false)
		if err != nil || protected {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	if a.WidgetBlobID == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	rc, err := rd.cfg.Blob.Get(r.Context(), a.WidgetBlobID)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, maxWidgetImageBytes+1))
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	image, ok := widgetImage(body)
	if !ok {
		// A save between listing and loading can change the required sandbox.
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	h.Set("Content-Type", "image/svg+xml; charset=utf-8")
	_, _ = w.Write(image)
}

const maxWidgetImageBytes = 64 << 10

// Convert only self-contained, presentational HTML. A browser renders XHTML
// inside foreignObject at the card's actual width and height. Unsupported
// markup goes through the normal widget document without stripping features.
func widgetImage(body []byte) ([]byte, bool) {
	// Portable themes require the live renderer to materialize the owner's
	// current stylesheet, including when the viewer is a recipient.
	if len(body) > maxWidgetImageBytes || portableui.SupportsThemes(string(body)) {
		return nil, false
	}
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, false
	}
	var out bytes.Buffer
	out.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="100%" height="100%"><foreignObject width="100%" height="100%">`)
	for n := doc.FirstChild; n != nil; n = n.NextSibling {
		if !writeImageNode(&out, n) {
			return nil, false
		}
	}
	out.WriteString(`</foreignObject></svg>`)
	return out.Bytes(), true
}

func writeImageNode(out *bytes.Buffer, n *html.Node) bool {
	switch n.Type {
	case html.CommentNode, html.DoctypeNode:
		return true
	case html.TextNode:
		text := n.Data
		if n.Parent.Data == "style" {
			if !localStyle(text) {
				return false
			}
			// The author's root is html. In particular, selectors for inline
			// icons must never hide or resize the enclosing SVG image.
			text = "@scope (foreignObject) {" + widgetImageSelectors(text) + "}"
		}
		return xml.EscapeText(out, []byte(text)) == nil
	case html.ElementNode:
	default:
		return false
	}

	switch n.Data {
	case "meta":
		return len(n.Attr) == 1 && n.Attr[0].Key == "charset" && strings.EqualFold(n.Attr[0].Val, "utf-8")
	case "body":
		drawn := false
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode || (c.Type == html.TextNode && strings.TrimSpace(c.Data) != "") {
				drawn = true
				break
			}
		}
		if !drawn {
			return false
		}
	case "html", "head", "title", "style", "div", "span", "p", "b", "strong", "i", "em", "small", "br",
		"main", "section", "header", "footer", "article", "h1", "h2", "h3", "h4", "h5", "h6",
		"ul", "ol", "li", "dl", "dt", "dd", "time", "code", "pre", "sup", "sub", "label",
		"svg", "g", "path", "rect", "circle", "ellipse", "line", "polyline", "polygon", "text", "tspan":
	default:
		return false
	}

	out.WriteString("<" + n.Data)
	switch n.Data {
	case "html":
		out.WriteString(` xmlns="http://www.w3.org/1999/xhtml"`)
	case "svg":
		out.WriteString(` xmlns="http://www.w3.org/2000/svg"`)
	}
	for _, attr := range n.Attr {
		if attr.Namespace != "" {
			return false
		}
		switch attr.Key {
		case "xmlns":
			if n.Data != "svg" || attr.Val != "http://www.w3.org/2000/svg" {
				return false
			}
			continue
		case "style", "fill", "stroke":
			if !localStyle(attr.Val) {
				return false
			}
		case "class", "id", "lang", "dir", "role", "aria-label", "aria-hidden", "title", "media",
			"viewBox", "preserveAspectRatio", "width", "height", "transform", "d", "points",
			"x", "y", "x1", "x2", "y1", "y2", "cx", "cy", "r", "rx", "ry", "opacity",
			"stroke-width", "stroke-linecap", "stroke-linejoin", "stroke-dasharray", "fill-rule":
		default:
			return false
		}
		out.WriteString(" " + attr.Key + `="`)
		if xml.EscapeText(out, []byte(attr.Val)) != nil {
			return false
		}
		out.WriteByte('"')
	}
	out.WriteByte('>')
	if n.Data == "head" {
		out.WriteString(widgetBaseCSS)
		// Frames with a different color scheme get an opaque canvas.
		// Paint it behind the author backgrounds so a transparent reset
		// cannot remove it. The pseudo-element inherits html's used scheme.
		out.WriteString(`<style>
html::before{content:"";position:fixed;inset:0;z-index:-2147483648;background:light-dark(transparent,Canvas)}
@media(prefers-color-scheme:dark){html::before{background:light-dark(Canvas,transparent)}}
</style>`)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if !writeImageNode(out, c) {
			return false
		}
	}
	out.WriteString("</" + n.Data + ">")
	return true
}

// localStyle has already excluded escapes. Leave quoted text and comments
// alone when mapping the document root to the only child of foreignObject.
// :where(html) adds no specificity, so this still weighs one pseudo-class.
var widgetStyleToken = regexp.MustCompile(`(?is)/\*.*?\*/|"[^"]*"|'[^']*'|:root\b`)

func widgetImageSelectors(css string) string {
	return widgetStyleToken.ReplaceAllStringFunc(css, func(token string) string {
		if strings.EqualFold(token, ":root") {
			return ":where(html):first-child"
		}
		return token
	})
}

// A compatibility check, not the network boundary. Let the frame handle
// resource references (including escaped CSS) under the artifact's policy.
func localStyle(css string) bool {
	css = strings.ToLower(css)
	return !strings.ContainsAny(css, `\`) && !strings.Contains(css, "url(") &&
		!strings.Contains(css, "@import") && !strings.Contains(css, "image-set(")
}
