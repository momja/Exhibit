package portableactions

import (
	"encoding/json"
	"fmt"
	"strings"

	"golang.org/x/net/html"
)

// Bootstrap is the JSON a render or an export writes to
// `window.ExhibitPortableBootstrap` before the runtime script runs. It is how
// the runtime learns where its host is (or that there is none), without
// guessing from the URL or from a global the artifact could forge.
type Bootstrap struct {
	// Mode is "hosted" for a framed render on the render origin and "local"
	// for a standalone file. A hosted document that never hears from its host
	// falls back to local storage on its own (spec §5.4); Mode describes where
	// the document is running, not a guarantee about the host.
	Mode string `json:"mode"`
	// ArtifactID scopes the host messages. Empty for a standalone file.
	ArtifactID string `json:"artifactId,omitempty"`
	// APIOrigin is the host origin messages are addressed to. Empty for a
	// standalone file, where nothing is posted anywhere.
	APIOrigin string `json:"apiOrigin,omitempty"`
	// Channel is the per-artifact, per-viewer artifact channel the render also
	// inlines for the legacy state bridge. The runtime presents it to the host
	// as proof that it is the document the host rendered, over a MessagePort the
	// host hands out only in answer to a hello (spec §5.6). It is empty for a
	// standalone file, an anonymous or public-share render, and any frame a host
	// could not verify; such a document stays in local mode.
	Channel string `json:"channel,omitempty"`
	// SourceRevision is the artifact source this render's code came from. The
	// runtime pins every commit it makes to it, so a command built by action
	// code that has since been replaced is refused instead of applied under the
	// new rules (spec §5.3). Empty where there is no artifact source to pin — a
	// standalone file, or a document no host is driving.
	SourceRevision string `json:"sourceRevision,omitempty"`
	// Standalone enables the manifest's standalone affordances (data import
	// and export). Always false for a hosted render.
	Standalone bool `json:"standalone,omitempty"`
	// State seeds the state document. A hosted render leaves it nil: the shim
	// already inlined the viewer's state into localStorage, which is the same
	// snapshot and one fewer copy of it in the document.
	State json.RawMessage `json:"state,omitempty"`
}

// Script renders the bootstrap as the inline script both paths emit. The JSON
// is escaped the way encoding/json escapes `<`, `>` and `&` (as \u00NN), so no
// value can terminate the enclosing element.
func (b Bootstrap) Script() string {
	payload, err := json.Marshal(b)
	if err != nil {
		// The struct is all strings and a RawMessage validated at the call
		// site; an unrepresentable value is a bug, and failing closed beats
		// emitting a bootstrap the runtime cannot read.
		payload = []byte(`{"mode":"local","standalone":true}`)
	}
	return "<script>window.ExhibitPortableBootstrap=" + string(payload) + ";</script>"
}

// inlineBlockStart and inlineBlockEnd fence the markup this package inlines.
//
// The fence is what makes materialization idempotent. An exported file is a
// document, and importing it back into Exhibit gives the render and export
// paths a body that already carries a runtime, htmx and a bootstrap. Prepending
// a second copy would leave the frame with two runtimes, two htmx extensions and
// two host listeners over one document. Stripping the previous block first is
// what lets the reimported file be re-rendered (with a hosted bootstrap) or
// re-exported (with a local one) and still hold exactly one copy. The marker is
// reserved for this package: an artifact that writes one is asking to have the
// text between the markers replaced.
const (
	inlineBlockStart = "<!--exhibit-portable:begin-->"
	inlineBlockEnd   = "<!--exhibit-portable:end-->"
)

// standaloneScripts is everything a materialized file needs, in the order the
// document must see it: htmx, then (from the artifact's own script) define(),
// then the runtime — except the runtime only needs the bootstrap before it
// boots, and boot is deferred to DOMContentLoaded, so bootstrap-then-runtime
// then any app script is the order used.
//
// The licence travels with the bytes: a downloaded artifact is a document
// someone may redistribute, and htmx's attribution lives in it rather than in
// a repository they do not have.
func standaloneScripts(b Bootstrap) string {
	a := Bundle()
	var out strings.Builder
	out.WriteString("<!-- htmx " + HTMXVersion + ", Zero-Clause BSD. Licence follows.\n")
	out.WriteString(strings.TrimSpace(string(a.HTMXLicense)))
	out.WriteString("\n-->\n")
	out.WriteString(scriptElement(a.HTMX))
	out.WriteString(b.Script())
	out.WriteString(scriptElement(a.Runtime))
	return out.String()
}

// fenced wraps one copy of the format's inlined markup in the marker that lets a
// later pass recognise and replace it.
func fenced(markup string) string {
	return inlineBlockStart + "\n" + markup + inlineBlockEnd + "\n"
}

// stripInlineBlocks removes every fenced block a previous materialization left.
//
// It removes one newline on each side of the fence as well, because InsertHead
// chooses its own leading newline and fenced writes a trailing one. Without
// that, materializing an already-materialized document would be stable in
// content but accumulate blank lines on every pass.
func stripInlineBlocks(body string) string {
	for {
		start := strings.Index(body, inlineBlockStart)
		if start < 0 {
			return body
		}
		end := strings.Index(body[start:], inlineBlockEnd)
		if end < 0 {
			// An unterminated marker is the artifact's own text, not a block this
			// package wrote. Leaving it alone is safer than truncating a document
			// from a stray comment to its end.
			return body
		}
		end = start + end + len(inlineBlockEnd)
		if start > 0 && body[start-1] == '\n' {
			start--
		}
		if end < len(body) && body[end] == '\n' {
			end++
		}
		body = body[:start] + body[end:]
	}
}

// insertPortable replaces any previous inline block and installs this one. Both
// materialization paths go through it; a path that forgot would be the
// difference between a document that can be reimported and one that doubles.
func insertPortable(body, markup string) string {
	return InsertHead(stripInlineBlocks(body), fenced(markup))
}

// scriptElement wraps JavaScript in an inline script element. `</script` can
// only appear inside a string literal or comment in valid code, where `<\/`
// means the same thing, so escaping it is lossless — and it is the difference
// between a document and a truncated one if a future build ever contains it.
func scriptElement(js []byte) string {
	body := strings.ReplaceAll(string(js), "</script", "<\\/script")
	return "<script>" + body + "</script>\n"
}

// InlineOptions configures standalone materialization.
type InlineOptions struct {
	// State seeds the state document in the file, for an export that
	// deliberately carries the viewer's data. Zero leaves the file clean, which
	// is the default and the documented behaviour of the export route.
	State json.RawMessage
}

// Inline materializes a standalone document: the artifact's own bytes, with the
// portable runtime and htmx inlined and a local bootstrap installed.
//
// found is false for an artifact that declares no portable manifest — a legacy
// artifact, returned byte-identical. An artifact whose manifest is present but
// invalid is returned unmodified and found=false with no error: the stored body
// is someone's artifact, and refusing to export it would be worse than
// exporting it exactly as it behaves today (the runtime is what refuses an
// invalid manifest, in the browser, with a visible message).
func Inline(body string, opts InlineOptions) (out string, found bool, err error) {
	_, found, parseErr := Parse(body)
	if parseErr != nil || !found {
		return body, false, nil
	}
	if err := validateBundle(Bundle()); err != nil {
		return "", true, err
	}
	if len(opts.State) > 0 && !json.Valid(opts.State) {
		return "", true, fmt.Errorf("portableactions: seed state is not valid JSON")
	}
	bootstrap := Bootstrap{Mode: "local", Standalone: true, State: opts.State}
	return insertPortable(body, standaloneScripts(bootstrap)), true, nil
}

// Hosted materializes the render surface's document: the same embedded bytes and
// the same ordering as a standalone file, with a bootstrap that names the host.
//
// It replaces a standalone block rather than adding to it. An artifact may have
// been created from an exported file ("source reimport"), so the stored body can
// already carry a local runtime; rendering it hosted must switch the bootstrap to
// hosted and keep one copy. The report distinguishes "not portable" from
// "portable", exactly as Inline does.
func Hosted(body, artifactID, apiOrigin string) (string, bool) {
	return HostedWithChannel(body, artifactID, apiOrigin, "", "")
}

// HostedWithChannel is Hosted with the viewer's artifact channel, which the
// runtime must present before the host sends it any saved state (spec §5.6),
// and the source revision its commits are pinned to (spec §5.3). The render
// surface passes both only where it inlines that channel for the frame; every
// other caller keeps using Hosted, whose document stays in local mode because
// no host can verify it.
func HostedWithChannel(body, artifactID, apiOrigin, channel, sourceRevision string) (string, bool) {
	if _, found, err := Parse(body); err != nil || !found {
		return body, false
	}
	return insertPortable(body, HostedMarkupWithChannel(artifactID, apiOrigin, channel, sourceRevision)), true
}

// HostedMarkup is the render surface's half of the same contract: the same
// embedded bytes, the same bootstrap, in the same order, for a document that
// runs in a frame on the render origin.
//
// It is inlined rather than linked from a route for one reason: the render
// document is `Cache-Control: no-store` and is re-fetched on every preview
// iteration, so a linked runtime would add a request to a path the CSP and the
// route table would both have to grow. Inlining also makes "the exported file
// and the preview run the same bytes" true by construction rather than by two
// files that must be kept equal.
func HostedMarkup(artifactID, apiOrigin string) string {
	return HostedMarkupWithChannel(artifactID, apiOrigin, "", "")
}

// HostedMarkupWithChannel is HostedMarkup for a verified frame: the same bytes
// and the same ordering, with the viewer's channel in the bootstrap so the
// runtime can prove which document it is before the host sends it state, and
// the source revision every commit from that document is pinned to.
func HostedMarkupWithChannel(artifactID, apiOrigin, channel, sourceRevision string) string {
	a := Bundle()
	var out strings.Builder
	out.WriteString(scriptElement(a.HTMX))
	bootstrap := Bootstrap{Mode: "hosted", ArtifactID: artifactID, APIOrigin: apiOrigin, Channel: channel}
	if channel != "" {
		// A document no host can verify never speaks to one, so it has no
		// commits to pin. Keeping the field off that bootstrap says so.
		bootstrap.SourceRevision = sourceRevision
	}
	out.WriteString(bootstrap.Script())
	out.WriteString(scriptElement(a.Runtime))
	return out.String()
}

// InsertHead inserts markup as early as possible inside the document's <head>,
// so it precedes every script the artifact itself wrote.
//
// It reads the document with a real tokenizer: the first occurrence of "<head>"
// can be a comment or a string literal (an iframe srcdoc is a common shape in
// these artifacts), and inserting there puts the runtime where it never runs.
// The document is returned otherwise unchanged — no re-serialization.
func InsertHead(body, markup string) string {
	if at, ok := headContentStart(body); ok {
		return body[:at] + "\n" + markup + body[at:]
	}
	if at := endHeadStart(body); at >= 0 {
		return body[:at] + markup + "\n" + body[at:]
	}
	return markup + "\n" + body
}

// headContentStart returns the offset just past the document's <head> start
// tag. A <head> after the body has begun is ignored by browsers, and so is
// ignored here.
func headContentStart(body string) (int, bool) {
	z := html.NewTokenizer(strings.NewReader(body))
	offset := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return 0, false
		}
		offset += len(z.Raw())
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		switch name, _ := z.TagName(); string(name) {
		case "head":
			return offset, true
		case "body":
			return 0, false
		}
	}
}

// endHeadStart returns the byte offset of a </head> end tag, or -1.
func endHeadStart(body string) int {
	z := html.NewTokenizer(strings.NewReader(body))
	offset := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return -1
		}
		if tt == html.EndTagToken {
			if name, _ := z.TagName(); string(name) == "head" {
				return offset
			}
		}
		offset += len(z.Raw())
	}
}
