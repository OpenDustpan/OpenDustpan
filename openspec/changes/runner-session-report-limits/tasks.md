## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add the failing rows to the existing hostile table in internal/api/runnerapi/session_hostile_test.go: a chunk of 65536 bytes is stored, a chunk of 65537 bytes gets 400 `invalid` with the reason `chunk-too-large` and one audit entry, and a body of 8 MiB is read to at most 65537 bytes. Check: `go test ./internal/api/runnerapi/ -run TestSessionHostile -count=1` fails on main, because `readLogChunk` at internal/api/runnerapi/session.go:668 compares the chunk with the 1 MiB job model bound, so main stores a chunk of 65537 bytes.
- [ ] 1.2 Add the NEW test `TestStepEndRefusalsAreAudited` in the existing file internal/api/runnerapi/session_test.go: a second exit report with another code gives 409 `conflict`, the stored code stays, and one entry with the action `runner.step.end-refused` exists; a report under a lost claim gives 409 `claim-lost` and one entry. Check: `go test ./internal/api/runnerapi/ -run TestStepEndRefusalsAreAudited -count=1` fails on main, because `stepEnd` at internal/api/runnerapi/session.go:505 writes no entry for a refused report.

## 2. Build

- [ ] 2.1 Add the constant `MaxSessionLogChunk` (64 KiB) to pkg/runner/protocol/protocol.go. In `readLogChunk` in internal/api/runnerapi/session.go, read and compare against it, and change the tests in internal/api/runnerapi/session_test.go that use the job model bound for the adapter bound. Leave pkg/job/artifact.go as it is. Check: `go test ./internal/api/runnerapi/ -run 'TestSessionHostile|TestPutLog' -count=1` passes.
- [ ] 2.2 Add the helper `recordEndRefusal` and the constant for the action `runner.step.end-refused` in internal/api/runnerapi/session.go, and call it for each refused exit report in `stepEnd`. Add no error code in internal/errcode. Check: `go test ./internal/api/runnerapi/ -run TestStepEndRefusalsAreAudited -count=1` passes.
- [ ] 2.3 Update docs/reference/runner-api.md: the chunk bound in the route table and in the table of refusals. Check: `make docs-lint` passes.
- [ ] 2.4 Refine the chunk sentence in docs/adr/0131-the-runner-protocol.md with a Changelog entry and a Changed-by item, then run `make adr-index`. Check: `make docs-lint` passes.

## 3. Definition of done

- [ ] 3.1 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
