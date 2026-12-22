## 1. Gate

- [x] 1.1 Accept the operation `unlocked-write` in `StateChange.validate`, with an empty current version for the first state. Check: `TestStateWriteFactsOfAnUnlockedWrite` and the new rows of `TestStateWriteFactsChecksTheChangeAgain` pass, and fail when the operation or the current version rule is removed.

## 2. Workspace

- [x] 2.1 Add `ReadWriteChange` with the size, depth and instance bounds. Check: `TestReadWriteChange` and `TestReadWriteChangeFailsClosed` pass, and fail when the size check or the depth bound is removed.
- [x] 2.2 Add `StreamInput.ExpectCurrent` and check it in the finalize transaction. Check: `TestWriteStateExpectingTheCurrentVersion` passes, and fails when the finalize ignores it. The store conformance case of `FinalizeStateVersionExpecting` covers the empty version.

## 3. HTTP backend

- [x] 3.1 Read the body of a write with no lock, give the gates the change, write the body with the expected version. Check: `TestUnlockedWriteGivesTheStateChange`, `TestUnlockedWriteFailsClosed`, `TestUnlockedWriteOfAnEncryptedState`, `TestLockedWriteStreamsWithNoStateRead` and `TestUnlockedWriteWithTheGatesOffReadsNoState` pass, and fail when the change, the expected version, the size check or the gate mode check is removed.

## 4. Settings, docs and e2e

- [x] 4.1 Declare the read-only settings of the bounds. Check: `TestStateFactsBoundSettings` passes.
- [x] 4.2 Update `docs/guides/state-write-gates.md` and `docs/reference/settings-api.md`. Check: `make docs-lint` passes.
- [x] 4.3 E2e step `denyUnlockedRemoval` with the real OpenTofu CLI. Check: `go test -tags e2e -run TestTofuHTTPBackend ./e2e/` passes on SQLite and PostgreSQL.

## 5. Definition of done

- [x] 5.1 Run `make test-changed`. Check: exit 0.
- [ ] 5.2 Run `make check` with zero findings. Left open: CI runs it on the pull request.
