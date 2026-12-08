## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [ ] 1.1 Write failing tests for create, group, membership, mapping and source scim in NEW file pkg/scim/create_test.go. Check: `go test ./pkg/scim/... -run TestScimCreateUserGroupMembership`
- [ ] 1.2 Write failing tests for update, active, duplicate and concurrent create in NEW file pkg/scim/update_test.go. Check: `go test ./pkg/scim/... -run TestScimUpdateActiveDuplicate`
- [ ] 1.3 Write failing tests for auth scope, invalid body, hostile filter and path values, and rate limit in NEW file pkg/scim/auth_test.go. Check: `go test ./pkg/scim/... -run TestScimAuthScopeAndInvalidBody`
- [ ] 1.4 Write failing tests for delete, revocation, break-glass 409 and atomic audit in NEW file pkg/scim/delete_test.go. Check: `go test ./pkg/scim/... -run TestScimDeleteDisablesKeeps`
- [ ] 1.5 (Moved from one-membership-function-identity-provider, task 1.3, the SCIM token part.) Write failing route tests for the SCIM credential routes (create, rotate, revoke) in NEW file pkg/scim/credential_test.go: each route needs server:manage-sign-in and a fresh step inside the one window, writes an audit entry and a WARN line, and answers 500 with no change when the audit write fails. Check: `go test ./pkg/scim/... -run TestScimCredentialAction` fails on main.
- [ ] 1.6 (Moved from one-membership-function-identity-provider, task 1.5.) Write failing tests for an atomic SCIM PATCH and a status for each Bulk operation in NEW file pkg/scim/batch_test.go. Both go through the one membership function `ApplyGroupClaims`. Check: `go test ./pkg/scim/... -run TestScimBatchRules` fails on main.

## 2. Build

- [x] 2.1 SCIM timing is decided by ADR 376 decision 1 (owner, 2026-11-14): "SCIM comes in milestone 4". The gate of this task is lifted. Check: docs/adr/0376-scim-in-milestone-4-and-rustfs-in-ci.md is on main.
- [ ] 2.2 Build the port in NEW file pkg/scim/port.go, the service in NEW file pkg/scim/service.go and the adapter in NEW file internal/scimsvc/adapter.go. Check: `go test ./pkg/scim/... ./internal/scimsvc/...`
- [ ] 2.3 Wire the NEW routes with their authorization actions. Declare them in NEW file internal/api/scim_routes.go and add the adapter in NEW file internal/api/scim_handlers.go. The task adds the NEW top-level test `TestScimRoutes` in a `_test.go` file of `internal/api`, so that the Check runs it. Check: `go test ./internal/api/... -run TestScimRoutes`
- [ ] 2.4 (Moved from one-membership-function-identity-provider, task 2.2, the SCIM token part.) Wire the audit entry and the WARN alert of each SCIM credential change, and the 168-hour expiry check of a SCIM credential with a stored alert record, in NEW file pkg/scim/alert.go, with an injected logger and clock. Write one alert for each credential and expiry value, also after a restart. Check: `go test ./pkg/scim/... -run Alert` passes.

## 3. Side effects (computed from main)

- [ ] 3.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 4. Definition of done

- [ ] 4.1 Add the e2e step that calls `POST /api/dustpan/v1/scim/v2/Users` and `DELETE /api/dustpan/v1/scim/v2/Users/{id}` (added by this change) with the SCIM credential (added by this change) in NEW file e2e/scim_test.go after tasks 2.2 and 2.3 build them. Then a SCIM client creates a user with the SCIM credential, pulumi up and tofu apply pass, a DELETE follows, and the next CLI command gives 401. (Moved from one-membership-function-identity-provider, task 4.2, the SCIM part.) A SCIM add of the user to a protected group gives the SCIM error that names the group and the rule, and adds no membership. Check: `make e2e`.
- [ ] 4.2 Write the SCIM docs page in NEW file docs/guides/scim.md and run each command on it. Link it from docs/guides/principals-and-groups.md. The page names the refusal of an add to a closed or protected group, the alert of a SCIM credential change and the 168-hour expiry alert. Check: `make docs-lint` and the docs command test
- [ ] 4.3 Do the usability check from the docs page alone. Check: Each error names one command.
- [ ] 4.4 Run the full check. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).
