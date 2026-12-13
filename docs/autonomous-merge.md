# Autonomous PR merge

Only merge through GitHub for a small, well-defined change or bug fix when
the user explicitly authorizes completion through merge for that task.

1. Delegate independent review to a fresh agent uninvolved in implementation.
   Have it assess the final diff against the request, repository instructions,
   verification evidence and eligibility for autonomous merge.
2. Resolve every blocking finding. The author cannot override objections.
   Record the reviewer's explicit `PASS` and reviewed commit SHA on the PR.
   Repeat review after any change to the PR head.
3. Verify the approved SHA is still the head, relevant verification and required
   CI checks passed for it, GitHub permits merging without bypassing protections,
   and no human review objection remains unresolved.
4. Merge through GitHub, verify success and report the PR and verification results.

If scope grows beyond authorization, evidence is missing or material disagreement
remains, stop and ask the user for the specific decision needed.
