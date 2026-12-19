## Context

The namespace list moves from a column to a key of the settings resource, so one path writes a value, one revision and one audit entry (ADR 212 decision 7).

## Decisions

1. **The key is declared by the area.** `pkg/dustpan/area_ipallow.go` declares `ipAllowlist.namespace` with `setting.LevelNamespace` and the reduces-security hook `listReducesSecurity`. The installation list of `cli.SettingDeclarations` does not change.
2. **The store port reads the row.** `NamespaceList` and `NamespacesWithList` read the settings row. `SetNamespaceList` goes, so there is one write path (structure over check).
3. **The column goes in the baselines.** No tag shipped the shape, so there is no migration.
4. **The legacy route goes in the same change**, because it calls `SetNamespaceList`.
5. **No credential is exempt from a namespace list.** ADR 403 decision 2 names the bootstrap admin token. The gate loses `bootstrapExempt`, and the option `--ip-allowlists-include-bootstrap` goes. Removing the option is the structural fix: no setting can bring the exemption back. The way out of a lockout is a request from an address in the list, or host recovery.

## Open design points

- A warning at write time when a list locks out the networks of runner, job or SCIM tokens. This change adds no such warning. The guide tells the administrator to add these networks first.

## Contract

| Item | Value |
| --- | --- |
| Key | `ipAllowlist.namespace`; `Level: setting.LevelNamespace`; `Database: true`; `Check: checkList`. |
| `ipallow.Store` | `NamespaceList`, `NamespacesWithList` read the settings row; `SetNamespaceList` removed. |
| Schema | Column `namespaces.ip_allowlist` removed from both baselines. |
| Legacy route | `GET`, `PUT`, `DELETE` `/api/server/namespaces/{namespace}/ip-allowlist` removed. |
| Bootstrap exemption | `bootstrapExempt`, `WithIPAllowlistsIncludeBootstrap` and `--ip-allowlists-include-bootstrap` removed. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | A stored value that does not decode denies. | Store `not-a-cidr` straight in the row and check that the gate denies. |
| service | `checkList` refuses an invalid list, 65 entries, an empty list and a value over 4096 bytes. | The table of task 1.1. |
| service | A widen needs a fresh step when the installation requires it. | A widen without a step gives 403. |
| service | The gate denies when the read of the stored list fails. | A failed read gives denial and an audit entry. |
| gate | The gate checks the bootstrap admin token like every other principal. | Task 1.2: the token from a denied address is denied. |
| HTTP handler | A namespace route refuses each credential from a denied address. | Tasks 1.2 and 1.3: 403 and a `denied` audit entry. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| gate read of the list | The store fails. | Retry the request. | The gate denies and writes the denial to the audit log. |
