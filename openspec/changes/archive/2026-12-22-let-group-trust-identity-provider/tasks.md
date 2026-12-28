## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 Write failing tests named for each scenario: trust set, clear, closed group, race, write group, full sync on and off, final removals, refusals. In the conformance suite `RunGroupClaims` (`pkg/principal/principaltest/groupclaims.go`), remove the skips of `AProtectedGroupThatTrustsTheIdentityProviderAcceptsTheAdd`, `FullSyncAcceptsTheAddToAProtectedGroup` and `ARemovalFromAProtectedGroupWithFullSyncIsFinal`, and add rows for each source: closed plus trusted and closed plus full sync refuse the add. Add a race test of an add from the identity provider while trust changes. Put the tests in `pkg/access/access_test.go` (near `TestGroupGrants` at line 394) and in NEW `pkg/principal/grouptrust_test.go`, NEW `internal/api/server/grouptrust_test.go` and NEW `internal/api/server/settings_full_sync_test.go`. The key is in the list of `internal/cli/settings_api_guard_test.go`. Check: `go test ./pkg/principal/... ./internal/api/server/... ./internal/cli/... -count=1` fails on main.
- [x] 1.2 (Moved from one-membership-function-identity-provider, task 1.4.) Write a race test of an add from the identity provider while a person closes the group, and one while a person clears the trust: the add never follows the change. The cases are in the conformance suite `RunGroupClaims`, so that they run on each store. Check: `go test ./internal/store/... -run TestGroupClaimsConformance -count=1`.
- [x] 1.3 Main already wires the applier and holds `TestSignInAppliesGroupClaims` (`pkg/dustpan/area_signin_groups_test.go`).

## 2. Side effects (computed from main)

- [x] 2.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request
- [x] 2.2 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`); `internal/db` (`make generate`, sqlc). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 3. Definition of done

- [x] 3.1 Add the new route PUT and DELETE /api/server/groups/{id}/trust. Declare it in the route table `internal/api/server/routes.go`, add its apidesc label in `internal/api/server/operations.go` (joinLabels, the one join point of the labels), and write its handler in the NEW file `internal/api/server/grouptrust.go`. Write the group trust type and its constructor in the NEW file `pkg/principal/grouptrust.go`. Write the docs page in the NEW file `docs/guides/group-trust-identity-provider.md`. Its action is server:manage-sign-in on the installation, the object is the group. The audit entry holds the group ID, the setter, the time and the old and new value. Edit the baselines and the backup table list. Add the docs page. Check: `curl -X PUT $SERVER/api/server/groups/$ID/trust` with the access token of a site administrator principal returns 204 in the e2e step; `sqlc diff` is clean. `make docs-lint` passes on each edited guide.
- [x] 3.2 Add the e2e step for trust to `e2e/ldap_group_claims_test.go`: set the trust with the access token of a site administrator, sign in again, read the membership, clear the trust. Check: `make e2e E2E_FOCUS=TestLDAPGroupClaims`.
- [x] 3.3 Main already wires the group-claim applier into the sign-in service, with the protected check over `access.ProtectedGroups` and the cover check.
- [x] 3.4 Add the full sync setting with its REST route, its e2e step and its docs page, and make each removal final while it is on. Check: `make e2e` and `make check` with zero findings.
