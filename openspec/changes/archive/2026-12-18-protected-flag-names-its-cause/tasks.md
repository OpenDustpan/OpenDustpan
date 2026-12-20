## 1. Failing tests

- [x] 1.1 Conformance: `checkProtectionCauses` in `pkg/access/accesstest/reach.go` checks the cause of each protected group, on one walk and on the batch.
- [x] 1.2 `TestCauseOfFollowsTheActAsPath` checks the act-as path of a cause.
- [x] 1.3 `TestGuideListsEachSensitiveAction` compares the guide with `SensitiveActions()`.
- [x] 1.4 `TestGroupsWithFlagsRefusesAMissingFlag` checks `protectedBy` on the wire.

## 2. Implementation

- [x] 2.1 Record the grant and the act-as path of each action in the reach walk.
- [x] 2.2 `Reach.ProtectedBy` and `GroupReaches`; `Reach.protected` calls `IsSensitive`.
- [x] 2.3 Add `protectedBy` to the group answer of the installation API.
- [x] 2.4 Update the guide `docs/guides/principals-and-groups.md`.
- [x] 2.5 Add the e2e check of `protectedBy` in `e2e/access_test.go`.

## 3. Check

- [x] 3.1 Each new check fails a test when removed.
- [x] 3.2 `make test-changed` passes.
