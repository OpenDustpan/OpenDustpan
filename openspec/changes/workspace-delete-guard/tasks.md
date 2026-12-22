Each guard task names its removal test. The removal test sends the hostile input straight to that layer and fails when the guard is removed.

## 0. Confirm

- [ ] 0.1 Read each fact of "What main already does" on the current main. Check: the pull request body lists the differences, or says that there are none.
- [x] 0.2 Agree the contract with the owner of #1211, task 2.3.2, and move the sub-item for the count out of that task. The project lead confirmed the contract and the split on 2026-12-22, and this change moved the sub-item.

## 1. Service and store

- [ ] 1.1 Add the count and `CheckState`. Check: NEW `TestCountManagedResources`: no state version, data sources only, a managed resource with no instance, one instance, one deposed instance, an encrypted state, a missing and a wrong `resources` and `instances`, an unknown mode and version, and text that is not JSON.
- [ ] 1.2 Give `DeleteWorkspace` the checked state and the mode. Check: conformance tests on SQLite and PostgreSQL write a state version, and add a follower, after the count. They get `ErrStateChanged` and `dependency.ErrHasDependents`. A zero `CheckedState` gets `ErrInvalid`. A count of "some" or "not readable" gets `ErrHasResources` or `ErrStateNotReadable` for a safe delete, and `ErrDeleteOverride` for a forced one with another action. NEW `TestNewCheckedState` covers an empty ID and an unknown count. Removal: each fails without its guard.
- [ ] 1.3 Replace `Delete` with `SafeDelete` and `ForceDelete`, and change each caller: the TFE handler, the suites in `internal/store/storetest` and the tests of `pkg/dustpan`. Check: NEW `TestSafeDeleteRefusesResources` and NEW `TestForceDeleteNeedsTheOverride`, with the hostile actions of the design, and a forged count of "none" for a workspace with resources. A state version with resources that lands between the two counts gets `ErrStateChanged`. Removal: each fails without its guard. `make test-changed` passes.

## 2. TFE-compatible API

- [ ] 2.1 Check `unit:delete-forced` in `deleteWorkspace`. Check: NEW `TestForcedDeleteOfAWorkspaceWithResourcesNeedsTheOverride` for the 403, the text and the denied entry. Removal: it fails without the check. An authorizer that fails gives 500 and no delete. A state that changes after the authorization gives 409.
- [ ] 2.2 Add `can-force-delete` to the workspace document. Do this in the pull request that has the safe-delete routes, or after it. Check: a route test for a caller with and without `unit:manage`, and a test that the document has the permission only when the route table has both routes.

## 3. Definition of done

- [ ] 3.1 Add e2e steps on each supported OpenTofu version: `workspace delete -force` with resources as a maintainer (403, and the text that OpenTofu prints) and as an admin; `workspace delete` with no `-force` for an empty workspace and for an encrypted empty state, with the `cloud` block and with `backend "remote"`. Call the safe-delete route directly for a workspace with resources, because OpenTofu stops before the call. Check: the steps pass on both stores. The steps with the `cloud` block and the direct call need the safe-delete routes of #1211.
- [ ] 3.2 Change `docs/guides/deleted-units.md`, `docs/guides/migrate-out.md`, `docs/guides/audit-log.md`, the Purpose of `openspec/specs/unit-delete-guard/spec.md` and the release notes. Check: `make docs-lint` passes, and no page says that the delete of a workspace does not check the action.
- [ ] 3.3 Run the usability check. Check: a Developer who gets the refusal finds the reason and the next command from the message and the guide. The transcript is in the pull request body.
- [ ] 3.4 Get an independent security review of the final head. Check: the pull request body names the reviewed commit and the result.
- [ ] 3.5 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI.
