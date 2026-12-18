---
version: 1
---

## Why

**Persona: reader of the docs and the help text.** The ADRs 26, 37, 43 and 60 state the write-once blob key rule that ADR 281 replaced, and they had no link to it.

## What Changes

- Add the "Changed by" item for ADR 281 to ADRs 26, 37, 43 and 60.
- Regenerate `docs/adr/INDEX.md` with `make adr-index`.

Out of scope: any new route, action, error code or change of behavior.

## Usability

- The reader finds the text that matches what the server does, with no other source.

## What main already does

- ADR 281 has no "Changes:" list because it is older than ADR 296; the earlier ADRs hold the reverse items (`docs/adr/0281-any-s3-compatible-store-the-database-decides-which-write-wins.md`).

## ADR check

No ADR is touched. The change corrects text so that it matches the code, and it adds no behavior.

## Open questions

none
