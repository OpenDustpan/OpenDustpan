## Context

Task 2.4 lacks a durable link from a final OpenTofu version to each
follower. Both stores publish unit state. In pkg/dustpan/triggers.go,
finalVersions.LastFinal reads it through the job store. No production
caller invokes Dispatcher.Upstream. In pkg/trigger/dispatcher.go, Upstream
can return nil overall while Outcome.Err holds a refusal joined with an
audit failure. A final recheck can also stop the loop after earlier starts.

Keep both automatic refusals in dispatcher.start and jobstarter.StartPlan.
No producer, worker, route, schema or permission changes in this draft.
The contracts below describe future work. Activation depends on the bound
service throughout task 2.4 and the transactional check in task 2.5.

## ADR check

ADR 267 decisions 9, 12, 13 and 20–21 limit this slice to plans for
applied versions within one namespace. Decision 12 says “For OpenTofu over
the state backend, any final state version counts.” Pulumi has a different
rule and stays outside this sender. ADR 369 decision 7 changes decision
14 of ADR 267. “The run-as principal must be a service principal.”
ADR 370 removes the namespace service fallback. ADR 362 requires stable
references. No conflict.

## Agent decisions for task 2.4

These are proposed implementation choices. No owner approval is implied.

### Commit the fact and freeze the audience

Use the workspace branches of publishUnitState in internal/store/sqlite
and internal/store/postgres (workspaces.go and unit_state.go). Commit one
event with the first publication of that final_version_id and the closure
of waiting jobs. Roll back all three on failure. Count an unlocked write
at writeFinalize, the new version in publishFencedState on forced release,
or the current version returned by FinalizeReleasedUnitState on actual
release. Under a lock, even a finalized upload is intermediate. A sequence
of writes yields only the released version. Apply the same rule to a
workstation, job, claim merge and workspace FinalizeRestore. Exclude a
no-op release, failed fence or claim, installation restore derivation,
Pulumi update end and any scan of pre-existing state.

Serialize final publication and membership edits on the source. Capture
the enabled applied followers by stable trigger, target and service IDs
and a fresh, never reused binding revision per save, including recreation.
This costs a bounded read on the write path (ADR 267 decision 20, default
50 followers, configurable). It prevents a later subscription or a change
away and back from inheriting work. A unit rename preserves its ID.
A missing service grants nothing. Store no grants or state payload.

Under the current namespace fence, claim the event as below, lock it, validate its scope,
source and version, insert pending rows from that immutable snapshot and
mark expanded in one transaction, even for zero followers. Retry an
uncommitted expansion from scratch. On conflict verify identical evidence
and preserve progress. Isolate corrupt evidence without following foreign
references. Keep the event and terminal keys through replay and job purge.
This costs storage until a safe retention boundary exists.

Follow ADR 145 decisions 7–12 on atomic append, scoped deduplication and
fencing. A notification cursor cannot acknowledge a plan or its denial.
See AWS Prescriptive Guidance, “Transactional outbox pattern”, Issues and
considerations, and Chris Richardson, “Pattern: Transactional outbox”,
Resulting context. A relay can repeat after commit. A callback can lose
the event on a crash. Polling durable rows adds latency but needs no broker.

### Claim one follower and decide once

Use the store clock, bounded batches and a conditional update of a due
pending row. Increment attempts and assign a unique claim with a 60 second
lease. An expired claim is reclaimable. Compare the live claim, pending
state and fence at every transition, including retries. A stale worker
writes nothing. Use SQLite immediate transactions and PostgreSQL row
locks in a consistent source, event, delivery order. Keep external work
outside locks. Repeat the checks below inside the transaction that decides
the outcome because authority and finality can change during any lookup.

1. Construct an unexported `delivery` only from validated scoped evidence.
   Check Applied.Validate (pkg/trigger/ports.go, ErrInvalid at
   pkg/trigger/trigger.go:35), trigger ID, event membership, namespace ID,
   source and target ownership and binding revision before using row data
   for protected lookups. A confirmed binding change refuses the old
   delivery with trigger.run-as-denied. Park unverifiable scope without
   an audit under a guessed identity. Reject disabled, moved, replaced or rebound
   triggers. Resolve the same enabled service ID and current reach and
   grants before reading settings or pools. Check the jobs pool and job
   gates. Recheck service authority, binding, claim and sharing rules at
   each output read. Preserve manual caller and saver checks separately.
2. Compare the exact last final ID before expansion, before dispatch and
   at commit. Keep ErrVersionMismatch (pkg/trigger/trigger.go:48) for
   direct stale Upstream calls. Use serialized publication order within the source, never
   lexical ID order or timestamps. When a proven newer final wins, mark
   older pending rows superseded with its ID, including leased rows and
   late expansion of old events. Invalidate those claims under the same
   lock. Never backfill or alter terminal rows. Missing or inconsistent
   evidence proves no successor. Leave pending on read failure.
3. Dispatch only this trigger through the job service. Reuse
   `trigger.UpstreamKey(triggerID, versionID)` unchanged on every attempt.
   It omits the source and pkg/job/service_start.go scopes it by subject.
   Require a matching namespace, source, version, trigger revision,
   target, service and plan request before accepting a replay. A collision
   or changed identity cannot adopt another job or mint an alternate key.
   Commit job, success audit and started with job ID together. On unknown
   commit read the durable result first. A committed result ends recovery.
4. For a definitive denial, one transaction records refused and exactly
   one denied StartAction in the trusted namespace for the target ID,
   trigger and version. Identify the verified service and configurer by
   stable reference where proven. Use system for an unresolved actor,
   without token metadata. Use trigger.run-as-denied for invalid service
   authority and runner.pool-required for an authorized missing pool.
   Never combine dispatcher.refuse with a second audit writer. If either
   write fails, roll back both and leave pending. No success fields.

The existing gap from LastFinal to StartPlan commit permits a newer
version, rebind or revocation after the last check. The current Starter
cannot enforce this transaction. Require serialization with those writes
or equivalent conditional evidence at job commit before enabling starts.
A plan committed first stands. A later revocation still blocks reads.

Use capped exponential delay (1, 2, 4 seconds doubling to 5 minutes)
for transient failures including expansion, dependency and audit errors.
After eight claims park pending with a safe code and no next attempt,
including expiry of the last lease. Resume only by explicit authorized
repair of the same evidence, subject to all checks and supersession.
This bounds load without fabricating a refusal. A manual fire is separate.

## Contract

Logical storage proposal for both dialects. IDs, outcomes and codes use
TEXT, counters and UTC epoch milliseconds use SQLite INTEGER or PostgreSQL
BIGINT. No exported port or API change here.

- `follows_event` has primary key (namespace_id, source_unit_id, version_id),
  a unique per-source BIGINT publication sequence (SQLite INTEGER), immutable audience (JSON text),
  expanded_at_ms nullable, claim_id and lease_until_ms nullable and retry fields below. Index unexpanded events
  by namespace and due time.
- `follows_delivery` references that event and adds trigger_id to its
  primary key. Store target_unit_id, service_id (nullable for unbound),
  binding_revision, outcome (pending, started, refused or superseded),
  nullable claim_id and lease_until_ms. Only started has job_id. Only
  superseded has newer_version_id. Index pending work by namespace and
  next_attempt_ms and by source for supersession.
- Both retain attempt_count, nullable next_attempt_ms and nullable
  last_error_code from a fixed catalog. Only unexpanded events or pending work has a lease or
  retry time. Clear transient errors on success. Never copy raw inputs,
  names, errors, state or tokens into diagnostics.

## Threat model and acceptance

Run each negative scenario on SQLite and PostgreSQL against otherwise
valid evidence. Control the store clock and pause competing transactions
at the checks. Remove each guard separately in a test overlay. Check
lookup counts as well as dispatch, audit and job counts. A stale claim
cannot even extend its lease. A bad namespace or source stops before
follower lookup. A known denial stops before pool or output lookup.
Use distinct canaries in IDs, labels, metadata and dependency errors.
Verify no disclosure in either direction. Keep scheduled, push and
manual paths independent of delivery retries.

## Diagrams

Today: `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` on main (from the route table and the handler body, route row internal/api/triggers/routes.go:93, handler internal/api/triggers/serve.go:123).

```mermaid
sequenceDiagram
participant C as Client
participant R as GET route
participant H as listTriggers
participant AZ as Authorizer
participant Fmanager as manager
C->>R: GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers
R->>AZ: no action (ScopeAuthorized)
R->>H: listTriggers
H->>Fmanager: List
H-->>C: answer
```

Proposed delivery after activation:

```mermaid
sequenceDiagram
participant P as final version write
participant E as Final event and audience
participant D as One delivery
participant J as job service
P->>E: commit together
E->>D: expand once per follower
D->>J: verify and commit plan with outcome
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/trigger/triggertest]
P2[pkg/outputshare/outputsharetest]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| reliability | 0 | extra plan jobs per duplicate version event | follows trigger fan-out |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`run-triggers`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.
