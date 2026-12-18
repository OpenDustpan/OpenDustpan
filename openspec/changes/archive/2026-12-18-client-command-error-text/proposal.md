---
version: 1
---

Issue: #3708.

## Why

**Persona: platform engineer.** Two client command errors left out the fix. `placement add --tool tofu` printed `placement add needs invalid placement tool`, with broken grammar and no valid values. `store check --target backup` on a server with no backup target printed the 409 text and no flag.

## What Changes

- `placement add` names the flag that is not valid (`--tool`, `--project`, `--stack` or `--collection`) and, for the tool, the valid values `pulumi` and `opentofu`.
- `store check --target backup` names `--backup-target` when the server answers 409.

Main already has the other cases of the issue (unknown command, missing name, health on TLS, key file that exists, token fix command).

## ADR check

No ADR sets this text. Conflict: none.

## Open questions

none
