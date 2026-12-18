---
version: 1
---

Issue: #4263.

## Why

**Persona: runner operator.** `opendustpan runner pools list` printed only the server message for a 403 or 404 answer. The text named no next step.

## What Changes

- `inventoryAnswerText` adds one step to a 401, 403 and 404 answer: set the token, ask a site administrator for a grant, or check the namespace and the name. The step of a 5xx answer does not change. A 400 and other 4xx answers keep the message only.

## ADR check

No ADR sets this text. Conflict: none.

## Open questions

none

Questions considered and answered:

- Which command helps for a 403? No CLI command lists grants, so the text names the person who can give one and then the command to run again.
