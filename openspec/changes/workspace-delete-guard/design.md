## Context

The guard exists for a stack. This change gives a workspace the same guard, with one difference: the server keeps no resource count of a workspace, so the delete reads the current state.

## Decisions

1. **Count from the state, one time.** The service reads the current state version and counts the managed resources that have an instance. A workspace with no state version has none. An encrypted state, a state that does not decode and a blob that is missing count as "not readable", and need the override as resources do. A failed read of the store is an error, and deletes nothing.
2. **The count is tied to its state version.** `DeleteWorkspace` gets the ID of the state version that the service counted. The store compares it with the current state version in the transaction of the delete, and returns `ErrStateChanged` when they differ. So a run that writes resources between the count and the delete cannot lose them.
3. **`Delete` becomes two methods.** `SafeDelete` never deletes a workspace with resources. `ForceDelete` deletes one only when the audit entry names `unit:delete-forced`. The method `Delete` goes away, so no caller can delete without a choice.
4. **`DELETE` stays the forced delete.** With no resources it needs `unit:manage` only, also for a workspace with followers, as today.
5. **Fixed texts.** The detail of each 409 is a constant. It holds no name, and only the text for a lock holds `locked`. No text holds `being processed`.

## Structure

- The type `CheckedState` has unexported fields. Only the count of the service makes one, and the store needs one for a delete. So a delete without a count does not compile.
- The stack service has the same split into a guarded delete and a forced delete. The two tools share no type (ADR 12).

## Contract

```go
// Package workspace.
var (
	// ErrHasResources: a safe delete of a workspace that manages resources.
	ErrHasResources = errors.New("workspace still manages resources")
	// ErrStateNotReadable: a safe delete of a workspace whose state the server cannot count.
	ErrStateNotReadable = errors.New("the server cannot read the state of the workspace")
	// ErrDeleteOverride: a forced delete that needs unit:delete-forced, with an entry that names another action.
	ErrDeleteOverride = errors.New("the delete of a workspace that still manages resources needs the action unit:delete-forced")
	// ErrStateChanged: the current state version is not the one that was counted.
	ErrStateChanged = errors.New("the state changed during the delete")
)

// NeedsDeleteOverride reports whether a forced delete of ref needs unit:delete-forced.
func (s *Service) NeedsDeleteOverride(ctx context.Context, ref Ref) (bool, error)

// SafeDelete soft-deletes ref. It returns ErrHasResources, ErrStateNotReadable,
// ErrStateChanged, ErrLocked, ErrPendingState or ErrNotFound, and then changes nothing.
func (s *Service) SafeDelete(ctx context.Context, ref Ref, e audit.Entry) error

// ForceDelete soft-deletes ref. It returns ErrDeleteOverride, ErrStateChanged,
// ErrLocked, ErrPendingState or ErrNotFound, and then changes nothing.
func (s *Service) ForceDelete(ctx context.Context, ref Ref, e audit.Entry) error

// Store: DeleteWorkspace gets the checked state. It returns ErrStateChanged when
// the current state version of ref is not the one of checked.
DeleteWorkspace(ctx context.Context, ref Ref, checked CheckedState, fence namespace.Fence, d inventory.Deletion) error
```

For the routes of #1211, task 2.3.2: the handler calls `SafeDelete` after its check for followers, and maps the errors:

| Error | Status | Detail |
| --- | --- | --- |
| `ErrHasResources` | 409 | "The workspace still manages resources. Run tofu destroy first." |
| `ErrStateNotReadable` | 409 | "The server cannot read the state of the workspace, so it cannot tell whether resources exist." |
| `ErrStateChanged` | 409 | "The state changed during the delete. Run the command again." |
| `ErrLocked` | 409 | The text that main has. It holds the word `locked`. |

`DELETE /api/v2/organizations/{organization}/workspaces/{workspace}`: 204; 403 with the text of `ErrDeleteOverride` and "Run tofu destroy first, or ask an administrator for the action."; 409 for `ErrStateChanged` and for the errors that main has. Actions: `unit:manage`, and `unit:delete-forced` for a workspace with resources or an unreadable state, both on the workspace.

Workspace document: `permissions` gets `"can-force-delete": true` or `false`.

No schema changes.

## Layers (defense in depth)

| Layer | Guard | Hostile case | Test |
| --- | --- | --- | --- |
| handler | Authorizes `unit:delete-forced` on the workspace | A maintainer; a caller with the action on another workspace; an authorizer that fails | No delete. A denied entry for a refusal |
| service | `ForceDelete` reads the action of the entry | Entries with an empty action, `unit:manage`, other case, a space, a line break | `ErrDeleteOverride`, and the store gets no delete |
| service | The count fails closed | An encrypted state, a missing blob, `resources` that is not a list, a state of the largest size | Counts as not readable |
| store | The comparison in the transaction | A state version that lands after the count, on both stores | `ErrStateChanged`, and the workspace stays |
| answer | Constant details | A workspace named `locked` and one with a name of HTML | No detail holds the name. Only the lock text holds `locked` |

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| Count | The store fails | 500, no delete |
| Count | The blob is missing or damaged | Needs the override |
| Delete | The state changed | 409, no delete. The person runs the command again |
| Delete | The audit append fails | No delete, as today |

## Risks

- A delete reads the whole state, up to the largest state of the installation. The read uses the budget for large bodies (`--max-body-bytes-in-flight`), like the other full reads.
- A script that runs `tofu workspace delete -force` as a maintainer now gets 403 for a workspace with resources.
