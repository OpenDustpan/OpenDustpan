## Context

`DurableClaimer.claimOnce` asks the gate guard before it applies the claim of a phase (`gateRefusal` in `pkg/job/claimer.go`).

## Decisions

1. **Log the cause.** `gateReason` logs the guard error at error level with the job ID and the unit. The reason of a job and the audit entry keep fixed text.
2. **Give back on a read error.** A guard error is not a gate. `gateRefusal` returns an error, and `claimOnce` gives the operation back with `giveBack`, as it does for a fence read error. The returned error is a fixed error with no text of the cause.
3. **Fail closed.** No path lets the claim run after a guard error.
