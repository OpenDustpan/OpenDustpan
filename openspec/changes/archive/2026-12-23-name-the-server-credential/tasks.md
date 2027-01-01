## 1. Implementation

- [x] 1.1 Add `CredentialServer` to `pkg/gate/facts.go` and `pkg/gate/changeplanned.go`, and `LimitNamesServer` to `pkg/gate/engine.go` and `pkg/gate/cedargo/principals.go`. Check: the case `limit-names-server` of `pkg/gate/gatetest` passes.
- [x] 1.2 SECURITY. Leave out the limits that do not name the server for a housekeeping principal, in `pkg/gate/access.go`. Removal tests: `TestLimitsOnTheWorkOfTheServer` and `TestUnreadableLimitHoldsForTheHousekeeping`. Denial entry: `TestLimitReachesTheHousekeepingOnlyByName` in `pkg/dustpan` runs the token sweep under a limit.
- [x] 1.3 SECURITY. Read the credential and the housekeeping record in `pkg/dustpan/stateguard.go`. Removal test: `TestSubjectOfTheServerCredential`.
- [x] 1.4 Give the housekeeping principals the credential in `pkg/principal/housekeeping.go`. Check: `TestLimitReachesTheHousekeepingOnlyByName` passes.
- [x] 1.5 SECURITY. Refuse at save a limit that names a housekeeping principal and not the server, in `pkg/gate/lockout.go`. Removal test: `TestLimitThatNamesHousekeepingNamesTheServer`.

## 2. Documents

- [x] 2.1 Write ADR 467, the guide `docs/guides/state-write-gates.md`, `docs/reference/code-rules.md`, `docs/explanation/housekeeping-principals.md` and the term "Principal kind" in `GLOSSARY.md`. Check: `make docs-lint` passes.
- [x] 2.2 Write the SDK surface with `go run ./cmd/sdksurface -write`. Check: `make sdk-surface` passes.
