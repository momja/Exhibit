---
id: Exh-3p7p
status: open
deps: []
links: []
created: 2026-12-20T11:42:26Z
type: bug
priority: 2
assignee: Max Omdal
tags: [auth, state]
---
# A brief Clerk outage signs pages out instead of asking them to retry

On a hosted instance, a request with a valid Clerk session gets 401 whenever the server cannot reach Clerk to look up the session's identity: clerkSessionUser (internal/api/clerk.go) treats any Identity error, including a timeout or a 5xx from Clerk's backend and a failed UpsertHostedUser, as no session, and authMiddleware answers 401. The identity cache (at most 30 s) hides this only while it is warm.

A browser cannot tell that 401 from an ended session. Since Exh-3qkq, an artifact's page renews the session and sends a refused save once more, but if the lookup fails again the save is held as if the person had been signed out: the banner appears and the page must be reloaded. Other pages show their own sign-in errors.

Found in the Codex review of PR #381 (Exh-3qkq, round 4). Not changed there: it predates that PR, which only makes it less likely to show.

## Design

Distinguish verification that could not be done from a session that is invalid, revoked or disabled. Return 503 (retryable) for a Clerk timeout or 5xx and for a database failure while resolving the hosted user, and keep 401 for an invalid token, a session that is not active, a banned or locked Clerk user and a locally disabled account. The frame host already retries 5xx.

## Acceptance Criteria

- A Clerk identity lookup that times out or gets a 5xx answers 503, not 401, and the artifact page's save is retried and saves once Clerk answers.
- An invalid, ended or revoked session and a disabled account still answer 401.
- A middleware-to-state-save test covers a transient lookup failure followed by recovery.

