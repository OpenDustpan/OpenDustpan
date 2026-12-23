# The gates and the access limits name the work of the server

Issue: #5960. Part of #3005.

## Why

A **site administrator** saves an access limit for machines, for example "no service changes the token policy". They expect that it stops the tokens of their CI. It also stops the sweep of inactive access tokens, because the limits read a housekeeping principal as an access token. Nothing in the save says so.

A **namespace administrator** wants an automatic start of a plan. The gates have no name for its credential, so they refuse it (`credentialKind` in `pkg/dustpan/stateguard.go`).

The user path:

1. **API.** `PUT /api/dustpan/v1/access-limits/{id}` with a text that names `context.principal.credential == "server"`. A text that names a housekeeping principal and not `"server"` gets 422 `gate.invalid`, and the message gives the clause to add.
2. **Docs page.** "Limits and the work of the server" in `docs/guides/state-write-gates.md`.

## What Changes

1. The credential kind `server` for gates, access limits and approval rules.
2. A housekeeping principal acts with this kind. An access limit holds for it only when the text names `"server"`.
3. The save refuses a limit that names a housekeeping principal by ID and not `"server"`.

### Not in this change

- The caller of an automatic start, its hold for an approval and its denied audit entry. #5620 and the pull request after it build them. No automatic start reaches the gates before that.
- A principal of the kind agent.

## What main already does

- The credential `server` of a request principal: (read only) `pkg/identity/namespace_service.go`.
- The authenticators refuse it: (read only) `pkg/principal/namespace_service_guard.go`.
- The run-as principal of a trigger has it: (read only) `pkg/trigger/runas.go`.

## Usability

The message of the refused save gives the clause to add. What still costs time: the author of a limit for all machines must read the guide to learn that the housekeeping is left out.

## ADR check

**ADR 467: The credential kind `server`.** Decided by the lead, delegated by the project owner on 2026-12-22. This change builds decisions 1 and 2. No conflict.

**ADR 223: Access limits.** Current rule: this ADR, with ADR 240, 313, 362 and 467. Decision 4 has the note "owner decision of 2026-10-18" for the list of kinds. ADR 467 adds one kind to the list, as the project owner delegated to the lead. Decision 5 (fail closed): a limit whose text the engine cannot read stays in the evaluation. No conflict.

**ADR 226: Facts.** Decision 4 has the same list. ADR 467 changes it. No conflict.

**ADR 370: Housekeeping principals** (owner). Decision 3: "Their permissions are stored grants". This change gives no grant and takes none away. No conflict.

**ADR 250: Defense in depth** (owner). The design lists each layer. No conflict.

## Open questions

none

Questions considered:

- Does a limit that names a housekeeping principal by ID hold for it? No: rule 1 of the decision asks for the name `server`. The save refuses such a text when it does not hold the value. A text that holds the value and matches no call of the server is not found.
- Does `credential != "server"` name the server? Yes, the text holds the value. The condition is then false for the server.
- Does `like "ser*"` name the server? No. Only the exact value counts, and the guide says "the value".
