## Context

The namespace list moves from a column to a key of the settings resource, so one path writes a value, one revision and one audit entry (ADR 212 decision 7).

## Decisions

1. **The key is declared by the area.** `pkg/dustpan/area_ipallow.go` declares `ipAllowlist.namespace` with `setting.LevelNamespace` and the reduces-security hook `listReducesSecurity`. The installation list of `cli.SettingDeclarations` does not change.
2. **The store port reads the row.** `NamespaceList` and `NamespacesWithList` read the settings row. `SetNamespaceList` goes, so there is one write path (structure over check).
3. **The column goes in the baselines.** No tag shipped the shape, so there is no migration.
4. **The legacy route goes in the same change**, because it calls `SetNamespaceList`.

## Contract

| Item | Value |
| --- | --- |
| Key | `ipAllowlist.namespace`; `Level: setting.LevelNamespace`; `Database: true`; `Check: checkList`. |
| `ipallow.Store` | `NamespaceList`, `NamespacesWithList` read the settings row; `SetNamespaceList` removed. |
| Schema | Column `namespaces.ip_allowlist` removed from both baselines. |
| Legacy route | `GET`, `PUT`, `DELETE` `/api/server/namespaces/{namespace}/ip-allowlist` removed. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | A stored value that does not decode denies. | Store `not-a-cidr` straight in the row and check that the gate denies. |
| service | `checkList` refuses an invalid list, 65 entries, an empty list and a value over 4096 bytes. | The table of task 1.1. |
| service | A widen needs a fresh step when the installation requires it. | A widen without a step gives 403. |
| service | The gate denies when the read of the stored list fails. | A failed read gives denial and an audit entry. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| gate read of the list | The store fails. | Retry the request. | The gate denies and writes the denial to the audit log. |
