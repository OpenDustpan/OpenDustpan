## Context

The version row of an instance is keyed by its ID. Today the ID is the random instance ID of each start, so a crash leaves a row that no later start replaces.

## Decisions

1. **Two names for two jobs.** The instance ID (new at each start) names the process in its audit entries, its claims and its leases. The instance name (optional, stable) names its version row. The structure makes a shared lease impossible: the name never reaches the claim and lease code, because only `newInstanceState` reads `settings.instanceName`.
2. **One allowlist.** `instance.CheckName` holds the rule: 1 to 64 lowercase letters, digits, dot and dash, a letter or a digit at each end, and not the prefix `ins-`. The flag check, `NewServer` and the store each check. The store check (`installation.Instance.Validate`) is wider and stays as it is.
3. **A report, not a check.** Before the write, a server with a name reads the rows and logs the row that the write replaces. A row is not a lease, so the server cannot tell a crash from a second live process. The log line gives the operator the start time and the version to compare.

## Contract

- `func instance.CheckName(name string) error`: returns an error that wraps `instance.ErrInvalidName`.
- `const instance.MaxNameLength = 64`.
- `func dustpan.WithInstanceName(name string) dustpan.Option`: `NewServer` returns an error that wraps `dustpan.ErrInvalidOption` for a name that `CheckName` refuses. Empty means the instance ID.
- Flag `--instance-name`, variable `DUSTPAN_INSTANCE_NAME`, file key `instance-name`, default empty.
- Start log line `instance`: the new attribute `version_row_id`.
- `GET /api/server/instances`: unchanged. The `id` of a row is the name when one is set.
