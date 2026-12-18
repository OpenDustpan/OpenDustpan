## 1. Failing tests

- [x] 1.1 Add `TestGuardNamesPrincipalsByID` in `pkg/dustpan/stateguard_groups_internal_test.go`. Check: it fails when `PolicyPrincipal` returns the subject.
- [x] 1.2 Add a limit that names a group by name to `pkg/gate/limitgroups/limitgroups_test.go`, and `TestAccessLimitNamesGroupsByExistingID` in `internal/api/server/gate_objects_test.go`.

## 2. Implementation

- [x] 2.1 Replace `ListActiveGroupNamesOf` with `ListActiveGroupIDsOf` in the port, both adapters and the conformance suites.
- [x] 2.2 Add `Subject.PrincipalID`, `Subject.GroupIDs` and `Subject.PolicyPrincipal`; fill them in `principalSubjects`.
- [x] 2.3 Compare group IDs in `limitgroups`; a rename lifts nothing.
- [x] 2.4 Refuse an unknown group ID at the save of an access limit.
- [x] 2.5 Update the guide of the state write gates.
- [x] 2.6 Refuse an unknown principal ID at the save of an access limit.

## 3. Check

- [x] 3.1 `golangci-lint run ./...`, the tests of the changed packages on both dialects and `make openspec-validate` pass.
