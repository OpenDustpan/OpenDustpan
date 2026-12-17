---
version: 1
---

Short form: the commit signal of the AI pull request check also counts the
Codex commit email.

## Problem

**Persona: maintainer.** `scripts/check-ai-pr-spec.sh` counts a pull request
as AI-authored when a commit has the author email `noreply@anthropic.com`, or
when the body has a line that starts with `Tool:` or `AI tool:`. Codex agent
sessions commit as `Codex <codex@openai.com>`. A Codex pull request with no
`Tool:` line and no change link gets "no AI signal; the pull request is a
person's pull request" and passes.

## Evidence

- `scripts/check-ai-pr-spec.sh`: the commit check is
  `grep -Eq '^[[:space:]]*noreply@anthropic\.com[[:space:]]*$'`.
- `git log --format='%ae' origin/main..<branch>` over the remote branches on
  16 December 2026: 1610 commits by `noreply@anthropic.com`, 138 by
  `codex@openai.com`, and no other agent identity.
- The owner review of the check, 16 December 2026: "add `codex@openai.com`
  and each other agent identity in use to the commit signal, as a list in the
  script, through an update of the change". ADR 421 records it.

## Fix boundary

- The commit signal of `scripts/check-ai-pr-spec.sh` reads a list of agent
  emails: `noreply@anthropic.com` and `codex@openai.com`. A commits file line
  that is one of these emails, with optional blank space around it, marks the
  pull request as AI-authored.
- The match stays exact: a line that holds an email from the list as part of
  a longer address does not count.
- The body signal, the link rules and the CI step do not change.

## Check

The table test `TestCheckAIPRSpec` passes, with a new case: a commit by
`codex@openai.com` and no `Tool:` line makes the pull request AI-authored.

## ADR check

**ADR 375: AI-authored pull requests link a spec-ready OpenSpec change**
(owner-tagged, decision 1; extended by ADR 421).
- Quote: "A pull request is AI-authored when a commit has the author email of
  an agent commit (ADR 317 decision 2) or when its body discloses an AI tool".
- Effect: this change widens the set of agent emails, as ADR 421 says.

**ADR 421: The Codex commit email marks an AI-authored pull request**
(owner-tagged, decision 1).
- Quote: "add `codex@openai.com` and each other agent identity in use to the
  commit signal, as a list in the script".
- Effect: this change implements the decision.

**ADR 317: Gate rows key on the unit ID, and the identity of an agent commit**
(owner-tagged, decision 2).
- Quote: "agent commit identity becomes `Claude <noreply@anthropic.com>`
  (author and DCO sign-off) in all new briefs".
- Effect: no conflict. The identity of a Claude agent commit does not change.
  The list only adds another email that the check counts.

## Open questions

none

Questions considered and answered:

- Does the match ignore case? No. Git prints the email as the commit holds
  it, and the existing match is exact. A new form gets added to the list.
- Does this need a new tool? No. The list is a bash array in the script.
