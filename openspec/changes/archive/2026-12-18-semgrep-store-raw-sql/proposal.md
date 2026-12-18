---
version: 1
---

Issue: #4853.

## Why

**Persona: store maintainer.** The forbidigo rule of `.golangci.yml` refuses a raw `Exec`, `Query` or `QueryRow` on a named handle type. It reads no call on a receiver that has no type name: an anonymous interface, an anonymous struct that embeds a handle, or a type parameter. Such a call goes around the `statement` type of the store packages and gives no finding.

## What Changes

- Add the semgrep rule `store-no-raw-sql-call` in `.semgrep/`. It finds a call to `Exec`, `Query`, `QueryRow` or their `Context` forms with at least one argument, on any receiver, in `internal/store/`. It skips `statement.go`, `unavailable.go`, `internal/db` and test files.
- Add the rule `store-no-anonymous-sql-type`. It finds an interface with an SQL method and a struct that embeds a database handle. A named interface is the allowed form.
- Add test cases for both rules in `.semgrep/store-no-raw-sql-call.go`: each bad form must match, and the statement path, a named interface, `url.URL.Query()` and a batch result must not.
- Run the test cases in `make semgrep`.
- Update `internal/store/AGENTS.md`.

`make semgrep` finds nothing on `main` with the new rules. The change adds no dependency and does not change `.golangci.yml`.

Out of scope: the structural fix that keeps the raw handle in a sub-package. A tech-debt issue holds it.

## Usability

A developer who writes one of the forms sees the rule message and the one correct path: a statement.

## ADR check

The owner decided option (a), a semgrep rule, on the issue on 2026-12-18. The change adds no tool: `make semgrep` already runs the rules in `.semgrep/`. The structural fix that ADR 364 prefers goes to a separate issue.

## Open questions

none
