package actionworker

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/momja/Exhibit/internal/portableactions"
	"golang.org/x/net/html"
)

// program is everything the runner needs from one artifact body: the validated
// manifest (as the exact JSON the artifact shipped, so handler and validator
// read one document) and the app scripts that call ExhibitPortable.define().
//
// Building a program never executes artifact code. That is the format's rule
// (portable-format.md §8): the manifest is data, and code is only ever run by a
// realm that is about to be discarded.
type program struct {
	manifestJSON string
	manifest     *portableactions.Manifest
	scripts      []string
}

// maxProgramScripts bounds how many app scripts one artifact may contribute.
// A portable artifact has one and a standalone export adds none; the extra
// room is for split app scripts, not for a resource attack.
const maxProgramScripts = 32

// loadProgram parses an artifact body into the pieces a realm evaluates. The
// error is always one of the runner's documented failure codes.
func loadProgram(source string, limits Limits) (*program, *Failure) {
	if len(source) > limits.MaxArtifactBytes {
		return nil, resourceFailure("The artifact is too large to run.")
	}

	manifestJSON, found, err := portableactions.ExtractManifestScript(source)
	if err != nil {
		return nil, artifactFailure(err.Error())
	}
	if !found {
		return nil, artifactFailure("The artifact does not declare portable actions.")
	}
	// ParseManifest is the same validator the render surface and the export
	// path use; a manifest this build cannot read is one no surface may act on.
	manifest, err := portableactions.ParseManifest([]byte(manifestJSON))
	if err != nil {
		return nil, artifactFailure(err.Error())
	}

	scripts, failure := extractAppScripts(source, limits)
	if failure != nil {
		return nil, failure
	}
	if len(scripts) == 0 {
		return nil, artifactFailure("The artifact has no app script to define its actions.")
	}
	return &program{manifestJSON: manifestJSON, manifest: manifest, scripts: scripts}, nil
}

// extractAppScripts returns the artifact's own classic inline scripts, in
// document order.
//
// It deliberately does not look for the `exhibit-portable-app` id: the format
// finds app scripts by their define() call, so an author may split them, and a
// standalone export carries the runtime, htmx and the bootstrap inline without
// those being app code. The exact embedded runtime and htmx bytes are skipped
// by identity, the bootstrap by its marker, and any non-JavaScript or external
// script is ignored because a headless realm can neither fetch nor evaluate it.
func extractAppScripts(source string, limits Limits) ([]string, *Failure) {
	runtimeJS := strings.TrimSpace(string(portableactions.Bundle().Runtime))
	htmxJS := strings.TrimSpace(string(portableactions.Bundle().HTMX))

	z := html.NewTokenizer(strings.NewReader(source))
	var (
		scripts     []string
		total       int
		templateDep int
	)
	for {
		switch z.Next() {
		case html.ErrorToken:
			if errors.Is(z.Err(), io.EOF) {
				return scripts, nil
			}
			return nil, artifactFailure("The artifact body is not valid HTML.")
		case html.StartTagToken:
			name, hasAttr := z.TagName()
			switch string(name) {
			case "template":
				templateDep++
			case "script":
				attrs := scriptAttrs(z, hasAttr)
				if templateDep > 0 || !isInlineClassicScript(attrs) {
					continue
				}
				if z.Next() != html.TextToken {
					continue
				}
				text := string(z.Text())
				trimmed := strings.TrimSpace(text)
				if trimmed == "" ||
					attrs["id"] == portableactions.ManifestScriptID ||
					trimmed == runtimeJS ||
					trimmed == htmxJS ||
					strings.HasPrefix(trimmed, "window.ExhibitPortableBootstrap") ||
					strings.Contains(trimmed, "var ExhibitPortable = (function") {
					continue
				}
				total += len(text)
				if total > limits.MaxScriptBytes {
					return nil, resourceFailure("The artifact's scripts are too large to run.")
				}
				if len(scripts) >= maxProgramScripts {
					return nil, artifactFailure(fmt.Sprintf("The artifact has more than %d app scripts.", maxProgramScripts))
				}
				scripts = append(scripts, text)
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "template" && templateDep > 0 {
				templateDep--
			}
		}
	}
}

// isInlineClassicScript reports whether a script element carries code a bare
// realm can evaluate: an inline classic script, not a module, a data block, an
// external file, or a non-JavaScript type such as text/template.
func isInlineClassicScript(attrs map[string]string) bool {
	if _, external := attrs["src"]; external {
		return false
	}
	// A type may carry parameters ("text/javascript; charset=utf-8"), which
	// browsers ignore; compare the media type only.
	scriptType := strings.TrimSpace(strings.ToLower(strings.SplitN(attrs["type"], ";", 2)[0]))
	switch scriptType {
	case "", "text/javascript", "application/javascript", "text/ecmascript", "application/ecmascript":
		return true
	}
	return false
}

func scriptAttrs(z *html.Tokenizer, hasAttr bool) map[string]string {
	attrs := make(map[string]string, 4)
	for hasAttr {
		var key, value []byte
		key, value, hasAttr = z.TagAttr()
		attrs[strings.ToLower(string(key))] = string(value)
	}
	return attrs
}
