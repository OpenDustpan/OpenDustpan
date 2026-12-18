---
version: 1
---

## Why

**Persona: reader of the docs and the help text.** A test that finds the repository root with `runtime.Caller` fails with `-trimpath`, and many checkouts then fill the build cache.

## What Changes

- Find the repository root of `cmd/opendustpan/docs_routes_test.go` from the working directory.

Out of scope: any new route, action, error code or change of behavior.

## Usability

- The reader finds the text that matches what the server does, with no other source.

## What main already does

- `internal/cli/reference_test.go` builds the root from the package directory (`repoRoot`).

## ADR check

No ADR is touched. The change corrects text so that it matches the code, and it adds no behavior.

## Open questions

none
