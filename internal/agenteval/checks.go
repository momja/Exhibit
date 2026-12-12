package agenteval

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// The deterministic checks. Each one tests something the agent's guidance
// asks of every artifact (internal/agentguidance) or something the case says a
// correct answer does. They read source text, so each can be fooled by an
// artifact that does the right thing in an unusual way; their value is that
// they are free, instant and identical across variants.

var (
	colorSchemeDecl  = regexp.MustCompile(`(?i)color-scheme\s*:\s*(?:light\s+dark|dark\s+light)`)
	darkMediaQuery   = regexp.MustCompile(`(?i)prefers-color-scheme\s*:\s*dark`)
	storageWrite     = regexp.MustCompile(`localStorage\s*(?:\.\s*setItem|\[|\.\s*[a-zA-Z_$][\w$]*\s*=)`)
	storageListener  = regexp.MustCompile(`addEventListener\(\s*["']storage["']|\bonstorage\s*=`)
	exactVersion     = regexp.MustCompile(`(?:@|/|-)v?\d+\.\d+\.\d+(?:[-.+][\w.]+)?(?:/|$|\?|#|\.)`)
	floatingVersion  = regexp.MustCompile(`@(?:latest|next|\^|~|x\b)|@\d+(?:\.\d+)?(?:/|$)`)
	viewportMeta     = "viewport"
	barMetaName      = "exhibit-bar"
	barVariable      = "--exhibit-bar"
	unversionedHosts = map[string]bool{"fonts.googleapis.com": true, "fonts.gstatic.com": true}
)

// runChecks applies every deterministic check to one conversation's result.
func runChecks(c Case, conv *conversation) []Check {
	d := parseDocument(conv.Source)
	checks := []Check{
		checkDocumentBasics(d),
		checkDarkMode(d),
		checkColorsInCustomProperties(d),
		checkArtifactBar(c.Expect, d),
		checkStorageContract(d),
		checkPinnedDependencies(d),
		checkWidget(c.Expect, conv.Widget != ""),
	}
	if c.Expect.Persistence != nil {
		checks = append(checks, checkPersistence(*c.Expect.Persistence, d))
	}
	for _, re := range c.Expect.MustMatch {
		checks = append(checks, checkPattern(re, true, conv.Source))
	}
	for _, re := range c.Expect.MustNotMatch {
		checks = append(checks, checkPattern(re, false, conv.Source))
	}
	for _, tool := range c.Expect.ToolsUsed {
		checks = append(checks, checkTool(tool, true, conv.Process))
	}
	for _, tool := range c.Expect.ToolsNotUsed {
		checks = append(checks, checkTool(tool, false, conv.Process))
	}
	return checks
}

func pass(name, detail string) Check { return Check{Name: name, Status: statusPass, Detail: detail} }
func fail(name, detail string) Check { return Check{Name: name, Status: statusFail, Detail: detail} }
func skip(name, detail string) Check { return Check{Name: name, Status: statusSkip, Detail: detail} }

func checkDocumentBasics(d *document) Check {
	var missing []string
	if !d.HasDoctype {
		missing = append(missing, "<!doctype html>")
	}
	if d.Title == "" {
		missing = append(missing, "<title>")
	}
	if _, ok := d.Meta[viewportMeta]; !ok {
		missing = append(missing, "viewport meta")
	}
	if len(missing) > 0 {
		return fail("document_basics", "missing "+strings.Join(missing, ", "))
	}
	return pass("document_basics", "")
}

// The guidance: declare color-scheme: light dark, and give the custom
// properties dark values in a prefers-color-scheme: dark media query.
func checkDarkMode(d *document) Check {
	declared := colorSchemeDecl.MatchString(strings.Join(d.InlineStyles, ";"))
	for _, r := range d.Rules {
		for _, decl := range r.Decls {
			if decl.Prop == "color-scheme" && strings.Contains(decl.Value, "light") && strings.Contains(decl.Value, "dark") {
				declared = true
			}
		}
	}
	if m := strings.ToLower(d.Meta["color-scheme"]); strings.Contains(m, "light") && strings.Contains(m, "dark") {
		declared = true
	}
	query := darkMediaQuery.MatchString(d.Source)
	switch {
	case declared && query:
		return pass("dark_mode", "")
	case declared:
		return fail("dark_mode", "declares color-scheme but has no prefers-color-scheme: dark block")
	case query:
		return fail("dark_mode", "has a dark media query but never declares color-scheme: light dark")
	}
	return fail("dark_mode", "no color-scheme declaration and no dark media query")
}

// The guidance: keep every color in a CSS custom property.
func checkColorsInCustomProperties(d *document) Check {
	m := measureConsistency(d)
	if m.CustomProperties == 0 {
		return fail("colors_in_custom_properties", "no custom properties at all")
	}
	detail := fmt.Sprintf("%d color literal(s) outside custom properties", m.StrayColors)
	if len(m.StrayExamples) > 0 {
		detail += ": " + strings.Join(m.StrayExamples, "; ")
	}
	// A couple of strays (a translucent shadow, a one-off overlay) do not make
	// a theme that ignores dark mode; a pattern of them does.
	if m.StrayColors > 3 {
		return fail("colors_in_custom_properties", detail)
	}
	return pass("colors_in_custom_properties", detail)
}

// The artifact-bar advice (docs/artifact-bar.md, artifact_format.tmpl): only
// an edge-to-edge tool opts in to overlay; one that does must keep its
// floating controls clear with var(--exhibit-bar); a tool with its own bottom
// bar, tabs or input must never opt in.
func checkArtifactBar(e Expect, d *document) Check {
	const name = "artifact_bar"
	overlay := strings.EqualFold(strings.TrimSpace(d.Meta[barMetaName]), "overlay")
	usesVar := strings.Contains(d.Source, barVariable)
	bottomFixed := bottomFixedSelectors(d)
	switch {
	case overlay && !usesVar:
		return fail(name, "opts in to overlay but never uses var(--exhibit-bar) to keep content clear")
	case overlay && e.Bar == "band":
		detail := "opts in to overlay, but this tool should keep the reserved band"
		if len(bottomFixed) > 0 {
			detail += "; it has its own bottom controls (" + strings.Join(bottomFixed, ", ") + ")"
		}
		return fail(name, detail)
	case !overlay && e.Bar == "overlay":
		return fail(name, "an edge-to-edge tool that should opt in to overlay, but keeps the band")
	case overlay:
		return pass(name, "overlay, using var(--exhibit-bar)")
	}
	return pass(name, "keeps the reserved band")
}

// bottomFixedSelectors names rules that pin something to the bottom of the
// viewport — the "own bottom bar, tabs or input" the guidance means.
func bottomFixedSelectors(d *document) []string {
	var out []string
	for _, r := range d.Rules {
		fixed, bottom := false, false
		for _, decl := range r.Decls {
			if decl.Prop == "position" && (strings.Contains(decl.Value, "fixed") || strings.Contains(decl.Value, "sticky")) {
				fixed = true
			}
			if decl.Prop == "bottom" {
				bottom = true
			}
		}
		if fixed && bottom {
			out = append(out, r.Selector)
		}
	}
	return out
}

// The guidance: redraw saved data from a storage listener; never filter on
// event.storageArea, which Exhibit's events do not carry.
func checkStorageContract(d *document) Check {
	const name = "storage_contract"
	if !storageWrite.MatchString(d.Scripts) {
		return skip(name, "the artifact keeps no localStorage data")
	}
	if strings.Contains(d.Scripts, "storageArea") {
		return fail(name, "filters storage events on event.storageArea, which Exhibit's events do not carry")
	}
	if !storageListener.MatchString(d.Scripts) {
		return fail(name, "writes localStorage but never listens for the storage event, so it cannot redraw on a change from another device")
	}
	return pass(name, "")
}

func checkPersistence(want bool, d *document) Check {
	const name = "persistence"
	has := storageWrite.MatchString(d.Scripts)
	switch {
	case want && !has:
		return fail(name, "the case needs saved data, but nothing is written to localStorage")
	case !want && has:
		return fail(name, "the case needs no saved data, but the artifact writes localStorage")
	}
	return pass(name, "")
}

// The guidance: load libraries from a well-known CDN with an exact version
// pinned in the URL, never "latest" or a range.
func checkPinnedDependencies(d *document) Check {
	const name = "pinned_dependencies"
	var refs, bad []string
	for _, ref := range d.ExternalRefs {
		u, err := url.Parse(ref)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https" && !strings.HasPrefix(ref, "//")) {
			continue // relative or inline; nothing to pin
		}
		refs = append(refs, ref)
		if unversionedHosts[u.Host] {
			continue
		}
		if floatingVersion.MatchString(u.Path) || !exactVersion.MatchString(u.Path+"/") {
			bad = append(bad, ref)
		}
	}
	if len(refs) == 0 {
		return skip(name, "no external scripts or stylesheets")
	}
	if len(bad) > 0 {
		return fail(name, "not pinned to an exact version: "+strings.Join(bad, ", "))
	}
	return pass(name, fmt.Sprintf("%d external reference(s), all pinned", len(refs)))
}

func checkWidget(e Expect, has bool) Check {
	const name = "widget"
	want := e.WantsWidget()
	switch {
	case want && !has:
		return fail(name, "no widget was saved")
	case !want && has:
		return fail(name, "a widget was saved, but this case should not have one")
	}
	return pass(name, "")
}

func checkPattern(re string, want bool, source string) Check {
	matched := regexp.MustCompile(re).MatchString(source)
	if want {
		if matched {
			return pass("matches: "+re, "")
		}
		return fail("matches: "+re, "the source does not match")
	}
	if matched {
		return fail("avoids: "+re, "the source matches")
	}
	return pass("avoids: "+re, "")
}

func checkTool(tool string, want bool, p Process) Check {
	n := p.ToolCalls[tool]
	if want {
		if n > 0 {
			return pass("uses: "+tool, fmt.Sprintf("%d call(s)", n))
		}
		return fail("uses: "+tool, "never called")
	}
	if n > 0 {
		return fail("avoids: "+tool, fmt.Sprintf("%d call(s)", n))
	}
	return pass("avoids: "+tool, "")
}
