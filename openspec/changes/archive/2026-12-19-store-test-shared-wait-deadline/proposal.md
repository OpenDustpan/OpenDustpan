---
version: 1
---

Issue: #2015.

## Why

**Persona: maintainer who runs the store packages on a loaded machine.** A store test waits for a state change: a backup that ends, a swap that waits for a lock, a claim that expires. Some waits had a fixed short limit that a loaded machine can pass while the code is correct, and the test then fails:

| Wait | File | Old limit |
| --- | --- | --- |
| `waitForDropSchema` | `internal/store/postgres/keep_control_swap_internal_test.go` | 10 s |
| `waitForSwap` | `internal/store/postgres/snapshot_swap_internal_test.go` | 10 s |
| `staleFinish` | `pkg/store/storetest/backup_test.go` | 10 s |
| `gateWait` | `internal/store/sqlite/write_gate_internal_test.go`, `busy_export_internal_test.go` | 30 s |
| `lockWaitLimit` | `internal/store/postgres/audit_hold_internal_test.go`, `busy_export_internal_test.go` | 1 minute |

Also, `checkRecovered` (`internal/store/sqlite/backup_recovery_test.go`) waited two times, each with its own 20-minute limit, so one stuck test could wait 40 minutes.

`storetest.StuckTestLimit` was exported from the public `storetest` package. A conformance-suite user (an SDK adapter author) calls the `Run...` functions and never needs the limit: `rg -n 'StuckTestLimit' --glob '!pkg/store/storetest/**'` gave only `internal/store/sqlite` and `internal/store/postgres`, which are in this module.

## What Changes

- A test helper package `internal/stucktest` gives `Limit` (20 minutes, the old `StuckTestLimit`) and a `Deadline` value. `Start(t)` returns a deadline `Limit` after now. A test that waits more than one time passes one `Deadline` to each wait.
- Each wait in the table polls or receives as before and ends at a `stucktest` deadline, not at a short fixed limit. Every assertion stays.
- `checkRecovered`, the restore worker rig, the gate rig and the held backup of the blob delete cases each hold one deadline for all their waits.
- `storetest.StuckTestLimit` is removed from the SDK. `internal/tools/sdksurface/api.txt` is regenerated with `go run ./cmd/sdksurface -write`.

Out of scope: a change of product code. The diff touches test files, test helpers and the SDK surface list only.

Upgrade path: none. No shipped tag has `StuckTestLimit` (no tag exists before 1.0 in this repository: `git tag` is empty).

## ADR check

No ADR decides the wait limits of tests. The SDK surface rule applies: the exported API of `pkg/` changes only with a regenerated `api.txt`, which this change does.

## Open questions

none

Questions considered: a global registry of deadlines by test (refused: `gochecknoglobals` refuses a package variable, and a `nolint` is not allowed); keep `StuckTestLimit` exported (refused: no user outside the module, and the issue asks to move it); stop a wait when the context of the test ends (refused for `Receive`: a cleanup runs after that context ends, and the gate rig waits in a cleanup).
