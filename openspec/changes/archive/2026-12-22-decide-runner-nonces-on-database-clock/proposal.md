---
version: 3
---

Issue: #5648.

## Why

**Persona: runner operator.** A Runner operator runs a pool against a server with
two or more instances. The Runner operator needs each signed request of a runner
to work one time only, also when the clock of one instance is wrong.

Problem: an instance whose clock is ahead deletes the nonce of a proof that
another instance still accepts. The proof then works a second time. A second
handoff request makes the first handoff token void, and no audit entry says so.

The user path:

1. **API.** The runner rotates its key, polls, asks for a handoff token and the
   launcher exchanges it.
2. **Audit log.** The operator reads the denied proofs and the replaced tokens at
   `GET /api/audit/entries`.
3. **Docs page.** The reference of the runner API says what each entry means.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The clocks of an instance and a runner are more than 2 minutes behind the database. | 401 `bad-proof`: the proof is too old on the clock of the database, synchronize the clocks of the server instances. | `timedatectl set-ntp true` on the host of the instance |
| Another token replaced the handoff token. | 404 `not-found`. The entry `handoff-replaced` names the runner and the claim. | `curl /api/audit/entries` |

Evidence: `internal/store/postgres/runner.go` and `internal/store/sqlite/runner.go`
delete expired nonces with a time that the instance passes.

## What Changes

- The clock of the database decides when a nonce ends. The store refuses a proof
  after that time.
- A repeated or stale proof of a verified runner writes one denied entry.
- A handoff token that replaces an earlier one writes the entry
  `handoff-replaced` with the state of the earlier token.
- A claim can get 2 handoff tokens of one kind in one second from one instance.
  The next request gets 429.

Out of scope: the expiry of handoff tokens and join tokens, and the proof window,
which stay on the clock of the instance.

## Usability

A stale proof and a repeated proof share the code `bad-proof`. The message and
the reason of the entry tell them apart.

## ADR check

**ADR 450** holds the decision. It extends ADR 131 decision 13 and ADR 133
decision 9, and changes ADR 133 decision 5.

- ADR 131 decision 13 has no "(owner)" tag. Quote: "On these paths, the server
  keeps the nonce of each proof for 2 minutes after the time of the proof".
  Line 29 of the ADR says: "The project owner approved every decision of this
  ADR." That line is no owner tag by the rule of (read only)
  `openspec/project.md`. The change keeps each value of the decision and makes
  it stricter. Conflict: none.
- ADR 133 decision 5 has no "(owner)" tag. Quote: "the clocks of two instances
  differ by at most 60 seconds".
- ADR 133 decision 9 has the tag "(owner, for the deliveries)". Quote: "A second
  token for a claim with no session replaces the first: the first then opens
  nothing." The change keeps this rule and adds a record. Conflict: none.

## Open questions

none

Considered and answered: whether the launcher can learn that another token
replaced its token. The server deletes the replaced token, so it cannot know. ADR 450 records
this.
