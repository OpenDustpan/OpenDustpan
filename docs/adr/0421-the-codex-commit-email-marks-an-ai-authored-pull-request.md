# 421. The Codex commit email marks an AI-authored pull request

Status: accepted · 2026-12-16. Records a decision of the project owner of 16 December 2026, in the owner's words

Changes:

- Extends ADR 375 decision 1: the author email `codex@openai.com` also marks
  a pull request as AI-authored.

## Context

ADR 375 decision 1 says that a pull request is AI-authored when a commit has
the author email of an agent commit (ADR 317 decision 2) or when its body
discloses an AI tool. ADR 317 decision 2 names one identity:
`Claude <noreply@anthropic.com>`. The check `scripts/check-ai-pr-spec.sh`
looks for that email only.

Agent sessions of the Codex tool also open pull requests. Their commits have
the author `Codex <codex@openai.com>`. On 16 December 2026, the remote
branches hold 138 commits by `codex@openai.com` and 1610 commits by
`noreply@anthropic.com` that are not on `main`, and no other agent identity.
A Codex pull request with no `Tool:` line and no change link passes the
check as a person's pull request.

The project owner reviewed the check on 16 December 2026 and recommended: "add
`codex@openai.com` and each other agent identity in use to the commit signal,
as a list in the script, through an update of the change". The owner then
said: "Open that PR".

## Decision

1. **The commit signal is a list of agent emails (owner, 2026-12-16).** A
   pull request is AI-authored when a commit has an author email from the
   list in `scripts/check-ai-pr-spec.sh`. The list holds
   `noreply@anthropic.com` and `codex@openai.com`, the agent identities in
   use on 16 December 2026.

## Consequences

- The OpenSpec change `ai-signal-codex-identity` adds `codex@openai.com` to
  the list and a test for it.
- A new agent identity gets added to the list in the script, with a test.
- ADR 317 decision 2 is not changed: the identity of a Claude agent commit
  stays `Claude <noreply@anthropic.com>`.
