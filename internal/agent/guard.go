package agent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/momja/Exhibit/internal/messages"
)

// The usage-policy guardrail (av-gust).
//
// A hosted instance's agent spends the operator's provider account, and a
// provider that sees repeated usage-policy violations can suspend that account
// for every user at once. The guardrail screens each user message on a model
// the operator configures, before the agent model sees it. The screen itself
// lives in ext/guard.ts, loaded as a second Pi extension; this file is the
// host's half: configuration, and turning the extension's signal into the one
// reply a blocked user sees.
//
// It enforces a usage policy, not a topic. Off-topic use is allowed, and
// bounding spend is the spend cap's job (av-99f4, not yet built). The screen's
// own spend is metered separately, as guardrail rows (noteGuardUsage).

// GuardrailBlockedReply is the only thing a user is told when a message is
// blocked or could not be screened. It is fixed and lives here, in the host,
// so no text the extension or a model produced ever reaches the user on a
// block. A failed screen reads the same as a refusal, so the reply is no
// oracle for probing the screen.
var GuardrailBlockedReply = messages.Text(messages.EnglishUS, "server.agent.guardrailBlocked")

// guardSignal prefixes every notify message ext/guard.ts sends. It must match
// GUARD_SIGNAL there. The word after it says what the signal is: "blocked" and
// "error" mean the extension handled the prompt instead of running it; "usage"
// reports what one screen spent and says nothing about the verdict.
const guardSignal = "exhibit_guard:"

// Guardrail is the screening model's configuration. A nil *Guardrail means no
// guardrail, which is every instance that does not set GUARDRAIL_*.
//
// Provider and Model are Pi's own ids, resolved against Pi's catalog by the
// extension: a classifier model (TypeSafe's Jev, served by several providers)
// or any chat model. They are not checked against providerEnv, because the key
// travels as a per-request option rather than through a provider's
// environment variable, which is also what lets the guardrail and the agent
// share a vendor without sharing a key.
type Guardrail struct {
	Provider string
	Model    string
	APIKey   string
}

// GuardrailFromEnv reads GUARDRAIL_PROVIDER / GUARDRAIL_MODEL /
// GUARDRAIL_API_KEY. All unset is nil: the feature does not exist and no
// instance changes. Some but not all set is an error the caller makes fatal:
// an operator who configured part of a guardrail believes one is running, and
// booting without it is the failure nobody notices.
func GuardrailFromEnv() (*Guardrail, error) {
	g := &Guardrail{
		Provider: strings.TrimSpace(os.Getenv("GUARDRAIL_PROVIDER")),
		Model:    strings.TrimSpace(os.Getenv("GUARDRAIL_MODEL")),
		APIKey:   strings.TrimSpace(os.Getenv("GUARDRAIL_API_KEY")),
	}
	if *g == (Guardrail{}) {
		return nil, nil
	}
	var missing []string
	for _, v := range []struct{ name, value string }{
		{"GUARDRAIL_PROVIDER", g.Provider},
		{"GUARDRAIL_MODEL", g.Model},
		{"GUARDRAIL_API_KEY", g.APIKey},
	} {
		if v.value == "" {
			missing = append(missing, v.name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("a guardrail is partly configured: %s must also be set", strings.Join(missing, ", "))
	}
	return g, nil
}

// env is the guard extension's contract. It names no data fence: a prompt
// carries the user's own words and nothing else (stored content reaches the
// model only as tool results, av-5s7g), so the whole message is what the user
// typed and the screen and the agent see the same words. The extension's
// optional EXHIBIT_GUARD_DATA_FENCE stays unset.
func (g *Guardrail) env() []string {
	return []string{
		"EXHIBIT_GUARD_PROVIDER=" + g.Provider,
		"EXHIBIT_GUARD_MODEL=" + g.Model,
		"EXHIBIT_GUARD_API_KEY=" + g.APIKey,
	}
}

// guardSignalOf recognizes one of the extension's signals in a line of Pi
// output, returning its verb, the detail after it, and true; false for any
// other line. The verb is matched exactly by the caller: treating every
// guard signal as a block would refuse each allowed message the moment the
// screen reported its usage.
func guardSignalOf(line []byte) (verb, detail string, ok bool) {
	var probe struct {
		Type    string `json:"type"`
		Method  string `json:"method"`
		Message string `json:"message"`
	}
	if json.Unmarshal(line, &probe) != nil {
		return "", "", false
	}
	if probe.Type != "extension_ui_request" || probe.Method != "notify" || !strings.HasPrefix(probe.Message, guardSignal) {
		return "", "", false
	}
	verb, detail, _ = strings.Cut(strings.TrimPrefix(probe.Message, guardSignal), " ")
	return verb, detail, true
}

// handleGuardSignal acts on one guard signal. None of them is forwarded to
// the browser: a block becomes the host's fixed reply, a usage report is
// metered, and the rest is operator detail.
func (s *Session) handleGuardSignal(verb, detail string) {
	switch verb {
	case "blocked", "error":
		clean, admission := splitGuardAdmission(detail)
		safeDetail := verb + " " + guardSafeSignalDetail(verb, clean)
		if guardSignalIsInputUnavailable(verb, clean) {
			s.noteGuardInputUnavailableAdmission(admission, safeDetail)
			return
		}
		s.noteGuardBlockedAdmission(admission, safeDetail)
	case "usage":
		s.noteGuardUsage(detail)
	default:
		slog.Warn("unknown guardrail signal", slog.String("session_id", s.ID), slog.String("verb", "unknown"))
	}
}

// guardSignalIsInputUnavailable distinguishes a manifest or attached-text read
// failure from a policy refusal. The guard failed closed before screening, so
// the prompt was handled without a verdict; report it as unavailable input so
// callers keep the draft without displaying a policy-block message.
func guardSignalIsInputUnavailable(verb, detail string) bool {
	if verb != "error" {
		return false
	}
	switch detail {
	case "attachment manifest unavailable", "attachment manifest invalid", "attachment manifest unreadable",
		"attached text unavailable", "attached text too large":
		return true
	}
	return false
}

// splitGuardAdmission separates the extension's optional admission ref from a
// blocked/error detail. Older/no-attachment signals carry none.
func splitGuardAdmission(detail string) (clean, admission string) {
	const marker = " admission="
	i := strings.LastIndex(detail, marker)
	if i < 0 {
		return detail, ""
	}
	ref := detail[i+len(marker):]
	if !validGuardAdmissionRef(ref) {
		return detail, ""
	}
	return detail[:i], ref
}

func validGuardAdmissionRef(ref string) bool {
	if ref == "" || len(ref) > 200 {
		return false
	}
	for _, r := range ref {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// guardSafeSignalDetail reduces extension diagnostics to fixed categories.
// The guard screens attachment names and contents, so a model response or
// provider error that echoes them must never reach operator logs.
func guardSafeSignalDetail(verb, detail string) string {
	switch verb {
	case "blocked":
		if value, ok := strings.CutPrefix(detail, "p(violates)="); ok && safeProbability(value) {
			return detail
		}
		if detail == "chat screen: BLOCK" {
			return detail
		}
		return "refused"
	case "error":
		switch detail {
		case "attachment manifest unavailable", "attachment manifest invalid", "attachment manifest unreadable",
			"attached text unavailable", "attached text too large",
			"guardrail model unavailable", "unknown guardrail model",
			"classifier provider error", "classifier failed", "classifier returned no probability",
			"classifier probability is outside [0, 1]",
			"chat provider error", "screen reply unparseable", "screen failed":
			return detail
		}
		return "screen failed"
	}
	return "unclassified"
}

func safeProbability(value string) bool {
	if value == "" {
		return false
	}
	dot := false
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
		case r == '.' && !dot:
			dot = true
		default:
			return false
		}
	}
	return true
}

// sanitizeGuardBlockedDetail keeps only the fixed signal category even when a
// caller hands noteGuardBlocked a raw detail containing private text.
func sanitizeGuardBlockedDetail(detail string) string {
	verb, rest, found := strings.Cut(detail, " ")
	if !found {
		return detail
	}
	return verb + " " + guardSafeSignalDetail(verb, rest)
}

// noteGuardUsage receives what one screen spent, as the JSON guard.ts sends:
// {"provider","model","usage"}, usage in Pi's shape. The guardrail runs on
// the instance's key whatever key the session uses, so this is operator
// spend — recorded through the metering seam (av-2yws) tagged `guardrail`,
// which is what counts it against the instance ceiling without charging it
// to an owner's budget (av-99f4).
//
// A report that does not parse is logged and dropped: one malformed screen
// report must not disturb the session, and the next screen reports again.
func (s *Session) noteGuardUsage(detail string) {
	var report struct {
		Provider string          `json:"provider"`
		Model    string          `json:"model"`
		Usage    json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal([]byte(detail), &report); err != nil {
		slog.Warn("guardrail usage report did not parse", slog.String("session_id", s.ID))
		return
	}
	usage, ok := decodeUsage(report.Usage)
	if !ok {
		slog.Warn("guardrail usage report carried no usage", slog.String("session_id", s.ID))
		return
	}
	s.RecordGuardrailUsage(report.Provider, report.Model, usage)
}

// noteGuardBlocked replaces the extension's signal with the event the chat UI
// renders. The signal's detail goes to the operator's log only.
func (s *Session) noteGuardBlocked(detail string) {
	s.noteGuardBlockedAdmission("", detail)
}

// noteGuardBlockedAdmission applies a refusal only to its exact admission when
// the signal names one. A late refusal from a stopped screen arrives after its
// pending set was released or superseded, so it must neither mark the next
// prompt blocked nor clear its staged files.
func (s *Session) noteGuardBlockedAdmission(admissionRef, detail string) {
	if !s.guardAdmissionMatches(admissionRef) {
		slog.Warn("ignored superseded guardrail refusal",
			slog.String("session_id", s.ID),
			slog.Int64("owner_id", s.OwnerID),
			slog.String("detail", sanitizeGuardBlockedDetail(detail)))
		return
	}
	s.mu.Lock()
	s.guardBlocked = true
	s.mu.Unlock()
	slog.Warn("agent prompt blocked by the usage-policy guardrail",
		slog.String("session_id", s.ID),
		slog.Int64("owner_id", s.OwnerID),
		slog.String("detail", sanitizeGuardBlockedDetail(detail)))
	ev, _ := json.Marshal(map[string]any{
		"type":    "exhibit_guard_blocked",
		"message": GuardrailBlockedReply,
	})
	s.broadcast(ev)
}

// noteGuardInputUnavailableAdmission records a fail-closed manifest or text
// read failure for its exact live prompt. It deliberately sets no policy
// block and publishes no guard-blocked notice: the prompt simply never
// started, and the API returns the distinct attachment input error.
func (s *Session) noteGuardInputUnavailableAdmission(admissionRef, detail string) {
	if !s.guardAdmissionMatches(admissionRef) {
		slog.Warn("ignored superseded guardrail input failure",
			slog.String("session_id", s.ID),
			slog.Int64("owner_id", s.OwnerID),
			slog.String("detail", sanitizeGuardBlockedDetail(detail)))
		return
	}
	s.mu.Lock()
	s.guardInputFailed = true
	s.mu.Unlock()
	slog.Warn("agent prompt input unavailable to the usage-policy guardrail",
		slog.String("session_id", s.ID),
		slog.Int64("owner_id", s.OwnerID),
		slog.String("detail", sanitizeGuardBlockedDetail(detail)))
}

// guardAdmissionMatches ties a guard signal to the prompt currently being
// screened, releasing an unbound pending set when it matches. A signal from a
// stopped or superseded prompt never disturbs the next admission.
func (s *Session) guardAdmissionMatches(admissionRef string) bool {
	if admissionRef == "" {
		// Legacy/plain prompts have no admission ref; release any unbound
		// staged set as before so it cannot become the next turn's manifest.
		s.discardUnboundPendingAttachments()
		return true
	}
	matched := s.discardUnboundPendingAttachmentsMatching(admissionRef)
	if !matched {
		s.attachmentMu.Lock()
		matched = s.plainPromptRef == admissionRef
		s.attachmentMu.Unlock()
	}
	return matched
}
