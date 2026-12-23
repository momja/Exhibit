# Tickets and pull requests

Use `tk help` for commands. Start every commit subject, including ticket commits,
with the actual ticket ID followed by a colon and space, as in
`Exh-aft12: Add commit message convention`.

Ticket IDs keep the `Exh-` prefix from the project's former name, Exhibit. `tk`
takes the prefix from the name of the directory you run it in, so create tickets
in a checkout named `Exhibit`:
`git clone https://github.com/momja/Jigsmith.git Exhibit`.

1. Commit new tickets directly to local `main`. Before branching, run
   `tk start <id>` on `main` and commit the status so others see the claim.
2. Develop in a separate worktree on `feature/{id}/{description}` or
   `bug/{id}/{description}`. Combine dependent branches on a separate merge branch.
3. Run `tk close <id>` and commit the closed ticket on the work branch before
   opening the PR. You may push non-release work branches.
4. Open the PR for human review. If the user explicitly authorizes merging
   this PR, follow the [autonomous merge checklist](docs/autonomous-merge.md).
