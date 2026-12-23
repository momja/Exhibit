package render

import (
	"strings"

	"golang.org/x/net/html"
)

// injectFavicon replaces stored icon links without reserializing the artifact.
// Tokenizing preserves scripts and handles head attributes and mixed case. The
// generated icon is last in the head so it takes precedence over stored icons.
func injectFavicon(body, uri string) (string, *lineChange) {
	link := `<link rel="icon" type="image/svg+xml" href="` + uri + `">`
	var out strings.Builder
	tokens := html.NewTokenizer(strings.NewReader(body))
	inserted := false
	var first, last, removed int
	for {
		kind := tokens.Next()
		if kind == html.ErrorToken {
			out.Write(tokens.Raw())
			break
		}
		raw := string(tokens.Raw())
		if kind == html.StartTagToken || kind == html.SelfClosingTagToken {
			token := tokens.Token()
			if token.Data == "link" {
				icon := false
				for _, attr := range token.Attr {
					if attr.Key == "rel" {
						for _, rel := range strings.Fields(strings.ToLower(attr.Val)) {
							icon = icon || rel == "icon"
						}
					}
				}
				if icon {
					// The new link adds no lines. Only a removed multiline
					// link can change the line number of a later script.
					if n := strings.Count(raw, "\n"); n > 0 {
						if removed == 0 {
							first = out.Len()
						}
						last = out.Len()
						removed += n
					}
					continue
				}
			}
		}
		if kind == html.EndTagToken && tokens.Token().Data == "head" && !inserted {
			out.WriteString(link)
			inserted = true
		}
		out.WriteString(raw)
	}
	page := out.String()
	var change *lineChange
	if removed > 0 {
		change = changedLines(page, first, last, -removed)
	}
	if !inserted {
		page = link + page
	}
	return page, change
}
