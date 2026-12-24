// What credential a server-rendered page hands its own JavaScript (av-5imk).
//
// The gallery pages are HTML: they sit outside the API's auth group and their
// scripts authenticate their own fetches. For as long as every page visitor was
// the operator, embedding the process's `AUTH_TOKEN` in each page's bootstrap
// <script> was the whole mechanism, and it was correct.
//
// Sessions (av-30rj) and public mode (av-wmp6) ended that. A page's visitor is
// now a property of the *request* — a logged-in user, an anonymous reader, or
// the operator of a single-user instance — and only the last of the three is
// entitled to the service token. Emitting it unconditionally handed a
// session-authenticated browser a second, stronger credential that logout
// cannot revoke: deleting the session row does nothing about a token already
// sitting in page source the visitor has loaded, and that token can only be
// withdrawn by rotating the secret for everyone. The session layer keeps its
// promise; the page bootstrap was breaking it.
//
// So the credential is derived here, from the request, and nowhere else. Every
// page render calls pageCredentials and passes the result to its template; no
// handler reads ro.cfg.AuthToken for this purpose again.
package api

import (
	"context"
	"net/http"

	"github.com/momja/Jigsmith/internal/messages"
)

// pageCredentials is what a server-rendered page's bootstrap <script> tells the
// page's own JavaScript about the authority it is running with. It is embedded
// in each page's view model, so the templates read `.Token` and `.ReadOnly`
// whichever page they are.
//
// Two fields rather than one because "no token" means two different things and
// the page has to tell them apart: a session-authenticated browser holds a
// credential it simply does not need to be handed again, while an anonymous
// visitor holds none at all. The first may still write; the second may not, and
// a page that cannot distinguish them would either send doomed mutations or
// refuse legitimate ones.
type pageCredentials struct {
	Clerk *clerkView

	// Token is the bearer credential the page's fetches carry, or "" when the
	// visitor already has one (a session cookie the browser attaches
	// automatically) or is entitled to none.
	Token string
	// ReadOnly says this visitor may not mutate, so the page's JS refuses
	// writes locally rather than sending them to be refused. It is the seam
	// the public-page tickets (av-eu3v, av-epnt, av-n8v5) hang adaptive chrome
	// off; withholding a credential is this ticket's job, dressing the page
	// for it is theirs.
	ReadOnly bool
	// StateWritable is the one exception carved out of ReadOnly, and it exists
	// because the two answer different questions (av-v991). ReadOnly is about
	// the artifact — its body, its allowlist, its capability approvals, all of
	// which belong to its owner. This is about what the artifact *saves while
	// you use it*, which belongs to whoever is using it: a recipient's todo
	// list is theirs, and on a 'shared' artifact the board is the point of the
	// grant. Refusing it would leave a granted tool forgetting everything on
	// every reload, which is not a shared tool at all.
	//
	// It is emphatically NOT "read-only, but". An anonymous visitor has no
	// principal to write as, so this is false for them and the route would
	// refuse them anyway; what it admits is exactly a signed-in person on an
	// artifact they may reach, which is the same predicate the store's
	// ...AsViewer methods enforce in SQL. The page and the server therefore
	// agree by construction rather than by two rules that must be kept in step.
	StateWritable      bool
	RelayEnabled       bool
	ConnectionsEnabled bool
	// Locale is the request's locale, so a page and the fragments that later
	// refresh parts of it are written in one language. Read it through
	// locale(), which treats the zero value as English (US).
	Locale messages.Locale
}

// locale is the locale the page is written in.
func (c pageCredentials) locale() messages.Locale {
	if c.Locale == "" {
		return messages.EnglishUS
	}
	return c.Locale
}

// pageCredentials answers what this request's page render may embed.
//
// Three cases, in the order they are decided:
//
//  1. **Session-authenticated browser → no token.** The cookie is a real,
//     per-user, server-side revocable credential that the browser already
//     sends on every same-origin fetch, so the embedded bearer token is
//     vestigial — and, being the operator's, strictly worse than vestigial.
//     authMiddleware checks the session before anything else, so the page's
//     API calls authenticate on the cookie alone.
//
//  2. **Anonymous visitor on a public instance → no token, read-only.** There
//     is no credential to give someone who presented none. Nothing marks a
//     *page* request as a public visitor yet (av-wmp6 marks API requests
//     only), so this branch is dormant; it exists so that the ticket which
//     opens a page to anonymous readers inherits the answer instead of
//     inventing one.
//
//  3. **No login configured at all → the static token, as before.** Such an
//     instance issues no sessions, so the static token is the only credential
//     its page JS can authenticate with, and its page visitor is by
//     construction the operator who holds that token anyway. Nothing changes
//     for the self-hoster; TestSingleUserPageStillCarriesTheStaticToken pins
//     that.
//
// Case 3 is written as "no login" rather than "no session", deliberately. On an
// instance that *has* one, a page render that resolved no session is either a
// public visitor or a hole in sessionGate — and the token is not the right
// answer to either. Falling back to it would make every future gap in the gate
// a credential leak instead of a 401.
//
// It asks loginEnabled, not identityEnabled. The argument above never had
// anything to do with OIDC specifically — it is about whether this instance
// issues sessions at all — but the test was spelled as the provider, which left
// local-credential instances (av-q30x, av-rzvf) falling through to the token on
// exactly the reasoning that says they should not. No page route could reach
// that branch, because every one of them sits inside sessionGate's group; the
// asymmetry was a latent one, and it is the *default* shape now that av-jviu
// seeds an account on first boot. A defence that holds only for the
// configuration nobody runs is not a defence.
func (ro *Router) pageCredentials(r *http.Request) pageCredentials {
	ctx := r.Context()
	anonymous := publicVisitor(ctx)
	p := principalFromCtx(ctx)
	readOnly := p.ReadOnly
	return pageCredentials{
		Clerk:              ro.clerkView(r),
		Token:              ro.pageToken(ctx, anonymous),
		RelayEnabled:       ro.cfg.Relay.Enabled && !anonymous,
		ConnectionsEnabled: ro.cfg.Connections != nil && !anonymous,
		// Derived from the resolved Principal, not recomputed from
		// publicVisitor: ReadOnly is its own field precisely because a future
		// principal (a shared artifact's viewer, av-7k7b) may be read-only
		// without being anonymous, and this must not hardcode the two as one.
		ReadOnly: readOnly,
		// A visitor writes state when they have a principal to write it as.
		// That is the whole rule: a public instance's anonymous reader has
		// none, and everyone else — the operator on a static token, a
		// signed-in person, and (below) a recipient — has one. A request no
		// gate resolved (PrincipalNone) on a login-enabled instance has no
		// credential behind it either: the state routes would 401 it, so
		// StateWritable must not promise the page's JS otherwise. The
		// single-user instance keeps the fallback below — with no login
		// there is no second credential to resolve, and its visitor is by
		// construction the operator who already holds the static token.
		StateWritable: !anonymous && !readOnly && (!ro.loginEnabled() || p.Kind != PrincipalNone),
		Locale:        requestLocale(r),
	}
}

// forArtifactOwnedBy narrows this request's credentials to the one artifact a
// page is about: a visitor who does not own it may not mutate it (av-awr4).
//
// It only ever *removes* authority — `||`, never an assignment — so a
// principal that was already read-only stays read-only whoever owns what it is
// looking at. That direction is the whole safety of putting a per-artifact
// fact into a per-request field.
//
// A recipient is exactly the principal pageCredentials.ReadOnly was given its
// own field for: read-only without being anonymous. It is deliberately the
// same flag rather than a second one beside it, because the failure this
// prevents is a page offering a control the credential will refuse — two flags
// are two things to keep in agreement, and the disagreement *is* the bug. So
// the detail template's chrome and api.js's local refusal are one decision:
// nothing is rendered that could not be sent, and nothing is sent that would
// not be honoured.
//
// The narrowing lives here rather than in the resolved Principal because
// ownership is a property of an (viewer, artifact) pair and a Principal is
// resolved before any artifact is known. A recipient still owns their own
// library, and reading somebody else's shelf must not lock them out of it.
//
// StateWritable is deliberately left alone here, and that asymmetry is the
// point (av-v991): not owning an artifact is a reason you may not change it,
// and no reason at all that the data you type into it should evaporate. This
// method is only ever reached after the grant accessor admitted the visitor,
// so "not the owner" means "a recipient" and never "a stranger" — and the
// store enforces that same predicate again on the write, so nothing here is
// the thing holding the line.
func (c pageCredentials) forArtifactOwnedBy(viewerID, ownerID int64) pageCredentials {
	c.ReadOnly = c.ReadOnly || viewerID != ownerID
	return c
}

func (ro *Router) pageToken(ctx context.Context, anonymous bool) string {
	if sessionAuthed(ctx) || anonymous || ro.loginEnabled() {
		return ""
	}
	return ro.cfg.AuthToken
}
