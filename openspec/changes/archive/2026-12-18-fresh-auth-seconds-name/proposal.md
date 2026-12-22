Issue: #4450.

## Why

Persona: site administrator who sets the fresh-authentication window.

ADR 227 decision 2 (owner) names the one window of the installation
`freshAuthSeconds`, and `GLOSSARY.md` ("Fresh authentication") uses the same
name. The session policy API calls the same window `tokenFreshnessSeconds` and
`tokenFreshnessDefault`. An administrator who reads the ADR, the glossary or
the approval rules (`freshAuthSeconds` there too) finds no such field on
`/api/server/session-policy`.

The owner decided on 2026-12-17 (comment on the issue): rename the code and
the API fields to `freshAuthSeconds`, as ADR 227 and the glossary say. Until 1.0
the API may change (ADR 73).

The path after this change:

1. `GET /api/server/session-policy` answers `freshAuthSeconds` and
   `freshAuthDefault`.
2. `PATCH /api/server/session-policy` with `{"freshAuthSeconds":300}` sets the
   window. The audit entry has the change key `freshAuthSeconds`.
3. Errors: the old field `tokenFreshnessSeconds` is an unknown field and
   answers 400 with the body error that lists the accepted fields. The help is
   the docs page `docs/guides/console-sign-in.md`.

## Evidence

- `internal/api/server/sessionpolicy.go:43-44` on main:
  `TokenFreshnessSeconds int64 json:"tokenFreshnessSeconds"` and
  `TokenFreshnessDefault bool json:"tokenFreshnessDefault"`.
- `rg -n tokenFreshness internal/api/apidesc/openapi.json` prints nothing: the
  API description does not describe the route, so no generated file changes.
- `git tag` prints nothing: no tag shipped the old name, so no alias stays
  (ADR 72).
- ADR 227, Consequences: "`tokenFreshnessSeconds` of the session settings
  becomes `freshAuthSeconds`".

## Fix boundary

- Rename the wire fields `tokenFreshnessSeconds` to `freshAuthSeconds` and
  `tokenFreshnessDefault` to `freshAuthDefault`, and the audit change key.
- Rename the Go names in `pkg/session` (`Policy.FreshAuth`,
  `Policy.FreshAuthDefault`, `PolicyChange.FreshAuth`, `DefaultFreshAuth`,
  `MinFreshAuth`, `MaxFreshAuth`, `ValidFreshAuth`) and their callers, and the
  handler check `checkFreshAuth`. Comments and docs say "fresh-authentication
  window".
- The stored column `token_freshness_ms` keeps its name: it is not on the API,
  and the sqlc names that come from it (`TokenFreshnessMs`) stay.
- The console reads this route. Its change is in the console repository.

## ADR check

- ADR 227 decision 2 (owner): "The installation has one setting,
  `freshAuthSeconds`, with the default 900 (15 minutes)." The change follows
  it. Changed by (INDEX.md "Current rule": this ADR, with ADR 301, 320, 339,
  354, 373, 385, 390): ADR 385 changes decision 3 and extends decision 2 (the
  setting `freshAuthEnabled`); none of them renames the window.
- ADR 72: no compatibility code for a shape that no tag shipped.
- ADR 73: before 1.0 the tool-neutral APIs can break.

## Open questions

none

Considered and answered: which name wins (the owner decided
`freshAuthSeconds`); an alias for the old name (no tag shipped it, ADR 72); a
rename of the stored column (not on the API, no user gain).
