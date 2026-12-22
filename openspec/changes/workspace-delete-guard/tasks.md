Each guard task names its removal test. The removal test sends the hostile input straight to that layer and fails when the guard is removed.

## 0. Confirm

- [ ] 0.1 Read each fact of "What main already does" on the current main. Check: the pull request body lists the differences, or says that there are none.
- [ ] 0.2 Agree the contract with the owner of #1211, task 2.3.2. Check: the pull request body names who confirmed the methods and the table of errors.

## 1. Service and store

- [ ] 1.1 Add the count of managed resources of a state. Check: NEW `TestCountManagedResources`: no state, data sources only, a managed resource with no instance, one instance, an encrypted state, `resources` of another type, and a document that is not JSON.
- [ ] 1.2 Add `CheckedState` and the comparison in `DeleteWorkspace`. Check: a conformance test writes a state version after the count on SQLite and PostgreSQL, and gets `ErrStateChanged`. Removal: it fails without the comparison.
- [ ] 1.3 Replace `Delete` with `SafeDelete` and `ForceDelete`. Check: NEW `TestSafeDeleteRefusesResources` and NEW `TestForceDeleteNeedsTheOverride`, with the hostile actions of the design. Removal: each fails without its guard.

## 2. TFE-compatible API

- [ ] 2.1 Check `unit:delete-forced` in `deleteWorkspace`. Check: NEW `TestForcedDeleteOfAWorkspaceWithResourcesNeedsTheOverride` for the 403, the text and the denied entry. Removal: it fails without the check. An authorizer that fails gives 500 and no delete.
- [ ] 2.2 Add `can-force-delete` to the workspace document. Do this in the pull request that has the safe-delete routes, or after it. Check: a route test for a caller with and without `unit:manage`, and a test that the document has the permission only when the route table has both routes.

## 3. Definition of done

- [ ] 3.1 Add e2e steps on each supported OpenTofu version: `workspace delete -force` as a maintainer (403, and the text that OpenTofu prints) and as an admin; `workspace delete` with resources, with an encrypted state and with no resources. Check: the steps pass on both stores. The steps with no `-force` need the safe-delete routes.
- [ ] 3.2 Change `docs/guides/deleted-units.md`, `docs/guides/audit-log.md` and the release notes. Check: `make docs-lint` passes, and no page says that the delete of a workspace does not check the action.
- [ ] 3.3 Run the usability check. Check: a Developer who gets the refusal finds the reason and the next command from the message and the guide. The transcript is in the pull request body.
- [ ] 3.4 Get an independent security review of the final head. Check: the pull request body names the reviewed commit and the result.
- [ ] 3.5 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI.
