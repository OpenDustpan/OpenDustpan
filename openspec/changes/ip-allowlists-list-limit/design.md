## Context

The stored value of a setting holds 1024 bytes. A list of 64 entries needs more. The limit is a property of the declaration of a key, so the settings service checks it before the store sees the value.

## Decisions

1. **The limit is a field of the declaration.** A key with no limit keeps the old limit of 1024 bytes. The list keys declare 4096. The linter `exhaustruct` needs the field in each literal: the preflight pull request adds it.
2. **The baselines change in place.** No tag shipped the shape, so there is no migration (the project has no users and no installations before the first tag).

## Contract

| Item | Value |
| --- | --- |
| `setting.Declaration.Limit` | NEW field, `int` bytes; zero means 1024. |
| `settings` check, both baselines | Value length at most 4096 bytes for the list keys. |
| 400 answer | Names the limit: `limit: 4096 bytes`. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The table check refuses a row over the limit. | A row of 4097 bytes written straight to the table, one test in each dialect package (`internal/store/sqlite`, `internal/store/postgres`). The port suite cannot write a row: it has no `database/sql`, and the service check runs first. |
| service | The settings service refuses a value over its limit. | A value of 4097 bytes gives the 400 answer. |
| HTTP handler | The handler answers 400 and names the limit. | `PATCH` of 4097 bytes. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| save of a list | The value is over 4096 bytes. | Shorten the list. | No change is stored. |
