package api

import "net/http"

// The agent workspace page is gone (Exh-xj41): the conversation lives on the
// artifact page, whose canonical addresses are
//
//	/artifacts/:id?modify=1&conversation=SID   a saved conversation, read-only
//	/artifacts/:id?modify=1&live=SID           a running one, watched
//
// Everything that ever pointed at /agent — bookmarks, an Activity entry, a
// link pasted into a chat — arrives through this one door. It is a redirect
// and nothing else: it carries no authority of its own, and the destination
// repeats every access check the artifact page always applied, so a URL that
// names somebody else's artifact is refused there rather than here.

// legacyAgentPath is the retired workspace's address.
const legacyAgentPath = "/agent"

// legacyAgentRedirect translates one old agent URL into the surface that
// replaced it.
//
// Bare /agent was the build page (nw-d1dd), so it returns to /new, where a
// build now starts. A URL naming an artifact becomes that artifact's page,
// keeping the one fact worth keeping: which conversation. `live` wins over
// `conversation` because a visitor who followed a live link asked to watch a
// run; `saved_session` is the old name for a stored transcript and is only
// translated when neither modern parameter is present, so a stale bookmark
// still lands on the conversation it named.
//
// A parameter that is not a single safe path segment is refused rather than
// repaired. Normalizing one would be a guess at what a malformed URL meant, and
// normalization is how a redirect becomes a way to leave the app. Access control
// is deliberately absent: the detail page owns it.
func (ro *Router) legacyAgentRedirect(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	artifactID := query.Get("artifact")
	if artifactID == "" {
		// Build entry. Any other query field belonged to a page that no longer
		// exists, so none of it travels: /new takes its brief out of band
		// (Exh-xj41, package A).
		http.Redirect(w, r, "/new", http.StatusFound)
		return
	}
	if !safeIDSegment(artifactID) {
		ro.notFound(w, r)
		return
	}
	if live := query.Get("live"); live != "" {
		if !safeIDSegment(live) {
			ro.notFound(w, r)
			return
		}
		http.Redirect(w, r, artifactConversationURL(artifactID, live, true), http.StatusFound)
		return
	}
	if conversation := query.Get("conversation"); conversation != "" {
		if !safeIDSegment(conversation) {
			ro.notFound(w, r)
			return
		}
		http.Redirect(w, r, artifactConversationURL(artifactID, conversation, false), http.StatusFound)
		return
	}
	if saved := query.Get("saved_session"); saved != "" {
		if !safeIDSegment(saved) {
			ro.notFound(w, r)
			return
		}
		http.Redirect(w, r, artifactConversationURL(artifactID, saved, false), http.StatusFound)
		return
	}
	http.Redirect(w, r, "/artifacts/"+pathEscapeID(artifactID), http.StatusFound)
}

// safeIDSegment reports whether id can be placed in a URL path or query as
// exactly one identifier. Artifact and session ids are UUIDs, so the accepted
// alphabet is deliberately tighter than a path allows: letters, digits, '-' and
// '_'. A '.' is excluded with them, which is what keeps ".." — and with it a
// traversal — from ever being a candidate.
func safeIDSegment(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, char := range id {
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z', char >= '0' && char <= '9':
		case char == '-', char == '_':
		default:
			return false
		}
	}
	return true
}
