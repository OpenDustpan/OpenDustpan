---
version: 1
---

## Why

**Persona: reader of the docs and the help text.** The docs say that admin holds every action and that site-administrator holds every action but its own access, and neither is true.

## What Changes

- Say in `docs/reference/unit-settings-api.md` and `docs/guides/roles-and-grants.md` which actions `admin` and `site-administrator` hold.

Out of scope: any new route, action, error code or change of behavior.

## Usability

- The reader finds the text that matches what the server does, with no other source.

## What main already does

- `families` in `pkg/access/access.go` lists the actions of each family; an action that no family lists is held by no built-in role.

## ADR check

No ADR is touched. The change corrects text so that it matches the code, and it adds no behavior.

## Open questions

none
