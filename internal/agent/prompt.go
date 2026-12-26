package agent

import (
	"bytes"
	"embed"
	"regexp"
	"strings"
	"text/template"

	"github.com/momja/Jigsmith/internal/agentguidance"
)

// Every model-facing prompt lives in prompts/*.tmpl, one file per prompt, so
// the text can be read, reviewed and diffed as prose. They are parsed once at
// package init; a template that fails to parse stops the binary from starting
// rather than surfacing on the first session.
//
//go:embed prompts/*.tmpl
var promptFS embed.FS

// The shared guidance (agentguidance) is parsed into the same set, so a
// prompt here includes it by file name: what an artifact is says the same
// thing to Pi as to an agent reaching Jigsmith over MCP.
var promptTemplates = template.Must(template.Must(template.New("").Option("missingkey=error").
	ParseFS(promptFS, "prompts/*.tmpl")).ParseFS(agentguidance.FS, "*.tmpl"))

// renderPrompt executes prompts/<name>.tmpl. The single trailing newline an
// editor adds to the file is not part of the prompt. Templates take only
// server-authored values: nothing ingested from an artifact is ever passed in.
func renderPrompt(name string, data any) string {
	var out bytes.Buffer
	if err := promptTemplates.ExecuteTemplate(&out, name+".tmpl", data); err != nil {
		panic("agent: render prompt " + name + ": " + err.Error())
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// GenerateWidgetPrompt is the entire user turn the "Generate widget" button
// sends. It is a server-side constant on purpose: the button takes no input, so
// there is nothing a caller can put into the model's context through that
// route. Everything that makes the result a *widget* is in the session's system
// prompt (CreateOpts.WidgetOnly), not here.
var GenerateWidgetPrompt = renderPrompt("generate_widget", nil)
var GenerateHomePrompt = renderPrompt("generate_home", nil)

var UpdateThemesPrompt = renderPrompt("update_themes", nil)

// This file assembles a session's context: what Jigsmith says (the system
// prompt), and how it tells the model to treat everything Jigsmith did *not*
// author. That material — an artifact's source, its title, its stored state, an
// element the user picked — reaches the model only as tool results, never as
// text in a system or user message. A tool result is its own message role, so
// the boundary between data and instruction is the conversation's structure
// rather than a delimiter inside a string: there is nothing for content to
// forge, and nothing to carry from one process to the next when a chat is
// resumed. See docs/security.md §5.

// rolePrompt is the instruction half of the context, and it is entirely
// server-authored. No artifact title, body, id, or other ingested text is ever
// interpolated into it: a URL-ingested artifact's <title> comes from a remote
// page, and the system role is the last place attacker-authored text should
// sit (av-e0yj).
var rolePrompt = renderPrompt("role", nil)

// dataContract tells the model how to read what its tools return. It is
// appended to whatever role prompt is in force, so an operator override cannot
// drop it.
//
// It is static, and that is the point of the design: it names no per-session
// secret, because the boundary it describes is the conversation's own
// structure — tool results are a separate message role — rather than a marker
// inside a string. What it adds is the instruction the structure cannot carry:
// that a tool result is material, however much it reads like a command.
var dataContract = renderPrompt("data_contract", nil)

var questionGuidance = renderPrompt("question_guidance", nil)
var themeGuidance = renderPrompt("theme_guidance", nil)

// modePrompt is the paragraph naming what this particular session is for.
//
// The cases are mutually exclusive, which is why this is a switch and not two
// ifs. A widget-only session must NOT also get the edit-an-artifact paragraph:
// that one tells the model to save with edit_artifact/write_artifact, which is precisely
// what a "generate this artifact's tile" session must never do (av-fafu).
//
// Note what is absent: the artifact's id and title. The tools take no id, so
// naming one would be decoration — and the title is the single most
// attacker-controllable field on a URL-ingested artifact, so it reaches the
// model only inside a tool result or not at all (av-e0yj).
func modePrompt(opts CreateOpts) string {
	switch {
	case opts.HomeOnly:
		return "\n\n" + renderPrompt("mode_home_only", nil)
	case opts.WidgetOnly:
		return "\n\n" + renderPrompt("mode_widget_only", nil)
	case opts.ArtifactID != "":
		return "\n\n" + renderPrompt("mode_edit", opts.MobileDeviceID == "")
	}
	return ""
}

// Platform capabilities are explicit session facts. The default instance has
// no relay; its prompt must never promise requests the server cannot service.
func networkGuidance(opts CreateOpts) string {
	if opts.WidgetOnly || opts.HomeOnly {
		return "\n\n" + renderPrompt("network_widget", nil)
	}
	if !opts.NetworkRelayEnabled {
		return "\n\n" + renderPrompt("network_disabled", nil)
	}
	guidance := "\n\n" + renderPrompt("network_relay", nil)
	if opts.ConnectionsEnabled {
		guidance += "\n\n" + renderPrompt("network_connections", nil)
	}
	return guidance
}

// inferenceGuidance teaches window.jigsmith.ai for the kinds the instance
// offers (Config.InferenceKinds). With none it is empty, so an instance with
// inference off says nothing about AI and its prompt is unchanged. A widget
// never calls AI, so a widget-only session gets none either.
func inferenceGuidance(aiKinds []string, opts CreateOpts) string {
	if opts.WidgetOnly || opts.HomeOnly {
		return ""
	}
	ai, err := agentguidance.AIFor(aiKinds)
	if err != nil {
		panic("agent: " + err.Error()) // NewManager validated the kinds
	}
	if !ai.Any() {
		return ""
	}
	return "\n\n" + renderPrompt("inference", ai)
}

// buildSystemPrompt composes the session's system prompt: the role half
// (overridable by config), the platform capabilities the instance offers, the
// paragraph naming this session's mode, and the always-present contract on how
// to read tool results.
func buildSystemPrompt(override string, aiKinds []string, opts CreateOpts) string {
	// An automatic theme edit has no chat or widget tools. Include the
	// shared UI vocabulary without the interactive authoring workflow.
	if opts.ThemeUpdate {
		return renderPrompt("mode_theme_update", override)
	}
	role := override
	if role == "" {
		role = rolePrompt
		if opts.HomeOnly {
			role = renderPrompt("role_home", nil)
		} else if opts.WidgetOnly {
			role = renderPrompt("role_widget", nil)
		} else if opts.HostedActions {
			role = renderPrompt("role", true)
		}
	}
	guidance := ""
	if !opts.WidgetOnly && !opts.HomeOnly {
		guidance = "\n\n" + questionGuidance
		if opts.MobileDeviceID != "" {
			guidance += "\n\n" + renderPrompt("mobile", nil)
		} else {
			if opts.ArtifactID != "" {
				guidance += "\n\n" + themeGuidance + "\n\n" + renderPrompt("permissions", nil)
			}
		}
	}
	return role + networkGuidance(opts) + inferenceGuidance(aiKinds, opts) + modePrompt(opts) + guidance + "\n\n" + dataContract
}

// selectionNotice is the fixed text appended to a prompt that carries a
// selection. It states that elements were selected, where to read them, and
// what the request's numbered marks mean; it carries none of their content,
// which is untrusted and arrives only through get_selection.
//
// It is also where the client's own instruction used to live (Exh-xj41): the
// host page appended "Marks refer to the numbered selections…" to the person's
// message, so every transcript, observer tab and conversation title showed it as
// their words. Nothing here knows what the client typed, so the client stopped
// typing it and this notice says the same thing instead.
func selectionNotice(n int) string {
	return renderPrompt("selection_notice", struct{ Count int }{n})
}

// resumedNotice is the sentence the first prompt of a resumed conversation
// carries. Everything the model remembers of the artifact was true when the
// conversation last ran; it may have been edited since, or rolled back, and a
// model given a long history is inclined to trust what it already holds. This
// freshness check belongs at the resume boundary, not after each own save.
// It is fixed text, authored here, so it can sit in the user's message like the
// selection notice does — nothing in it comes from the artifact.
var resumedNotice = renderPrompt("resumed_notice", nil)
var interruptedNotice = renderPrompt("interrupted_notice", nil)

// WithConnectionNotice identifies the service selected for this turn. Only a
// configured app name or an approved hostname belongs here. Keep account
// labels, credentials and the text of any suggestion out of the prompt.
func WithConnectionNotice(message, app string) string {
	return message + "\n\n" + renderPrompt("connection_notice", app)
}

var connectionNoticePattern = regexp.MustCompile(`\n\n\(The user attached the linked service "[^\n]*" to this message\.\)$`)

// selectionNoticePattern matches selectionNotice for any count, so the person's
// own words can be recovered from a prompt that carries one. The second
// sentence about numbered marks is optional because a conversation kept before
// it existed still ends at "get_selection." — those prompts are read back too.
var selectionNoticePattern = regexp.MustCompile(`\n\n\(The user selected \d+ elements? in the artifact preview — read (?:it|them) with get_selection(?:\. The marks are numbered, so make small targeted edits)?\.\)$`)

// trimmedNotePattern matches the note the host page appends when a request's
// marked context did not all fit in the payload. The page writes it and the
// person never does, so it is stripped like the session's own notices.
var trimmedNotePattern = regexp.MustCompile(`\n\n\(Some marked context was trimmed to fit this request\.\)$`)

// withoutHostNotices returns what the person wrote, without the notes the model
// was given about the request: the session's selection and resume notices, and
// the host page's note that some marked context was trimmed. They are
// instructions and facts about the request, not the person's message, and a
// transcript or a conversation title that showed them would read as though the
// person had typed them (Exh-xj41).
func withoutHostNotices(text string) string {
	text = strings.TrimSuffix(text, "\n\n"+resumedNotice)
	text = strings.TrimSuffix(text, "\n\n"+interruptedNotice)
	text = selectionNoticePattern.ReplaceAllString(text, "")
	text = connectionNoticePattern.ReplaceAllString(text, "")
	return trimmedNotePattern.ReplaceAllString(text, "")
}
