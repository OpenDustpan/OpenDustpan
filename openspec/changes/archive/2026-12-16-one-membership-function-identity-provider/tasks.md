## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 In the conformance suite `pkg/principal/principaltest/groupclaims.go` (`RunGroupClaims`), remove the skips of `AProtectedGroupRefusesTheAdd` and `AGroupClosedToTheIdentityProviderRefusesTheAdd`, and add rows for each source: a protected check that fails, unmapped values and repeat adds. Keep `AProtectedGroupThatTrustsTheIdentityProviderAcceptsTheAdd` and the full-sync and suspension cases skipped, with reasons that name the data they lack. Check: `go test -timeout 60m ./internal/store/sqlite/ ./internal/store/postgres/ -run GroupClaims -count=1` fails on main.
- [x] 1.2 Add failing audit rows to `RunGroupClaims` for a refused closed add and a refused protected add (the audit entry names the rule), audit failure and local-source retention. Check: the command of 1.1 fails on main.

## 2. Implementation

- [x] 2.1 Apply the closed rule and the protected rule in `run.add` of `internal/store/groupclaims/groupclaims.go`, the rules of the existing one function `ApplyGroupClaims`. Inject the protected check (over `access.ProtectedGroups`, an error counts as protected) through `NewApplier` and the `GroupClaimApplier` constructors of `internal/store/sqlite/group_claims.go` and `internal/store/postgres/group_claims.go`. Update the doc comment of `pkg/principal/groupclaims.go`. Edit the call of `GroupClaimApplier` in the existing file `pkg/accesstoken/maker_nosweep_test.go` too, because the constructor takes the new protected check (pass a check that answers no group is protected). Do not add a second function. Check: `go test ./pkg/principal/... ./internal/store/groupclaims/... -count=1` passes.
- [x] 2.3 Add a read of the closed switch of a group to `groupclaims.Tx`, with its query in `internal/store/sqlite/group_claims.go` and `internal/store/postgres/group_claims.go`. No new port. Check: `go test -timeout 60m ./internal/store/sqlite/ ./internal/store/postgres/ -run GroupClaims -count=1` passes on SQLite and PostgreSQL.

## 3. Side effects (computed from main)

- [x] 3.1 Run the round-trip budgets of the sign-in flows, because 2.3 adds a read of the closed switch in the write transaction of `ApplyGroupClaims`. If a budget fails, update only that budget in `internal/servertest/roundtrips_test.go`, `internal/servertest/roundtrips_model_test.go` or `internal/servertest/roundtrips_conflict_test.go`. Check: `go test ./internal/servertest/ -run RoundTrips -count=1` passes.
- [x] 3.2 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [x] 4.1 In `docs/guides/principals-and-groups.md`, replace the sentences "SCIM and the group claims of a sign-in do not refuse that add yet. The server does not enforce the rule yet." with the rule as this change applies it: an add from the identity provider to a closed group or to a protected group is refused, the sign-in goes on without that membership, and the audit entry names the group and the rule. Check: `make docs-lint` passes.
- [x] 4.3 Run the full checks. The guide walk is in person-steps (one-membership-function-identity-provider 4.3). Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
