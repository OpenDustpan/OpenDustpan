## Context

The audit log is append-only per scope. A caller that writes "the first entry for a fact" must read and append in one transaction, or two servers that start together write two entries. The port method does both under the audit lock of the scope.

## Decisions

1. **A new port, not a change of `audit.Store`.** `audit.Store` does not change, so no fake of it needs a new method (structure over check).
2. **The `differs` function decides.** The adapter reads the newest entry of the action of `e` in the scope, calls `differs(newest, found)`, and appends only on true. The adapter owns the lock and the transaction. The caller owns the rule.
3. **The append joins the creation transaction.** An entry that records a write is in the transaction of that write. The creation ports take an `audit.Conditional` and run its append after the create, in the same transaction, and a failed append rolls the creation back. The old ports do not change, so no fake is affected.
4. **The cases come before the adapters** (ADR 60 decision 1).

## Contract

| Item | Value |
| --- | --- |
| `audit.ConditionalAppender` | NEW port in `pkg/audit/audit.go`; one method. |
| `AppendIfNewestDiffers` | `(ctx, fence namespace.Fence, e Entry, differs func(newest Entry, found bool) bool) (Entry, bool, error)`. The bool result is true when it appended. |
| Errors | As Append: `audit.ErrInvalidEntry`, `namespace.ErrNotFound`, `namespace.ErrFenced`. |
| Queries | NEW in `internal/store/sqlite/queries.sql` and `internal/store/postgres/queries.sql`: the newest entry of one action in one scope. |
| `audit.Conditional` | NEW type: `Entry` and `Differs`. |
| `access.RecordingCreator` | NEW port: `CreateNamespaceWithGrantRecording(ctx, ns, g, e, rec audit.Conditional) error`. |
| `audit.NamespaceRecorder` | NEW port in `pkg/audit/audit.go`: `CreateNamespaceRecording(ctx, ns namespace.Namespace, rec Conditional) error`. The port is in `pkg/audit` and not in `pkg/namespace`, because `pkg/audit` imports `pkg/namespace`; the other direction is an import cycle. |

## Where the ports live

A port that takes an audit value lives in a package that already imports `pkg/audit`, as `job.StartDenier.DenyStart(ctx, fence, e audit.Entry)` does and as `access.RecordingCreator` does in `pkg/access`. `pkg/namespace` stays below `pkg/audit` and imports it never. So the namespace creation port is `audit.NamespaceRecorder` in `pkg/audit`, next to `audit.Conditional`. The SQL stores implement it next to `CreateNamespace`.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | One transaction holds the audit lock of the scope. | Case 3: two concurrent calls append once. |
| port adapter | The read filters on the action of the entry. | Case 4: an entry of another action is not the newest. |
| port adapter | A stale fence is refused. | Case 5: nothing is appended. |
| port adapter | The append is in the transaction of the creation. | Case 2 of task 1.2: a failed append stores no namespace. |
| service | The caller passes `differs`; a nil `differs` is refused. | A nil `differs` returns `audit.ErrInvalidEntry`. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| append | The fence is stale. | Read the fence again and call again. | Nothing is appended. |
| append | The transaction fails. | Call again. | Nothing is appended. |
