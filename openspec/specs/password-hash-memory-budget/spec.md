# password-hash-memory-budget Specification

## Purpose
The memory budget of the password hashes limits the memory that the password sign-ins of one instance use at the same time. An operator sets it at the start of the server, and the settings resource shows it. It does not cover the cost of one hash or the budgets of the sign-in failures.

## Requirements

### Requirement: The memory budget of the password hashes is a static setting

`serve` SHALL read the memory budget of the password hashes of one instance from `--password-hash-memory-budget-kib`, `DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB` or the file key `password.hashMemoryBudgetKiB`, in KiB, with the default `81920`. `serve` SHALL refuse to start with a value below `65536` or above `4294967295`. The settings resource SHALL show the effective value under the key `password.hashMemoryBudgetKiB`, set by the static layer only and applied at a restart.

#### Scenario: A budget below the floor
- **WHEN** an operator starts `serve` with `--password-hash-memory-budget-kib=65535`
- **THEN** `serve` stops with an error that names the flag and the range

#### Scenario: The default in the settings resource
- **WHEN** an administrator reads the settings of an installation that does not set the budget
- **THEN** the setting `password.hashMemoryBudgetKiB` has the value `81920` and no database layer
