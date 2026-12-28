## 1. Restore the audit rule

- [x] 1.1 Test repeated refusals, changes of holder and other waits on both stores.
- [x] 1.2 Test a failed wait write and a missing permission to write the wait.
- [x] 1.3 Record each refusal and preserve the wait display and failure paths.
- [x] 1.4 Update the jobs reference and validate the delta.

## Verification

- `TestReconcileRecordsAFreezeEachPass` covers the gate and store refusals.
  `TestReconcileFailsARepeatedDenial` covers an audit write failure.
- The SQLite and PostgreSQL suites check the holder, job version and
  denial count. `testFreezeWaitConflict` forces a version conflict.
  `testFreezeWaitDenied` removes the grant to write the wait.
- `TestJobDocumentShowsTheHolder` checks the display. Run
  `make docs-lint` and strict OpenSpec validation for the text.

No implementation tasks remain.
