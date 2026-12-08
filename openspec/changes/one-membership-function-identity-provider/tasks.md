## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 In the conformance suite `pkg/principal/principaltest/groupclaims.go` (`RunGroupClaims`), remove the skips of `AProtectedGroupRefusesTheAdd` and `AGroupClosedToTheIdentityProviderRefusesTheAdd`, and add rows for each source: a protected check that fails, unmapped values and repeat adds. Keep `AProtectedGroupThatTrustsTheIdentityProviderAcceptsTheAdd` and the full-sync and suspension cases skipped, with reasons that name the data they lack. Check: `go test -timeout 60m ./internal/store/sqlite/ ./internal/store/postgres/ -run GroupClaims -count=1` fails on main.
- [ ] 1.2 Add failing audit rows to `RunGroupClaims` for a refused closed add and a refused protected add (the audit entry names the rule), audit failure and local-source retention. Check: the command of 1.1 fails on main.
- [ ] 1.3 Add failing route tests in NEW file internal/api/server/idpconfig_test.go for server:manage-sign-in and the fresh step. Check: `go test ./internal/api/... -run TestIdpConfigAction -count=1` (NEW test) fails on main.
- [ ] 1.4 Add a failing race test in NEW file pkg/principal/idprace_test.go for a concurrent group close. The race with a trust change goes to let-group-trust-identity-provider. Check: `go test ./pkg/principal -run TestIdentityProviderRace -count=1` (NEW test) fails on main.
- [ ] 1.5 Add failing tests in NEW file pkg/principal/scimbatch_test.go for an atomic SCIM PATCH and a per-operation Bulk status. Check: `go test ./pkg/principal -run TestScimBatchRules -count=1` (NEW test) fails on main.

## 2. Implementation

- [ ] 2.1 Apply the closed rule and the protected rule in `run.add` of `internal/store/groupclaims/groupclaims.go`, the rules of the existing one function `ApplyGroupClaims`. Inject the protected check (over `access.ProtectedGroups`, an error counts as protected) through `NewApplier` and the `GroupClaimApplier` constructors of `internal/store/sqlite/group_claims.go` and `internal/store/postgres/group_claims.go`. Update the doc comment of `pkg/principal/groupclaims.go`. Edit the call of `GroupClaimApplier` in the existing file `pkg/accesstoken/maker_nosweep_test.go` too, because the constructor takes the new protected check (pass a check that answers no group is protected). Do not add a second function. Atomic PATCH and per-operation Bulk status go through this function. Check: `go test ./pkg/principal/... ./internal/store/groupclaims/... -count=1` passes.
- [ ] 2.2 Wire, in NEW file pkg/principal/idpalert.go, the audit plus WARN alerts and the 168-hour token expiry check with injected logger and clock. Check: `go test ./internal/... -run Alert -count=1` passes.
- [ ] 2.3 Add a read of the closed switch of a group to `groupclaims.Tx`, with its query in `internal/store/sqlite/group_claims.go` and `internal/store/postgres/group_claims.go`. No new port. Check: `go test -timeout 60m ./internal/store/sqlite/ ./internal/store/postgres/ -run GroupClaims -count=1` passes on SQLite and PostgreSQL.
- [ ] 2.4 Add the new actions to the sensitive action list in NEW file pkg/principal/idpactions.go. Check: `rg -n server:manage-sign-in` lists them.

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request
- [x] 3.2 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Add the new file docs/guides/idp-membership-and-alerts.md and update the protected-groups guide sentence. Check: Each command on the page runs as written. Confirmed by: CI (an e2e step in the NEW file e2e/one_membership_function_identity_provider_docs_test.go runs each command of the docs page against the e2e test server). `make docs-lint` passes on each edited guide.
- [ ] 4.2 Full e2e of a refused SCIM add and a refused claim. Check: BLOCKED by the SCIM adapter and the sign-in claim adapters, which are not on main.
- [ ] 4.3 Run the full checks and the usability check from the docs page alone. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
