---
id: Exh-zm6e
status: closed
deps: []
links: []
created: 2026-11-30T07:23:55Z
type: bug
priority: 2
assignee: Max Omdal
---
# Exhibit agent requests can exceed OpenRouter’s budget on longer prompts

Production Exhibit agent sessions on artifact `a0605129-af24-4843-83d0-e34d4f24825e` repeatedly fail with OpenRouter HTTP 402 on larger prompts. The reporter confirmed that inference works when they send fewer tokens.

## Reproduction

1. Open the affected artifact in production Exhibit and start a fresh agent session with the platform OpenRouter key and `openai/gpt-6.1-terra`.
2. Submit the larger request that triggered the failure. Check the session UI and `flyctl logs -a exhibit` for `agent provider request failed`.
3. Start another fresh session on the same artifact and model, then submit a shorter version of the request. The reporter observed a successful inference. Exact prompt texts and token counts were unavailable from Fly logs. For a controlled reproduction, use synthetic text of increasing length while keeping the artifact context, model, and attachments fixed.

## Production evidence

All times are UTC on 2026-11-30. Each session below started fresh and names the affected artifact in its start log.

| Session | Started | Provider failure |
| --- | --- | --- |
| `12a250f5-5dd5-4ebf-9d1e-4850ddc7b49d` | 07:07:56.485 | 07:08:13.978 |
| `197a2876-7e69-44a8-a75c-2ac7048c37bd` | 07:15:31.430 | 07:15:41.159 |
| `cbba2e15-6724-4c68-828f-e2eb9660d4ec` | 07:15:49.114 | 07:16:28.636 |
| `ddaea416-47d5-4618-b9b2-ca339ef170e7` | 07:19:48.300 | 07:19:51.283 |

Each failure logged `provider=openrouter model=openai/gpt-6.1-terra`, HTTP 402, `reason=weight_exceeds_budget`, and `limit_source=openrouter_credits`. OpenRouter said the request's maximum cost exceeded available credits. In the first session the prompt endpoint returned 202 at 07:08:11.203 and the artifact state read returned 200 at 07:08:13.177 before the provider rejected the request.

Session `afaac5ce-37a7-47c0-b92c-dae307e270be` accepted a prompt at 07:19:03.870 and had no matching provider error in the retrieved log window. Its event stream closed at 07:19:08.573. These logs do not establish whether that was the successful shorter attempt.

A later read-only query with the exact production key returned $4.48 in account credits and $7.49 remaining on the key's $10 spending limit. These are post-failure readings. OpenRouter documents a separate up-front request budget for some prepaid accounts and estimates request cost from input and allowed output. [OpenRouter limits](https://github.com/OpenRouterTeam/docs/blob/main/api_reference/limits.mdx#in-flight-spending-budget)

## Design

Trace the actual request built by the deployed Pi Bolt version. Exhibit launches Pi in internal/agent/agent.go without an explicit agent output cap and can inject artifact source in internal/agent/ext/source-context.ts. Compare the assembled input size and effective outgoing output limit for passing and failing cases, including max_tokens or max_completion_tokens as applicable. Inspect counts and limits only, excluding credentials, prompt contents, and artifact data. The logs establish the provider rejection but do not isolate which request component pushed it over the budget.

## Acceptance Criteria

Reproduce and explain the size-sensitive 402 with a controlled longer/shorter comparison. Address the Exhibit request budgeting issue at the normal artifact agent entry point and verify that a request that fits the applicable budget reaches inference. For requests that still exceed the budget, surface a clear actionable error. Verify short prompts still work.

## Notes

**2026-12-06T20:38:12Z**

Closed as mitigated after the OpenRouter budget increase reported by the operator. Historical Fly logs from 2026-11-30 07:23 UTC through 2026-12-06 20:37 UTC showed no further OpenRouter budget errors. Exhibit accepted four prompts on the affected artifact on December 1–2 without a logged provider failure. A comparable long-prompt completion remains unverified.
