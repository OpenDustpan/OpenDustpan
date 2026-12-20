## 1. Failing tests

- [x] 1.1 Conformance: remove the skips of the suspension cases in `pkg/principal/principaltest/groupclaims.go`, and add `ARemovalFromAGroupWhoseCheckFailsSuspendsTheMembership`.
- [x] 1.2 Applier: `TestApplierSuspendsARemovalFromAProtectedGroup` (hostile table: protected, failed check, failed check with an answer, no answer, no check), `TestApplierLeavesASuspendedMembership`, `TestApplierKeepsAMembershipThatTheStoreWillNotSuspend`.

## 2. Implementation

- [x] 2.1 `SuspendGroupMember` and `UnsuspendGroupMember` in the queries of each dialect, generated with `make generate`.
- [x] 2.2 `SuspendMember` in `groupclaims.Tx` and in both stores, with the guard of the last site administrator.
- [x] 2.3 The applier suspends a removal from a protected group, fails closed, and leaves a suspended membership.
- [x] 2.4 The guide `docs/guides/principals-and-groups.md` and the catalog `docs/reference/code-rules.md`.

## 3. Check

- [x] 3.1 Each new check fails a test when removed.
- [x] 3.2 `make test-changed` passes.
