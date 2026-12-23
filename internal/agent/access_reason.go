package agent

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Reasons are short feature descriptions rendered as text. Refuse links,
// markup, control characters and common ways to paste an actual credential.
var setupUnsafeReason = regexp.MustCompile(`(?i)(://|www\.|\b(?:data|mailto|javascript):|[<>]|\b[a-z0-9.-]+\.[a-z]{2,}/|\bbearer\s+\S+|\b(?:password|api[ _-]?key|(?:access[ _-]?)?token|secret|authorization)\s*[:=]|\b(?:sk-|gh[pousr]_|github_pat_|xox[baprs]-)[a-z0-9_-]+)`)

// "Basic meeting details" is an ordinary explanation. A Basic credential
// instead encodes a username and password, separated by a colon.
func hasBasicCredential(reason string) bool {
	words := strings.Fields(reason)
	for i := 1; i < len(words); i++ {
		if strings.EqualFold(words[i-1], "basic") {
			value, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(words[i], "="))
			if err == nil && bytes.ContainsRune(value, ':') {
				return true
			}
		}
	}
	return false
}

// ValidAccessReason screens agent notes shown beside an owner decision in
// Review access and Modify. An explanation is never an approval instruction.
func ValidAccessReason(reason string, limit int) bool {
	return reason != "" && utf8.RuneCountInString(reason) <= limit &&
		!strings.ContainsFunc(reason, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) &&
		!setupUnsafeReason.MatchString(reason) && !hasBasicCredential(reason)
}
