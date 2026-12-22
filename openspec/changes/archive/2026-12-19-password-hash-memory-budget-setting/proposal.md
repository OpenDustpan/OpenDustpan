Issue: #2232 (part: `password.hashMemoryBudgetKiB`).

## Problem

ADR 285 decision 9 says that the setting `password.hashMemoryBudgetKiB` holds the memory budget of the password hashes of one instance, at least 64 MiB. The server uses the constant default of 80 MiB (`localuser.DefaultHashMemoryBudgetKiB`). No flag, variable or file key sets it, and the settings resource does not show it.

## Evidence

`pkg/dustpan/localusers.go` calls `argon2id.NewBudget(localuser.DefaultHashMemoryBudgetKiB)`. The issue comment of 2026-12 lists this setting as open.

## Fix boundary

- A static setting of `serve`: the flag `--password-hash-memory-budget-kib`, the variable `DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB` and the file key `password.hashMemoryBudgetKiB`, default `81920`. ADR 285 decision 9 says "static setting"; the settings resource shows it from the static layer, applied at a restart.
- `serve` refuses to start with a value below `65536` (ADR 285 decision 9) or above the largest `uint32` (the type of the budget). The ADR gives no upper bound, so the code adds none beyond the type.
- The SDK option `dustpan.WithPasswordHashMemoryBudget` carries the value to the hash budget. `argon2id.NewBudget` keeps its own check of the floor.
- `opendustpan dev` takes no flag for it and uses the default.

The other parts of #2232 (the SSO audit entry, MFA after a password, the email reset and the route `sign-in/demo`) stay open in #2232.

## Check

`go test ./cmd/opendustpan/ -run TestServeChecksThePasswordHashBudget`, `go test ./pkg/dustpan/ -run TestPasswordHashBudgetReachesTheService`, the e2e step of the settings resource, and a mutation of each guard.

## ADR check

This builds ADR 285 decision 9 as written. No owner-tagged ADR conflicts.

## Open questions

none
