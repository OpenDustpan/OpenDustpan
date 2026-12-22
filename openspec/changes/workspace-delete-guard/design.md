## Context

The guard exists for a stack. This change gives a workspace the same guard, with one difference: the server keeps no resource count of a workspace, so the delete reads the current state.

## Decisions

1. **Count from the state, and fail closed.** The count has three results: none, some and not readable. A workspace with no state version has none. The result is "none" only for a state of version 4 whose `resources` is a list, whose entries each have a known `mode` and a list `instances`, and whose managed entries have no instance. A deposed instance counts. Each other shape is "not readable": an encrypted state, a missing `resources` or `instances`, an unknown mode or version, text that is not JSON, and a missing blob. "Not readable" needs the override, as resources do. A failed read of the store is an error, and deletes nothing.
2. **The delete names the state that was counted.** `CheckState` makes a `CheckedState` with the workspace, its state version and the result. The handler uses it for the authorization, and gives the same value to `ForceDelete`. `ForceDelete` does not trust it: for an entry that does not name `unit:delete-forced`, it counts again, as `ForceDelete` of a stack does. It first compares the workspace and the state version of the new count with the given ones, and returns `ErrStateChanged` when they differ. Only then does it return `ErrDeleteOverride`. The store compares its state version with the current one in the transaction of the delete, and returns `ErrStateChanged` when they differ. So a run that writes resources between the count and the delete cannot lose them, and the caller gets 409 and not a wrong 403.
3. **`Delete` becomes two methods.** `SafeDelete` never deletes a workspace with resources or with followers. `ForceDelete` deletes a workspace with resources only when the audit entry names `unit:delete-forced`. The method `Delete` goes away.
4. **The store gets the delete mode.** `SafeDelete` uses the check for followers in the transaction of the delete, as the normal delete of a stack does. A check in the handler only would miss a follower that is added at the same time.
5. **`DELETE` stays the forced delete.** With no resources it needs `unit:manage` only, also for a workspace with followers, as today.
6. **Fixed details.** The detail of each 409 is a constant plus the workspace ID. It holds no name. Only the detail for a lock holds `locked`. No detail holds `being processed`.

## Structure

- `CheckedState` has unexported fields. `CheckState` fills them, or `NewCheckedState`, which refuses an empty workspace ID and an unknown count. Go lets a caller write the zero value, so the service and the store refuse a zero value with `ErrInvalid`.
- `NewCheckedState` exists for a caller that has a store and no service, for example the conformance suites. It cannot prove that the count is right, as the `DeleteGuard` of a stack cannot. So `ForceDelete` counts again, and a wrong "none" does not pass the service. A caller that has the store itself can pass a wrong count to the store.
- `DeleteGuard` holds a `CheckedState` and the mode, so that the store method keeps the limit of five arguments. `DeleteGuard.Allow` holds the checks that both stores make, so that they cannot differ.

## Contract

```go
// Package workspace.
var (
	// ErrHasResources: a safe delete of a workspace that manages resources.
	ErrHasResources = errors.New("workspace still manages resources")
	// ErrStateNotReadable: a safe delete of a workspace whose state the server cannot count.
	ErrStateNotReadable = errors.New("the server cannot read the state of the workspace")
	// ErrDeleteOverride: a forced delete that needs unit:delete-forced, with an entry that names another action.
	ErrDeleteOverride = errors.New("the workspace still manages resources, or the server cannot read its state. " +
		"The delete needs the action unit:delete-forced")
	// ErrStateChanged: the current state version is not the one that was counted.
	ErrStateChanged = errors.New("the state changed during the delete")
)

// DeleteMode says which refusals a delete has. The zero value refuses the most.
type DeleteMode uint8

const (
	// DeleteSafe refuses a workspace with resources, with a state that the server
	// cannot read, or with followers.
	DeleteSafe DeleteMode = iota
	// DeleteForced refuses a workspace with resources only without the override. It
	// records the number of followers on the audit entry.
	DeleteForced
)

type CheckedState struct{ /* unexported */ }

// ResourceCount is the result of the count. The zero value is no result.
type ResourceCount uint8

const (
	ResourcesNotReadable ResourceCount = iota + 1
	ResourcesNone
	ResourcesSome
)

// NewCheckedState returns ErrInvalid for an empty id or an unknown count. An
// empty current means that the workspace has no state version.
func NewCheckedState(id ID, current StateVersionID, count ResourceCount) (CheckedState, error)

// Count returns the result of the count.
func (c CheckedState) Count() ResourceCount

// NeedsOverride reports whether a forced delete needs unit:delete-forced. It is
// true for the zero value.
func (c CheckedState) NeedsOverride() bool

// DeleteGuard is what a store checks. The zero value deletes nothing.
type DeleteGuard struct {
	State CheckedState
	Mode  DeleteMode
}

// Allow is the check of a store in the transaction of the delete. id and current
// are the values of the row, and action is the action of the audit entry. It
// returns ErrInvalid for a zero value or an unknown mode, ErrStateChanged for
// another workspace or state version, and for a state that needs the override
// ErrHasResources or ErrStateNotReadable with DeleteSafe, and ErrDeleteOverride
// with DeleteForced and another action than unit:delete-forced.
func (g DeleteGuard) Allow(action string, id ID, current StateVersionID) error

// CheckState counts the managed resources of the current state of ref.
func (s *Service) CheckState(ctx context.Context, ref Ref) (CheckedState, error)

// SafeDelete soft-deletes ref. It returns ErrHasResources, ErrStateNotReadable,
// dependency.ErrHasDependents, ErrStateChanged, ErrLocked, ErrPendingState or
// ErrNotFound, and then changes nothing.
func (s *Service) SafeDelete(ctx context.Context, ref Ref, e audit.Entry) error

// ForceDelete soft-deletes the workspace of checked. When it counts again, another
// workspace or state version than the one of checked gives ErrStateChanged, before
// ErrDeleteOverride. It returns ErrDeleteOverride, ErrStateChanged, ErrLocked,
// ErrPendingState, ErrNotFound, or ErrInvalid for a zero checked, and then changes
// nothing.
func (s *Service) ForceDelete(ctx context.Context, ref Ref, checked CheckedState, e audit.Entry) error

// Store. guard says which refusals the delete has.
DeleteWorkspace(ctx context.Context, ref Ref, guard DeleteGuard, fence namespace.Fence, d inventory.Deletion) error
```

For the routes of #1211, task 2.3.2: the handler calls `SafeDelete` and maps the errors. `<id>` is the workspace ID, and `<console>` is the console page of the workspace.

| Error | Status | Code | Detail |
| --- | --- | --- | --- |
| `ErrHasResources` | 409 | `workspace.has-resources` (NEW) | "The workspace still manages resources. Run tofu destroy first. See GET /api/dustpan/v1/namespaces/{namespace}/units/<id>/dependents and <console>." |
| `ErrStateNotReadable` | 409 | `workspace.state-not-readable` (NEW) | "The server cannot read the state of the workspace, so it cannot tell whether resources exist. Delete with -force. See <console>." |
| `dependency.ErrHasDependents` | 409 | `trigger.dependents` | "Other stacks and workspaces depend on the workspace. See GET /api/dustpan/v1/namespaces/{namespace}/units/<id>/dependents and <console>." |
| `ErrStateChanged` | 409 | `workspace.state-changed` (NEW) | "The state changed during the delete. Run the command again." |
| `ErrPendingState` | 409 | the code that main has | "A run writes a new state version. Run the command again when it ends." |
| `ErrLocked`, also with `manuallock.ErrLocked` | 409 | the code that main has | "The workspace is locked. See <console>." |

`{namespace}` stays a placeholder in the text, because the detail holds no name.

`DELETE` of a workspace: 204; 403 with "The workspace was not deleted. Its state still lists resources, or the server cannot read the state. If the state lists resources, run tofu destroy first. If not, ask an administrator with the action unit:delete-forced to delete the workspace." and the code `workspace.delete-override` (NEW); 409 for `ErrStateChanged` and for the errors that main has. Actions: `unit:manage`, and `unit:delete-forced` when `NeedsOverride` is true, both on the workspace.

Workspace document: `permissions` gets `"can-force-delete": true` or `false`.

No schema changes.

## Layers (defense in depth)

| Layer | Guard | Hostile case | Test |
| --- | --- | --- | --- |
| handler | Authorizes `unit:delete-forced` on the workspace | A maintainer; a caller with the action on another workspace; an authorizer that fails | No delete. A denied entry for a refusal |
| service | `ForceDelete` reads the action of the entry | Entries with an empty action, `unit:manage`, other case, a space, a line break | `ErrDeleteOverride`, and the store gets no delete |
| service | `ForceDelete` counts again unless the entry names `unit:delete-forced` | A `CheckedState` that says "none" for a workspace with resources | `ErrDeleteOverride`, and the store gets no delete |
| constructor | `NewCheckedState` checks its values | An empty workspace ID; the counts 0 and 4 | `ErrInvalid` |
| store | A safe delete of a counted resource, and a forced one whose entry names another action | `CheckedState` with "some" and with "not readable", straight to each store | `ErrHasResources`, `ErrStateNotReadable` or `ErrDeleteOverride`, and no delete |
| service | The count fails closed | An encrypted state, a missing blob, a missing or wrong `resources` or `instances`, an unknown mode or version | Counts as not readable |
| service and store | A zero `CheckedState` | `workspace.CheckedState{}` straight to each | `ErrInvalid`, and no delete |
| store | The comparison in the transaction | A state version that lands after the count, on both stores | `ErrStateChanged`, and the workspace stays |
| store | The check for followers in the transaction | A follower that is added after the count, on both stores | `dependency.ErrHasDependents` for a safe delete |
| answer | Constant details | A workspace whose name is `locked`, and one whose name is HTML | No detail holds the name. Only the detail for a lock holds `locked` |

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| Count | The store fails | 500, no delete |
| Count | The blob is missing or damaged | Needs the override |
| Delete | The state changed | 409, no delete. The person runs the command again |
| Delete | The audit append fails | No delete, as today |

## Risks

- A forced delete with `unit:manage` reads the state two times. Such a state holds no resources, so it is small in most cases.
- A delete reads the whole state, up to the largest state of the installation. The read uses the budget for large bodies (`--max-body-bytes-in-flight`), like the other full reads. A delete reserves the size of the state, at most 8 MiB, and nothing for a workspace with no state. The count comes before the check of the locks, so a delete of a locked workspace reads the state too, and up to two times with `unit:manage` only.
- A current state version whose row is missing makes each delete answer 409, also for an admin. This needs a damaged database, and nothing is deleted.
- The delete of the workspace service and of its store has callers in the TFE handler, the store suites and the tests of `pkg/dustpan`. An embedder reaches the service through `Server.Workspaces()`. Each caller changes, and the release notes name the change.
- A script that runs `tofu workspace delete -force` as a maintainer now gets 403 for a workspace with resources.
