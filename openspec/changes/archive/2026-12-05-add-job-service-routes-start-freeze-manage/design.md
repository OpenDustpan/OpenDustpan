## Context

Job start and other mutating job actions must stop while a namespace freeze is active. Freeze needs create, end, and list routes. Break-glass start during a freeze needs the namespace break-freeze action with a reason.

## Decisions

1. **Freeze as namespace record keyed by stable ID.** Freeze is stored per namespace ID with creator subject ID, reason of 1 to 500 characters, start time, and end record. Job start and dispatch read the active freeze with the namespace row locked FOR SHARE by the dispatch and FOR NO KEY UPDATE by the freeze create on PostgreSQL (SQLite has one writer, so its transactions already serialize), so a freeze made between check and dispatch still stops the start on both stores.
2. **Single active freeze per namespace.** Only one active freeze exists per namespace, enforced by a unique partial index on namespace ID where ends_at_ms is 0 (an open freeze) in the baseline of each dialect. A second create is refused with 409, and an end with no active freeze is refused with 404.
3. **Two action families.** `namespace:manage-freezes` is FamilyData: a grant on a namespace gives it, and the built-in `admin` role holds it through FamilyData (no other built-in namespace role manages jobs or gates, so no other role gets it). `namespace:break-freeze` is FamilyOperator (the families differ, as the decision of the job-gates ADR requires). Consequence: `givenOn` gives a non-data action only through a grant on the installation, so a break-glass start needs a grant on @server; the authorizer still checks the action on the namespace of the job. A namespace grant of a role with break-freeze does not give it. This is the stricter reading and fails closed. A namespace-scoped break-glass would need a new family and an ADR: out of scope. `RoleInstallationOperator` and `RoleSiteAdministrator` take FamilyOperator by family, so the operator role excludes break-freeze (as `siteOnlyActions` does for the administration family): no principal holds it by default, and a person grants the new installation-scoped built-in role `freeze-breaker`, which holds break-freeze only.
4. **The list read is bounded.** `FreezeStore.ListFreezes` takes a limit and a cursor, so a read of the freeze list never returns an unbounded set. The list route passes its page size and page token to that port call and does not page in memory. A request with no limit gets the default page size, and a limit above the maximum is refused with 400.
5. **A freeze row with an empty ID fails closed.** A freeze row with an empty ID is a corrupt row. The store, the freeze gate and the list route each refuse it with an error and never treat it as no freeze or as an end of the list. A job start does not go on when it meets such a row. Each layer has its own test.
6. **Every freeze refusal has a denial audit entry.** No refusal exists without its entry. There is no exception. The entry names the refused action, the freeze ID when one is known, and the reason of the refusal. Where the entry is written depends on where the refusal happens:
   - The store checks the active freeze under lock in job start and in phase dispatch. A refusal in that check rolls back the store transaction, so the transaction holds no entry. The service then writes the denial entry in its own fenced write right after the refusal. This is the same pattern as a refusal in a gate. If that write fails, the refusal stands and the error says that the refusal has no record. The route then records the refusal through the shared denial limiter, as for every repeatable caller refusal (owner, 2026-12-05).
   - A refusal in a gate before the store transaction (for example a `checkFreeze` refusal in dispatch or in the reconcile loop) writes its denial entry in its own fenced write right after the refusal. The refusal stands if that write fails: the service logs the write failure and never turns it into an allow (fail closed). This is the same pattern as the denial entry of a refused passkey rotation in the change keep-two-working-break-glass.
   - Every fail-closed dispatch refusal writes an entry with its reason, not only `ErrFrozen`: each error that `checkFreeze` returns (no freeze store, a failed read of the active freeze, a read that exceeds its bound) refuses the dispatch and writes its entry.
   - Reconcile writes one denial entry for each refused queued job in each pass. There is no dedupe: a job that a freeze refuses in ten passes has ten entries. This is deliberate, because each pass is a separate refusal that a person can audit.
   - A refused page token on the freeze list route writes a denial entry with the action `namespace:read`.

## Structure

Unexported freeze gate type with constructor NewFreezeGate that loads the active freeze for the namespace ID in the start transaction; only the constructor builds the gate, and job start calls Allow before dispatch.

## Risks

- A caller bypasses the route and calls job start directly during a freeze.
- Two ends of one freeze interleave and leave the freeze state unclear.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| API authorization and input check | Route requires the namespace freeze manage action on the namespace for create and end, and the namespace read action on the namespace for list. Reason longer than 500 characters or empty is refused with 400. | Call create and end with a principal that holds no grant and check that each route answers 403 and changes nothing. Call list with a principal that holds no read grant and check that it answers 404, the same answer as for an unknown namespace. Send a reason of 501 characters and an empty reason and check that create answers 400. |
| Service guard | Job start and dispatch service checks the active freeze under lock in the same transaction as dispatch and refuses start and phase dispatch while a freeze is active and writes a denial entry for each refusal (in its own fenced write right after the refusal, also for a refusal in the store transaction, because that transaction rolls back; a failed entry write never allows the dispatch) (a cancel is not refused: a freeze stops only work that OpenDustpan starts) unless the caller holds namespace break-freeze on the namespace with a reason of 1 to 500 characters in the breakFreezeReason field. | Start a job during an active freeze with and without break-freeze, cancel a job during a freeze, and create a freeze between check and dispatch, and check that only the break-freeze caller starts. Make the entry write fail and check that the dispatch stays refused. Run two reconcile passes over one refused queued job and check two entries. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
admin->>server: POST freezes with reason
server->>store: store active freeze
starter->>server: POST jobs
server->>store: lock freeze row and dispatch
server-->>starter: 409 job.frozen or job
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/job]
P2[internal/api/jobs]
```

New imports of this change (each one allowed by the module rules):

- none: `internal/api/jobs` already imports `pkg/job`

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> NoFreezeNEW
NoFreezeNEW --> ActiveFreezeNEW: create freeze
ActiveFreezeNEW --> EndedFreezeNEW: end freeze
EndedFreezeNEW --> ActiveFreezeNEW: create freeze
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| correctness | 400 | status code | freeze create with reason longer than 500 characters |
| correctness | 409 | status code | second freeze create during active freeze |
| reliability | 0 starts without break-freeze | jobs | job start refused during active freeze |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph B1[client to API]
A1[caller with access token] --> R1[freeze and job routes]
end
subgraph B2[server to store]
R1 --> S1[(freeze and job tables)]
end
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| client to API | S | A caller without the freeze action creates or ends a freeze, or starts a job during a freeze | authorize at point of use | Route checks freeze manage, break-freeze, and read actions at the point of use | Replay create and end as a caller with no grant and check 403 with no state change, replay list as a caller without read and check 404 as for an unknown namespace, and replay a start without break-freeze during a freeze and check 409 with code job.frozen and no state change |
| client to API | S | A caller without the freeze action creates or ends a freeze, or starts a job during a freeze | boundary check | Reason length 1 to 500 checked at the boundary; overlong or empty input refused with 400 | Send 501-character and empty reasons to create and break-glass start and check 400 with no write |
| client to API | S | A caller without the freeze action creates or ends a freeze, or starts a job during a freeze | encode or contain | Reason is stored as text and returned as JSON text with encoding at render, never run | Store HTML and script text in a reason and check the list read returns it encoded with no execution |
| client to API | S | A caller without the freeze action creates or ends a freeze, or starts a job during a freeze | limit | Reason capped at 500 characters and list capped by page limit | Send a 1 MB reason and a list with a large limit and check 400 and capped pages |
| client to API | S | A caller without the freeze action creates or ends a freeze, or starts a job during a freeze | fail closed | Second create refused with 409 and unknown end refused with 404 | Create twice and end with none active and check status codes and unchanged state |
| server to store | T | A freeze write races a job start or a second freeze write and leaves two active freezes or a missed guard | boundary check | Freeze ID and namespace ID validated against allowlist of known namespaces at the boundary; unknown namespace refused with 404 | Send create and list with unknown and malformed namespace IDs and check 404 with no write |
| server to store | T | A freeze write races a job start or a second freeze write and leaves two active freezes or a missed guard | authorize at point of use | Freeze read and job dispatch run in one transaction with a locked read so a freeze made between check and dispatch still refuses start | Insert a freeze between the guard read and dispatch in a test double and check that start is refused |
| server to store | T | A freeze write races a job start or a second freeze write and leaves two active freezes or a missed guard | encode or contain | Freeze rows bound to namespace ID by placeholder query; no string-built SQL | Send a namespace ID with SQL text and check it matches no row and changes nothing |
| server to store | T | A freeze write races a job start or a second freeze write and leaves two active freezes or a missed guard | limit | Single active freeze per namespace ID enforced by a unique partial index with bounded retry on conflict | Insert two concurrent creates and check that one gets 409 and only one active row remains |
| server to store | T | A freeze write races a job start or a second freeze write and leaves two active freezes or a missed guard | fail closed | Race loser fails closed with 409 and dispatch loser fails closed with 409 and code job.frozen | Race two creates and race a start with a concurrent freeze and check one 409 for the second create, one 409 with code job.frozen for the start, and a single active freeze |

## Contract

The port `FreezeStore` stays as on main (`pkg/job/gate.go`). This change adds the sentinels and the guard in NEW `pkg/job/freeze.go`. `StartDenier` is a one-method port that is on main in `pkg/job/store.go`, beside `Store` (read only): `job.Store` is at the interfacebloat limit of 8 methods, so the denial write is a separate port, as `FinalVersionReader` is.

```go
// ErrFreezeActive is returned by the guard when an active freeze of the
// namespace exists and a second one is created.
var ErrFreezeActive = errors.New("an active freeze exists")

// ErrNoActiveFreeze is returned when an end names a namespace that has no
// active freeze.
var ErrNoActiveFreeze = errors.New("no active freeze")

// StartDenier records a start that the server refused. Each SQL store adapter
// implements it beside Store and runs its cases in package jobtest. For a
// Store that does not implement it, the service still refuses the start, and
// its error says that no denial entry exists.
type StartDenier interface {
	// DenyStart appends e, the entry of a start that the server refused, in
	// one fenced transaction. It changes nothing else. It returns
	// namespace.ErrFenced for a stale fence, and ErrInvalid for an entry
	// whose outcome is not denied, or that fails audit.Entry.Validate, or
	// that names another namespace than the fence. An error stores nothing.
	DenyStart(ctx context.Context, fence namespace.Fence, e audit.Entry) error
}

// CheckReason returns ErrInvalid for a reason of fewer than 1 or more than
// 500 characters.
func CheckReason(reason string) error
```

The routes are in `internal/api/jobs/routes.go` and NEW `internal/api/jobs/freeze.go`. The existing `jobs.Config` in `internal/api/jobs/jobs.go` gets two fields: `Freezes job.FreezeStore` (nil serves no freeze route) and `Now func() time.Time` (nil means time.Now). The two literals of `jobs.Config` (the import alias `jobsapi` in `e2e/coverage_jobs.go` names the same type) outside test files set them: `pkg/dustpan/jobs.go` (the server) and `e2e/coverage_jobs.go` (the route coverage; its `jobAllowEntries` gets the three NEW freeze routes, and its literal sets `Freezes` to a non-nil value, because internal/api/jobs/routes.go registers no freeze route for a nil `Freezes`). One way to configure the handler stays: no option function and no type assertion on the handler. The store keeps one open freeze for each namespace with a unique partial index on `job_freezes` where `ends_at_ms = 0`.

**freeze**

- Invariant: One active freeze at most per namespace ID
- Invariant: Reason holds 1 to 500 characters
- Invariant: Creator and actor are stored as stable principal subject IDs, not names
- Invariant: End records end time and actor subject
- `Create freeze`: pre: No active freeze for the namespace ID; Reason holds 1 to 500 characters. Post: Active freeze stored for the namespace ID with creator subject, reason, and time.
- `End active freeze`: pre: Active freeze exists for the namespace ID. Post: Active freeze marked ended with end time and actor subject.
- `Refuse job start during freeze`: pre: Active freeze read under lock in the same transaction as dispatch. Post: Job start refused during active freeze without break-freeze, with a denial audit entry for the refusal; Break-glass start recorded with reason and starter subject.
- `Refuse dispatch fail closed`: pre: A gate before the store transaction refuses the dispatch (`ErrFrozen` or any other error of `checkFreeze`). Post: Dispatch refused; a denial entry with the reason is written in its own fenced write; the refusal stands if that write fails.
- `List freezes`: pre: Namespace exists. Post: Active freeze and ended freezes returned in time order with reason, creator subject, and times.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Create freeze | Two creates race on one namespace | Retry returns 409 for the loser; keep the first freeze | One active freeze |
| Job start | Freeze created between check and dispatch | Start is refused; starter lists freezes and retries after end | No job started |
| End freeze | Two ends race on one freeze | Second end returns 404; no change | One ended freeze |
