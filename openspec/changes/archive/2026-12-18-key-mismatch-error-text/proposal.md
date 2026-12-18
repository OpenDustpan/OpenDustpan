---
version: 1
---

Issue: #3710.

## Why

**Persona: Operator.** An operator starts a server against a database that a different key-encryption key wrapped. The start error says a rewrap command may help, but no such command exists, and the guide says the error names it.

## What Changes

- The start error names `DUSTPAN_KEY_ENCRYPTION_KEY` and `DUSTPAN_KEY_ENCRYPTION_KEY_FILE` as the fix and says that no command rewraps a database yet.
- `docs/guides/several-instances.md` says the same.
- The test checks that the error names the variable and holds no ADR reference.

## ADR check

No ADR sets the text of this message. The voice rule of `CLAUDE.md` asks for exact text that names the flag and the one fix, and no internal reference. Conflict: none.

## Open questions

none
