---
version: 1
---

## Why

**Persona: reader of the docs and the help text.** The provider examples of the sign-in guide send a bearer token, and the server answers 403 for it.

## What Changes

- Send the session cookie, the CSRF header and the content type in the two provider examples of `docs/guides/console-sign-in.md`.

Out of scope: any new route, action, error code or change of behavior.

## Usability

- The reader finds the text that matches what the server does, with no other source.

## What main already does

- `POST /api/server/sign-in-providers` needs a console session with a recent sign-in (`docs/guides/console-sign-in.md`).

## ADR check

No ADR is touched. The change corrects text so that it matches the code, and it adds no behavior.

## Open questions

none
