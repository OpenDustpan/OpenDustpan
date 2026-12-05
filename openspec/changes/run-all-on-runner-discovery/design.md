## Context

A discovery job runs `terragrunt find` and `tofu workspace show` on a runner,
in the job sandbox. Its result is a change order with revision 1 that the shim
writes through the change order API. The job has no unit, and its token holds
one grant of `changeorder:author` on the namespace of the job. The server runs
no code of the repository.

## Decisions

1. **A job kind in an unexported field.** `job.Spec` gets the unexported
   field `kind`, of the unexported type `specKind`. The zero value is the unit
   job. Only `job.NewDiscoverySpec` sets the discovery kind. A struct literal
   of `job.Spec` outside the package cannot set it, so every existing path
   keeps the kind "unit job" and its unit check. The start check refuses an
   empty `Unit` unless the kind is discovery, and refuses a discovery spec
   with a `Unit`. The four operations of the job model do not change.
2. **The grant is a stored row with the lifetime of the job.** The job store
   writes the grant row in the transaction of the job start, and ends it in
   the transaction of the job end. So no discovery job exists without its
   grant, and no grant lives after its job. The grant is a normal row: a user
   lists, audits and revokes it with the existing grant routes.
3. **The change order is the record.** The shim creates the change order and
   attaches revision 1 with the job token, through the existing create route
   of the change order API. The change order stores the ID of the discovery
   job. There is no discovery record and no new runner protocol message.
4. **The edges are a value that a constructor checks.** The unexported type
   `edgeList` holds the dependency edges of a revision. Only
   `changeorder.NewEdges` makes one. It refuses an edge with a unit outside
   the revision, an edge from a unit to itself, a repeated edge and a cycle,
   with `changeorder.ErrInvalid`. The attach takes an `Edges` value, so the
   store cannot write an edge list that the constructor did not check.
5. **Name to ID in the attach transaction.** The shim sends the workspace
   name. The store resolves it to the stable unit ID in the attach
   transaction and stores the ID only. A name with no workspace fails the
   attach with `changeorder.ErrInvalid`. The error names the unit path, the
   workspace name and the call that makes the workspace.
6. **No code constant.** The shim reads the limit 100 from the change order
   limit of ADR 190 (the same value that the attach checks). The discovery
   step uses the step timeout of the job, whose effective value the jobs API
   shows.

No structure makes a path escape or a count above the limit impossible on the
runner, because the input is a repository that a principal names. So these
are guards, each with a removal test (see "Layers").

## Contract

Go (`pkg/job`):

```go
// NewDiscoverySpec returns the spec of a discovery job in namespace ns.
// Errors: ErrInvalid (empty namespace, empty or bad location, empty pool,
// empty profile).
func NewDiscoverySpec(ns namespace.ID, loc Location, pool, profile string) (Spec, error)

// IsDiscovery reports whether s is the spec of a discovery job.
func (s *Spec) IsDiscovery() bool
```

Go (`pkg/changeorder`, on the change order core):

```go
// Edge says that the apply of From waits for the apply of To.
type Edge struct {
    From identity.Object
    To   identity.Object
}

// Edges is a checked edge list of one revision.
type Edges struct{ list edgeList }

// NewEdges checks edges against the units of the revision.
// Errors: ErrInvalid (a unit outside units, a self edge, a repeated edge,
// a cycle; the error names the units of the cycle).
func NewEdges(units []identity.Object, edges []Edge) (Edges, error)
```

The change order gets the field `DiscoveryJob string`: the ID of the job that
made it, or empty.

Jobs API, `POST /api/dustpan/v1/namespaces/{namespace}/jobs`:

- Request: the field `kind` (`"unit"` or `"discovery"`, default `"unit"`). For
  `"discovery"`: `location` (with `directory`), `pool` and `profile` are
  required, and `unit` must be absent.
- Response: `201` with the job. The job shows `kind` and the effective step
  timeout in seconds.
- Errors: `400` with `job.invalid` for a bad body. The authorization action is
  the open question of the proposal.

Change order API, create and attach (ADR 197 decision 5, ADR 210 paths):

- Request: each unit names `path` (the Terragrunt unit path, relative to the
  directory) and `workspace` (the workspace name). The field `edges` is a list
  of `{"from": "<path>", "to": "<path>"}`.
- Response: each unit shows its stable unit ID, its workspace name and its
  path. The change order shows `discoveryJob`.
- Errors: `400` with `changeorder.invalid` for an unknown workspace, a unit of
  another namespace, more than 100 units or an edge list that `NewEdges`
  refuses.

Schema (SQLite and PostgreSQL), table `change_order_edges`:

| Column | SQLite | PostgreSQL |
| --- | --- | --- |
| `change_order_id` | `TEXT NOT NULL` | `uuid NOT NULL` |
| `revision` | `INTEGER NOT NULL` | `integer NOT NULL` |
| `from_unit_id` | `TEXT NOT NULL` | `uuid NOT NULL` |
| `to_unit_id` | `TEXT NOT NULL` | `uuid NOT NULL` |

Primary key `(change_order_id, revision, from_unit_id, to_unit_id)`. Foreign
key `(change_order_id, revision)` to the revisions table. Column
`discovery_job_id` (nullable) on the change orders table.

Error code: `run.discovery-refused`, arguments `reason` (`too-many-units`,
`foreign-namespace`, `path-escape`), `count`, `limit`, `path`, `namespace`.

## Layers (defense in depth)

| Layer | Guard | Hostile test (removal test) | Denial entry |
| --- | --- | --- | --- |
| launcher | The directory opens with `os.OpenRoot` on the source snapshot. A path that escapes, also through a symlink, is refused before a read. | `TestDiscoveryPathEscapeRefused` calls the launcher step with `../` and a symlink out of the snapshot. | The job ends `failed`, and the job audit entry names `run.discovery-refused`. |
| shim | More than 100 units, or a unit of another namespace, is refused before the attach. | `TestShimRefusesLimitAndForeignUnit` gives the shim 101 units and a unit of another namespace, with the attach stubbed to accept all. | The job audit entry names `run.discovery-refused`. |
| change order service | The attach checks of ADR 190 decision 3 (namespace, 1 to 100 units) and `NewEdges`. | `TestAttachRefusesForeignUnitAndCycle` calls the service with the shim skipped. | The audit entry of the refused attach. |
| authorization | The grant has the namespace as its object and the job-ID claim. A token of another job, or a call after the job end, is denied. | `TestDiscoveryGrantEndsWithJob` and `TestDiscoveryGrantOtherJobDenied`. | The denied audit entry with the missing grant. |
| sandbox | The discovery step has the sandbox of every step: no state write. | `TestDiscoveryStepWritesNoState` runs a hook that tries a state write. | The denied audit entry of the state write. |

## Risks

- Terragrunt evaluates code of the repository. The sandbox of the step limits
  the effect. The server runs none of it.
- The change order core is not on main. This change cannot land before it.
