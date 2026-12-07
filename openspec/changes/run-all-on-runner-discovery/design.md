## Context

A discovery job runs `terragrunt find` and `tofu workspace show` on a runner,
in the job sandbox. Its result is a change order with revision 1 that the shim
writes through the change order API. The job has no unit. Its token acts as
the starting principal, limited to the namespace and to the change order of
the job. The server runs no code of the repository.

## Decisions

1. **A job kind in an unexported field.** `job.Spec` gets the unexported
   field `kind`, of the unexported type `specKind`. The zero value is the unit
   job. Only the NEW `job.NewDiscoverySpec` sets the discovery kind. A struct literal
   of `job.Spec` outside the package cannot set it, so every existing path
   keeps the kind "unit job" and its unit check. The start check refuses an
   empty `Unit` unless the kind is discovery, and refuses a discovery spec
   with a `Unit`. The four operations of the job model do not change.
2. **The token limit is a value that a constructor checks.** The job token
   rule gets the unexported type `jobChangeOrder`, which only the NEW
   `identity.NewJobChangeOrder` makes. It refuses an empty namespace and an
   empty job ID. The rule allows only the change order create of this job,
   one time, and the attach of revisions to the change order that records
   this job ID. It then asks the normal authorizer with the grants of the
   starter, the same as the unit limit of a unit job. No grant row exists,
   so nothing lives after the job: the token ends with the job, as every job
   token. The change order service checks `changeorder:author` of the
   starter on each unit at the create and at each attach.
   - A call outside the limit fails with the NEW sentinel
     `identity.ErrJobTokenOutsideChangeOrder`, wrapped with the denial of
     the subject, the action and the object, the same shape as
     `identity.ErrJobTokenOtherUnit` of a unit job token. The rule returns
     it before it asks the next authorizer, so the grants of the starter
     cannot change the result.
   - The token rule passes no action to the next authorizer without the
     limit check. The
     pass-through of `unit:read-outputs` and `unit:read-secrets` that a unit
     job token has does not apply to a discovery token: the rule denies
     every unit action, also these two, before it asks the next authorizer.
   - Only `namespace:start-run-all` on the namespace cancels a discovery
     job. `job:cancel` does not cancel it, and `job:approve` does not apply
     to it: a discovery job has no approval step.
   - The token ends at the job end or at its expiry, whichever comes first.
     A call after the expiry fails closed like a call after the job end.
     Both fail at authentication with the existing sentinel
     `identity.ErrJobTokenEnded` (401), as for every job token. The token
     rule is not asked, and `identity.ErrJobTokenOutsideChangeOrder` is
     only for a live token.
   - `jobtoken.Service.Authenticate` writes no audit entry, and the route
     guard records only the refusals of its authorizer. So the
     authentication step of the change order route writes the denied
     audit entry of a 401, without the token. The core adds this step in
     `internal/api/changeorders`, and this change adds the case of a job
     token to it.
3. **The change order is the record.** The shim creates the change order and
   attaches revision 1 with the job token, through the create route
   `POST /api/dustpan/v1/namespaces/{namespace}/change-orders` of the change
   order core, with the units. ADR 401 decision 4 says that the shim
   "creates the change order of this job and attaches revision 1". ADR 196
   (docs/adr/0196-change-order-ports-errors-fences-and-conformance.md:84)
   says: "Create stores o in planning with revision 1". So the core create
   with the units is the attach of revision 1. The attach route for later
   revisions comes with the changes of ADR 191. This change does not need
   it. The change order stores the ID of the discovery job. There is no
   discovery record and no new runner protocol message.
4. **The edges are a value that a constructor checks.** The unexported type
   `edgeList` holds the dependency edges of a revision. Only the NEW
   `changeorder.NewEdges` makes one. It refuses an edge with a unit outside
   the revision, an edge from a unit to itself, a repeated edge and a cycle,
   with `changeorder.ErrInvalid`. The attach takes an `Edges` value, so the
   store cannot write an edge list that the constructor did not check.
5. **Name to ID in the attach transaction.** The shim sends the workspace
   name. The store resolves it to the stable unit ID in the attach
   transaction and stores the ID only. A name with no workspace fails the
   attach with `changeorder.ErrInvalid`. The error names the unit path, the
   workspace name and the call that makes the workspace. A workspace that the
   starter cannot read gets the same answer, as the core gives for a unit
   that the caller cannot read.
6. **No code constant.** The shim reads the limit 100 from the change order
   limit of ADR 190 (the same value that the attach checks). The discovery
   step uses the step timeout of the job, whose effective value the jobs API
   shows.
7. **One change order for each discovery job, in the store.** A rule that
   reads before it writes cannot stop two parallel creates with one token.
   So the column `discovery_job_id` of the change orders table has a partial
   unique index (`WHERE discovery_job_id IS NOT NULL`) in both dialects. The
   create writes the job ID in the same transaction as the change order. A
   second create with the same job ID violates the index, and the store
   returns the NEW sentinel `changeorder.ErrDiscoveryOrderExists` (409,
   `changeorder.discovery-exists`). The one-create check of the token rule
   stays as a defense-in-depth layer with a comment that names the index.

8. **The job ID comes only from the job token.** ADR 401 decision 3 says:
   "The server limits the token to the namespace of the job and to the
   change order of this job." So the server takes the discovery job ID only
   from the authenticated principal, never from the body. Two layers each
   stop a job ID in the body alone:
   - The handler of the create refuses a body that carries a job ID field
     with 400. The strict decode of the core also refuses an unknown field.
     The check stays, with a defense-in-depth comment that names the strict
     decode and the service.
   - `changeordersvc.Service` reads the job ID only from the job token of
     the principal. Its input type has no job ID field, so the structure
     makes a job ID from the caller impossible at this layer. No test can
     send one, because such a call does not compile.
   - The service then checks the job of the token. It reads the stored job
     by the job ID of the principal. It refuses with `changeorder.ErrInvalid`
     and one denied audit entry when the job does not exist, is not of the
     kind discovery, is not running, is in another namespace than the path,
     or already has a change order. The check has a defense-in-depth
     comment that names the token rule and the store index.
   - Both the handler and the service read the job kind from the stored job,
     found by the job ID of the token. They never read it from a claim in the
     request. A read error or an unknown kind is refused with
     `changeorder.ErrInvalid` and one denied audit entry.
   Each refusal writes one denied audit entry, and each layer has its own
   hostile test.
9. **Only a discovery job token sends discovered units and edges.** ADR 401
   decision 7 says: "This rule applies only to change orders that discovery
   makes. The apply jobs of every other change order keep no order between
   them, as ADR 190 decision 10 says." So a create that carries
   `discoveredUnits` or `edges` is refused when the caller is a person, or
   any token that is not a discovery job token. A discovery job token that
   sends a plain `units` list with no `discoveredUnits` is refused with 400
   and one denied audit entry too: a discovery token exists only to send
   discovered units:
   - The handler of the create answers 400 with `changeorder.invalid`, with
     a defense-in-depth comment that names the service check.
   - `changeordersvc.Service` returns `changeorder.ErrInvalid`, with a
     defense-in-depth comment that names the handler check.
   Each refusal writes one denied audit entry, and each layer has its own
   hostile test.

10. **The job kind reaches the runner in the assignment.** The runner
   protocol type `protocol.Assignment` (`pkg/runner/protocol/protocol.go:383`)
   has no kind field on main: it has `Unit`, `Job`, `Phase`, `Sweep` and
   `Profile`. The change adds the NEW field
   `Kind string \`json:"kind,omitempty"\`` to it. The values are `""` (a unit
   job, as today) and `"discovery"`. The server sets it in the assignment
   literal of a phase in `internal/api/runnerapi/session.go:681`, from
   `j.Spec.IsDiscovery()`, and leaves `Unit` and `Tool` empty for a discovery
   job. The launcher reads `Kind` in `unsupported` and `runPhase`
   (`pkg/launcher/run/run.go:413` and `:366`): it runs the discovery step for
   `"discovery"`, refuses an unknown kind, refuses `"discovery"` with a
   `Unit`, and refuses `""` with no `Unit`. The comment of
   `runner.AssignmentVersion` (`pkg/runner/version.go:28`) says that a new
   field that an old launcher cannot honor must never reach an old launcher.
   So the operation of a discovery phase carries the assignment version 2,
   `runner.AssignmentVersion` becomes 2 (the highest that this release
   reads), and the operation of a unit phase keeps version 1, so that an
   older runner inside `runner.MaxSkew` still claims unit phases. The claim
   (`durable.ClaimRequest.MaxVersions`) never gives a discovery phase to an
   old runner. No release has shipped assignment version 1 to a user: the
   repository has no tag. So this change adds no compatibility code for
   version 1: no converter, no alias and no fallback path. Version 1 stays
   only as the version of a unit phase, and the existing claim filter
   `MaxVersions` keeps a discovery phase from an old runner.
   (lead-approved 2026-12-07)
11. **The profile comes in the start body, for a discovery job only.**
   `startBody` (`internal/api/jobs/start.go:55`) has no profile field on
   main, and its comment says that the server fixes the profile and a
   client never sends it. On main, the planner of a unit job sets
   `Profile: ""` (`pkg/dustpan/jobservice.go:696`), and `job.StartRequest`
   (`pkg/job/store.go`) has no profile field. A discovery job has no unit,
   so no unit setting can supply a profile. So:
   - `startBody` gets the NEW field `Profile string \`json:"profile"\``. The
     handler accepts it only with the kind `discovery`. A unit start with a
     profile is refused with 422 and `job.invalid`, so the rule "a client
     never sends the profile of a unit job" stays. The comment of
     `startBody` says this.
   - The handler parses the value with `profile.ParseID`
     (`pkg/profile/name.go:27`) and refuses a value that is not valid
     (allowlist).
   - A profile gives the runner the credentials of the profile, so the
     start also checks `profile:open` of the starter on the namespace of
     the path (`identity.ActionProfileOpen`, `pkg/identity/identity.go:634`),
     in the handler, with the same authorizer as the route. A caller
     without it gets 403 with `access.denied`, and no job.
   - `job.StartRequest` (`pkg/job/store.go`) gets the NEW field `Profile`.
     The discovery planner in `pkg/dustpan/jobservice.go` reads the profile
     from the profile store of the namespace of the job, the same way that
     `jobPlanner.poolID` reads the pool, and refuses a profile that does not
     exist or is in another namespace with `job.ErrInvalid`. It passes the
     ID to `job.NewDiscoverySpec`.
   - `job.DefaultedValues` (`pkg/job/job.go:372`) says that a request has no
     profile. For a discovery job the request gives the profile, so the
     function does not list `profile` as a default for it.
   Each check has a defense-in-depth comment that names the other checks.
   (lead-approved 2026-12-07)

No structure makes a path escape or a count above the limit impossible on the
runner, because the input is a repository that a principal names. So these
are guards, each with a removal test (see "Layers").

## Contract

Go (`pkg/job`):

```go
// NewDiscoverySpec returns the spec of a discovery job in namespace ns.
// It calls loc.Validate and returns its ErrInvalid, and it refuses an
// empty directory: a discovery job always names a directory.
// Errors: ErrInvalid (empty namespace, empty or bad location, empty
// directory, empty pool, empty profile).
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

`changeorder.Order` gets the NEW getter `DiscoveryJob`, which returns the ID of
the job that made it, or empty. `changeorder.Record` gets the NEW field
`DiscoveryJob`. The NEW constructor `changeorder.NewDiscoveryOrder` takes the
arguments of `changeorder.NewOrder`, the job ID, the unit paths and an `Edges`
value. `pkg/changeorder` does not import `pkg/job`: the job ID is a string.

Jobs API, `POST /api/dustpan/v1/namespaces/{namespace}/jobs`:

- Request: the field `kind` (`"unit"` or `"discovery"`, default `"unit"`). For
  `"discovery"`: `location` (with `directory`), `pool` and `profile` are
  required, and `unit` must be absent.
- Response: `201` with the job. The job shows `kind` and the effective step
  timeout in seconds.
- Errors: `400` with `job.invalid` for a bad body. A discovery job needs the
  action `namespace:start-run-all` (decision 2).

Change order API, the create route of the core,
`POST /api/dustpan/v1/namespaces/{namespace}/change-orders` (ADR 197 decision
5, ADR 210 paths):

- Request: the NEW field `discoveredUnits` takes the place of `units`. Each
  item names `path` (the Terragrunt unit path, relative to the directory) and
  `workspace` (the workspace name). The NEW field `edges` is a list of
  `{"from": "<path>", "to": "<path>"}`. A body with both `units` and
  `discoveredUnits` is refused. The body has no job ID field: a body that
  carries one is refused with 400. Only a discovery job token can send
  `discoveredUnits` or `edges`. Any other caller gets 400 with
  `changeorder.invalid`. A discovery job token that sends `units` with no
  `discoveredUnits` gets 400 with `changeorder.invalid`.
- Response: the answer of the core. Each item of `revision.units` also shows
  the NEW field `path`. `revision` shows the NEW field `edges` (`from` and
  `to` as unit IDs). The change order shows the NEW field `discoveryJob`.
- Errors: `400` with `changeorder.invalid` for an unknown workspace, a
  workspace that the starter cannot read, a unit of another namespace, more
  than 100 units or an edge list that `NewEdges` refuses. `403` only for a
  unit that the starter can read and cannot author.

Schema (SQLite and PostgreSQL), table `change_order_edges`:

| Column | SQLite | PostgreSQL |
| --- | --- | --- |
| `change_order_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `revision` | `INTEGER NOT NULL` | `integer NOT NULL` |
| `from_unit_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `to_unit_id` | `TEXT NOT NULL` | `text NOT NULL` |

Primary key `(change_order_id, revision, from_unit_id, to_unit_id)`. Foreign
key `change_order_id` to `change_orders` (`id`). The core keeps the units of a
revision in `change_order_units`, and has no table of revisions. The NEW
column `discovery_job_id` (nullable) on `change_orders`, with the NEW partial
unique index `change_orders_discovery_job_id_key` on `discovery_job_id`
`WHERE discovery_job_id IS NOT NULL` in both dialects. The NEW column `path`
(nullable) on `change_order_units`. The backup of the namespace holds the NEW
table and the NEW columns, as it holds the tables of the core.

Error code: `run.discovery-refused`, arguments `reason` (`too-many-units`,
`foreign-namespace`, `path-escape`), `count`, `limit`, `path`, `namespace`.

Error code: `changeorder.discovery-exists` (409), argument `job` (the
discovery job ID), for a second create of the change order of one discovery
job.

## Layers (defense in depth)

| Layer | Guard | Hostile test (removal test) | Denial entry |
| --- | --- | --- | --- |
| job spec constructor | `NewDiscoverySpec` calls `loc.Validate` (the directory check refuses an absolute path, a `..` part, a backslash, a path that is not clean, a hidden or control character) and refuses an empty directory, with `job.ErrInvalid`. | `TestNewDiscoverySpecRefusesBadDirectory` in `pkg/job/discovery_test.go`, table: `"../x"`, `"a/../../b"`, `"/etc"`, `"."`, `"a\\b"`, `"a\x00b"`, `"a\rb"`, `""`. Each case expects `job.ErrInvalid` and no spec. The test fails when the `Validate` call is removed. | The constructor writes no entry. The jobs API start writes the denied entry (next row). |
| jobs API start (input) | The start refuses, before the job exists, with 422 and `job.invalid`: a bad directory, an empty directory, a kind other than `unit` or `discovery`, a unit on a discovery start, no unit on a unit start, an empty pool, an empty profile, and a bad repository, ref, connection or revision. The namespace comes from the path and is checked by the route authorization. | `TestStartDiscoveryRefusesBadInput` calls the route with one case for each refusal, the constructor check stubbed to accept all. | One denied audit entry for each case: `TestStartDiscoveryBadDirectoryAudited` for the directory cases, `TestStartUnitJobWithoutUnitAudited` for a unit start with no unit, and `TestStartDiscoveryBadInputAudited` for the other cases. |
| runner executor | The executor calls `spec.Location.Validate` before it runs a step, and refuses a discovery spec with an empty directory. | `TestExecutorRefusesDiscoveryBadDirectory` in `pkg/runner/executor_test.go` sends a discovery spec with `"../x"`, `"/etc"`, `"a\x00b"` and `""` straight to the executor, with the server checks skipped. Each case runs no step. | The job ends `failed`, and the job audit entry names `job.invalid`. |
| launcher | The directory opens with `os.OpenRoot` on the source snapshot. A path that escapes, also through a symlink, is refused before a read. | `TestDiscoveryPathEscapeRefused` calls the launcher step with `../` and a symlink out of the snapshot. | The job ends `failed`, and the job audit entry names `run.discovery-refused`. |
| shim | More than 100 units, or a unit of another namespace, is refused before the attach. | `TestShimRefusesLimitAndForeignUnit` gives the shim 101 units and a unit of another namespace, with the attach stubbed to accept all. | The job audit entry names `run.discovery-refused`. |
| change order service | The attach checks of ADR 190 decision 3 (namespace, 1 to 100 units) and `NewEdges`. | `TestAttachRefusesForeignUnitAndCycle` calls the service with the shim skipped. | The audit entry of the refused attach. |
| jobs API | `namespace:start-run-all` on the namespace for the start and the cancel, `job:read` for the read. | `TestStartDiscoveryDeniedWithoutAction` calls the route with a principal that lacks the action. | The denied audit entry of the start. |
| jobs API (agent) | A discovery start by a principal of the kind agent is refused before the job exists. | `TestStartDiscoveryRefusesAgent` calls the route with an agent principal that holds the action through a stubbed grant. | The denied audit entry of the start. |
| token rule (agent) | A discovery token whose starter is an agent is refused before the next authorizer. The rule reads the kind of the starter from the stored job record, never from a value that the runner sends. | `TestDiscoveryTokenRefusesAgentStarter` calls the rule with the jobs API check skipped and the next authorizer stubbed to allow all. | The denied audit entry of the call. |
| change order service (agent) | The create keeps its refusal of an agent principal with `changeorder.ErrAgentDenied`. | `TestCreateRefusesAgentForDiscovery` calls the service with the jobs API and the token rule skipped. | The denied audit entry of the create. |
| token authentication | A call after the job end or after the token expiry fails with `identity.ErrJobTokenEnded` (401). | `TestDiscoveryTokenEndsWithJob` calls `jobtoken.Service.Authenticate` after the job end and after the expiry. | `jobtoken.Service.Authenticate` writes no audit entry. The authentication step of the change order route writes the denied entry of each call, without the token or its digest. `TestDiscoveryTokenEndedAudited` reads it. |
| token rule | The token is limited to the namespace and to the change order of its job: one create, attaches to that change order only. Each unit action is denied, also `unit:read-outputs`, `unit:read-secrets` and `unit:write`. The one-create check has a defense-in-depth comment that names the unique index. | `TestDiscoveryTokenLimit` calls the rule with a second create, an attach to another change order, and `unit:read-secrets`, `unit:read-outputs` and `unit:write` on a unit of the namespace, with the next authorizer stubbed to allow all. | The denied audit entry of each call. |
| store | The partial unique index on `discovery_job_id` allows one change order for each discovery job. The create writes the job ID in its own transaction. | `TestCreateOneOrderForEachDiscoveryJob` in the change order store conformance suite runs two parallel creates with the same discovery job ID, the token rule and the service skipped. | The refused create returns `changeorder.ErrDiscoveryOrderExists`, and the service writes the audit entry of the refused create. |
| change order service | `changeorder:author` of the starter on each unit, at the create and at each attach. A unit that the starter cannot read gets the answer of an unknown unit. | `TestAttachRefusesUnitStarterCannotAuthor` calls the service with the token rule skipped. | The denied audit entry names the unit. |
| change order handler (job ID) | A create body that carries a job ID field is refused with 400. | `TestCreateRefusesJobIDInBody` sends a body with the field `discoveryJob`, the service skipped. | The denied audit entry of the create. |
| change order service (job ID) | The input type has no job ID field, so the structure makes a job ID from the caller impossible. The service reads the stored job by the job ID of the principal, and refuses a job that does not exist, is not of the kind discovery, is not running, is in another namespace than the path, or already has a change order. A read error or an unknown kind is refused. | `TestServiceChecksJobOfToken` calls the service with the handler skipped, one case for each refusal, and gets `changeorder.ErrInvalid`. The removal test removes the check and sees each case pass. | One denied audit entry for each case. |
| change order handler (job of the token) | The handler reads the job kind from the stored job, found by the job ID of the token, never from a claim in the request. A read error or an unknown kind is refused with 400 and `changeorder.invalid`. | `TestCreateRefusesWhenJobOfTokenCannotBeRead` stubs the job read to return an error, and then an unknown kind, the service skipped. | One denied audit entry for each case. |
| change order handler (plain units) | A discovery job token that sends `units` with no `discoveredUnits` is refused with 400. | `TestCreateRefusesPlainUnitsFromDiscoveryToken` sends a plain `units` list with a discovery job token, the service skipped. | The denied audit entry of the create. |
| change order handler (discovery fields) | `discoveredUnits` or `edges` from a person, or from a token that is not a discovery job token, is refused with 400. | `TestCreateRefusesDiscoveryFieldsWithoutDiscoveryToken` sends both fields with a person session and with a unit job token, the service skipped. | The denied audit entry of the create. |
| change order service (plain units) | A discovery job token that sends `units` with no `discoveredUnits` is refused with `changeorder.ErrInvalid`. | `TestServiceRefusesPlainUnitsFromDiscoveryToken` calls the service with a discovery job token and a plain `units` list, the handler skipped. | The denied audit entry of the create. |
| jobs API (cancel and approve) | `job:cancel` does not cancel a discovery job, and `job:approve` does not apply to it. | `TestCancelDiscoveryNeedsStartRunAll` cancels with `job:cancel` and without `namespace:start-run-all`, and gets 403 with the job still running. `TestApproveRefusedForDiscoveryJob` approves a discovery job with `job:approve`, and the call is refused with the job state unchanged. | The denied audit entry of each call. |
| change order service (discovery fields) | The same refusal, with `changeorder.ErrInvalid`. | `TestServiceRefusesDiscoveryFieldsWithoutDiscoveryToken` calls the service with a person and with a unit job token, the handler skipped. | The denied audit entry of the create. |
| sandbox | The discovery step has the sandbox of every step: no state write. | `TestDiscoveryStepWritesNoState` runs a hook that tries a state write. | The denied audit entry of the state write. |

## Risks

- Terragrunt evaluates code of the repository. The sandbox of the step limits
  the effect. The server runs none of it.
- The change order core is not on main. This change cannot land before it.
