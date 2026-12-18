## 1. Blob sweep

- [x] 1.1 The blob sweep returns the write error of its denial entry with the refusal. Check: `go test -run TestBlobSweepDenialReturnsTheWriteError ./pkg/workspace/` passes and fails when the write error is only logged.
- [x] 1.2 The delete of expired content asks for `server:sweep-blobs` before it deletes a blob. Check: `go test -run TestExpiredContentDeleteNeedsTheSweepGrant ./pkg/workspace/` passes and fails when the check is removed.

## 2. Reconcile of jobs

- [x] 2.1 A fence that cannot be read for a denial entry returns the read error with the refusal. Check: `go test -run 'TestReconcileHoldsNoStartAction' ./pkg/job/` passes and fails when the skip comes back.

## 3. History retention and settings reads

- [x] 3.1 The guide `docs/guides/principals-and-groups.md` says that the server does not run the retention of history yet. Check: `make docs-lint` passes.
- [x] 3.2 A test counts one read of the reach setting for a decision on the installation. Check: `go test -run TestServerDecisionReadsTheReachSettingOnce ./pkg/access/` passes.
