## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Add failing tests for yank: index omits the version and download works, in NEW file internal/registry/service/yank_test.go. Check: TestRegistryYankKeepsDownload fails on main.
- [x] 1.2 Add failing test for revoke: download answers 409 with code registry.version-revoked, in NEW file internal/registry/service/revoke_test.go. Check: TestRegistryRevokeBlocksDownload fails on main.
- [x] 1.3 Add failing tests for release list, release show, and keys list, in NEW file internal/registry/service/lifecycle_read_test.go. Check: TestRegistryReleaseListShow and TestRegistryKeysList fail on main.

- [x] 1.4 Test every transition of ADR 419, including repeats and refusals, for each release kind.
- [x] 1.5 Test that a reverse move and a move out of `revoked` write one refused audit entry and that a repeat writes none, for each release kind. Check: go test ./internal/registry/service -run TestRegistryRefusedMoveAudit -count=1

## 2. Build

- [x] 2.1 Apply deprecate, yank and revoke as state moves with a reason and an audit entry, in NEW file internal/registry/service/lifecycle.go. Check: go test ./internal/registry/service -run TestRegistry -count=1
- [x] 2.2 Wire deprecate, yank and revoke routes with the manage action and refusal codes, declared in NEW file internal/api/registry/registry_lifecycle_routes.go with the adapter in NEW file internal/api/registry/registry_lifecycle_handler.go. The task adds the NEW top-level test `TestRegistryYankRevoke` in a `_test.go` file of `internal/api/registry`, so that the Check runs it. Check: go test ./internal/api/... -run TestRegistryYankRevoke -count=1
- [x] 2.3 Wire list and show routes with the read action and the include flag, declared in NEW file internal/api/registry/registry_read_routes.go with the adapter in NEW file internal/api/registry/registry_read_handler.go. The task adds the NEW top-level test `TestRegistryList` in a `_test.go` file of `internal/api/registry`, so that the Check runs it. Check: go test ./internal/api/... -run TestRegistryList -count=1
- [x] 2.4 Add CLI read commands and deprecate, yank and revoke wrappers in NEW file cmd/opendustpan/registry.go. Check: `opendustpan registry release list --help` prints the include flag.
- [ ] 2.5 Add e2e steps with real tofu and the Pulumi CLI against GET /api/dustpan/v1/namespaces/{}/registry/providers/{}/versions/{} over TLS, with a personal token that holds the manage grant, in NEW file e2e/registry_lifecycle_test.go. Check: make e2e passes for a yanked pin and a revoked pin.
- [x] 2.6 Add the registry life cycle docs page in NEW file docs/registry-lifecycle.md. Check: The page lists deprecate, yank, revoke, list, show, and keys list commands and make docs-lint passes.

- [x] 2.7 Register registry:manage and require registry:read for key listing. Keep key writes under registry:manage-keys. Check: TestRegistryManageGrant and TestKeyRoutes pass.

## 3. Side effects

- [x] 3.1 Record ADR 419 and update the index and decision list.

## 4. Definition of done

- [ ] 4.1 Run full check and the usability walk from the docs page alone. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).
