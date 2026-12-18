Issue: #4577 (items 2, 4 and 5; item 1 is on main).

## Why

**Persona: auditor.** An auditor with `server:read-principals` lists the principals of the kind `agent` to see the record of Dusty.

The security review of the agent principal change left optional findings:

1. `GrantsOf` needed a doc comment that says which grants it returns. Main has it: `pkg/access/service.go:629` ("the current grants of subject, on every object") and `pkg/access/access.go:671`.
2. The agent list (`GET /api/server/principals?kind=agent`) answered the ceiling grants of Dusty to each caller with `server:read-principals`. It filtered the grants by role only. The grants of the installation and of each namespace are access data: the access review needs `server:read-access` or `namespace:read-access` for them.
3. Bound the size of `ConnectInput.Namespaces` when the connect route lands. The route is not on main (`ConnectModel` of `internal/agent/connect.go` has no caller outside the tests), so this item stays open in the issue.
4. Two PostgreSQL tests of the agent checks used the shared database and not a fresh schema.
5. `checkEntryFences` and `grantFences` had no direct test.

## What Changes

- The agent list answers a ceiling grant only when the caller holds the read action of the access of its object: `server:read-access` for a grant on the installation, `namespace:read-access` for a grant on a namespace. A denial leaves the grant out of the row. Any other error of the authorizer answers the error and no row (fail closed). The guide `docs/guides/dusty-principal.md` says so.
- `TestCheckStagedAgentRecordsWithoutPrincipal` and `TestConnectModelRefusesAZeroWrite` use `agentChecksIsolated`. The helper `agentChecksOpen` is removed.
- New internal tests in `internal/store/sqlite` and `internal/store/postgres` send hostile writes and entries to `grantFences` and `checkEntryFences` alone.

## ADR check

- ADR 250 (defense in depth): the list checks the read of each grant at the point of use, for the object, and fails closed on an error of the authorizer. Each new guard has its own test.
- ADR 251: the copy says "grant" and "namespace"; no tool word changes.
- No ADR conflicts.

## Open questions

none
