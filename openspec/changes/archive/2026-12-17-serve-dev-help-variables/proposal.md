---
version: 1
---

## Why

**Persona: reader of the docs and the help text.** `serve --help` shows no secret variable, and `dev --help` shows variable names that dev ignores.

## What Changes

- Print the variables that hold a secret after the flags of `serve --help`.
- Say in `dev --help` which variables dev reads.

Out of scope: any new route, action, error code or change of behavior.

## Usability

- The reader finds the text that matches what the server does, with no other source.

## What main already does

- `serve` and `dev` print the default flag usage with no variable list (`cmd/opendustpan/main.go`, `cmd/opendustpan/dev.go`).

## ADR check

No ADR is touched. The change corrects text so that it matches the code, and it adds no behavior.

## Open questions

none
