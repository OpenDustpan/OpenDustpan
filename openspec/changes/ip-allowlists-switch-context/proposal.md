---
version: 12
---

Issue: #4656.

## Why

**Persona: platform engineer.** A request that carries a credential already reads the switch `ipAllowlist.enabled` in the admit step. The IP allowlist gate read the same switch again at each object check of the request. With the lists off (the default), each such check cost one extra database read, and the round-trip budgets of the Pulumi checkpoint save, the event batch and the update cycle carried it.

The user path this change keeps: a request from an address that a list refuses gets 403, and a switch that the server cannot read denies. Nothing visible changes. The server makes fewer database reads.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The server cannot read the switch. | 503 for a database that does not answer, else 403. | Check the database, then repeat the request. |

## What Changes

- The admit step puts the switch value that it read in the context of the request. The gate uses that value for up to 30 seconds and does not read the switch again. The round-trip budgets drop by the extra read.
- A failed read puts no value in the context. A value that is older than 30 seconds, or dated in the future, is not trusted. In both cases the gate reads the switch itself, and an unreadable switch denies.

Out of scope: a cache across requests. Each request reads the switch one time, so a change applies to the next request at once.

## Usability

- The page `docs/guides/ip-allowlists.md` says when a change of the switch applies to a running request.

## What main lacks

- Main reads the switch again in the gate. Proof: `rg -n 'g.enabled\(ctx\)' pkg/ipallow/gate.go` prints the read in `readSwitch`, and the context carries no value.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains are from `docs/adr/INDEX.md`.

**ADR 250: Defense in depth for security code** (not owner-tagged).

- Decisions that apply: the rule to fail closed.
- Quote (`docs/adr/0250-defense-in-depth-for-security-code.md:25`): "Fail closed and record: an unknown value, a parse error, missing configuration or a dependency error means deny. Every denial and every use of a privilege goes to the audit log."
- Changed by and current rule: see `docs/adr/INDEX.md`; this change keeps the fail-closed read and the record of a failed read (`onSwitchError`).
- No conflict: a failed read stores no value, and the gate then reads and denies.

## Open questions

Open questions: none. Considered and answered: (1) How long may a running request keep the value? 30 seconds, from the age check in `pkg/ipallow/switch_ctx.go`. (2) Does a failed read become "off"? No: admit stores a value only after a read without an error, and a test proves it.
