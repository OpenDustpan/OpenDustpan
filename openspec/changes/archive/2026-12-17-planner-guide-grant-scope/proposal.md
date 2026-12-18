---
version: 1
---

## Why

**Persona: reader of the docs and the help text.** The planner guide says that a planner grant below the installation answers 400, and the server answers 201.

## What Changes

- Say in `docs/guides/planner-role.md` that a planner grant on a namespace, a collection or a unit is accepted.

Out of scope: any new route, action, error code or change of behavior.

## Usability

- The reader finds the text that matches what the server does, with no other source.

## What main already does

- `checkRoleOn` in `pkg/access/service.go` refuses only actions outside the data family, and `job:read-logs` is in it.

## ADR check

No ADR is touched. The change corrects text so that it matches the code, and it adds no behavior.

## Open questions

none
