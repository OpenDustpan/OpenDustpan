---
version: 6
---

Issue: #1290.

## Why

**Persona: operator.** An Operator keeps an installation healthy. Staged files from a single upload and content blobs from a refused publish stay on the store today. The Operator needs a background sweep that removes them safely across all namespaces, also next to a restore.

The user path this change must make work:

1. **Server start.** The server starts. A schedule row of the installation starts the registry sweep each interval, with no upload needed.
2. **API.** The Operator reads the sweep counters and the last run time from the metrics endpoint (NEW: registry sweep series).
3. **Docs page.** The Operator reads the docs page to learn the 24-hour age, the reference rule, the hold times and the pause during maintenance mode.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The server is in maintenance mode and the Operator expects the sweep to run | The tool APIs answer 503 with Retry-After. The sweep makes no delete and resumes after maintenance ends. | `opendustpan status` |

Evidence for the claims above:

- Staged files expire after 24 hours only during a later stage in the same namespace, so a one-time upload keeps its files. Proof: Issue #1290: A staged file that no publish moved is deleted after 24 hours, but only when a later stage in the same namespace sweeps the staging directory.
- A refused publish leaves a copied content blob that nothing references. Proof: Issue #1290: A content blob that a refused publish copied is not referenced and is not deleted either (it is content-addressed, so another release may share it).
- The issue asks for a background sweep with a metric and a many-key conformance test. Proof: Issue #1290: Needed: a background sweep over all namespaces (staging by age, content blobs by reference), with a metric, and a conformance test with a blob store that lists many keys.
- The registry package and its upload route exist on main. Proof: Context pack main list: package pkg/registry and route POST /api/dustpan/v1/namespaces/{}/registry/uploads.

## What Changes

- A schedule of the installation, in the worker component, deletes each staged file that is older than 24 hours, in every namespace
- The sweep deletes each content blob older than 24 hours that no release row names. A blob that two releases share stays until no row names it
- The age is the modification time of the blob store, compared with the database clock. No staged row and no moved flag are added: main has no staged row, and a publish that ends deletes its staged files
- A new table, `registry_blob_holds`, orders a publish and a delete of the same content. A publish holds each content hash of its release from before the copy until the release is stored (at most 30 minutes). A delete holds the hash until the blob store reports the delete (at most 1 hour). A live hold of one kind refuses the other
- A publish that meets a delete waits up to 5 seconds, and then answers 503 `registry.publish-busy` with `Retry-After`. It keeps the staged files, so the client sends the same request again
- Each delete appends its audit entry in the transaction that allows it, before the blob store deletes the blob
- The sweep has its own housekeeping principal, role and action, so each permission is a stored grant
- The sweep holds a blob delete lease for each delete. It deletes nothing while a backup or a restore runs, and nothing in maintenance mode
- The sweep resumes after a takeover, and each delete checks the claim of the run in its transaction
- The deletion of staged files at the start of an upload goes away: it wrote no record and used the clock of the instance
- A metric shows staged deletes, content deletes and the last run time of the installation
- The registry limits document shows the age in effect

Out of scope:

- Publish, signature and checksum checks of registry releases
- The copy of registry release files in a backup and a restore (main does it)
- Curated upstream rules
- Console pages for the sweep
- A runner pool purpose for sweeps
- A metric label for each namespace

Depends on: nothing. The two changes that this section named before are on main: a release stores its h1 hash, and a backup copies the files of the registry releases (`internal/store/blobrefs`).

## Usability

Where the path still costs the person time or surprises them:

- The Operator sees counters and a last run time. The docs page says how to find why a file remains.
- A fixed 24-hour age can surprise a team that uploads before a weekend publish. The docs page states the age and the hold times.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The registry package exists with its tests (`pkg/registry/registry_test.go:57 (TestAddressValidate)`)
- The registry upload route POST /api/dustpan/v1/namespaces/{namespace}/registry/uploads exists (`internal/api/registry/routes.go:78 (buildRoutes)`)
- The registry error code registry.not-staged exists (`internal/errcode/catalog_registry.go:27 (RegistryNotStaged)`)
- A sweep of unreferenced blobs exists for stack updates and is a model for the test (`pkg/stack/updates_test.go:1877 (TestSweepDeletesUnreferencedBlobs)`)
- Components start background work by component (`pkg/dustpan/components_internal_test.go:73 (TestStartBackgroundByComponent)`)
- The sweep of job artifacts is the model of a scheduled sweep with a principal, a cursor, an audit entry and a step output (`pkg/job/artifactsweep.go`)
- A blob delete lease orders each blob delete and a restore (`pkg/backup/blobguard`), and a restore waits until no lease is live before it checks the named blobs (`pkg/backup/restore_steps.go`, `waitForBlobDeletes`)
- `blob.SweepNow` refuses a sweep when the clock of the instance and the clock of the database differ by more than 2 minutes (`pkg/blob/attempt.go`)
- An installation sweep route POST /api/dustpan/v1/deleted-units/sweep exists for deleted units (`internal/api/server/deleted.go:30 (deletedSweepPath)`)

## Owner decisions that apply

The project owner decided this on 23 Nov 2026. The decision binds this change. The quote is as written.

- **Owner decision, 23 Nov 2026 (ADR 396, replaces the 13 Nov 2026 answer P14)**. The owner said: "Sweeps must run on the user's own runners as we most recently re-designed it." A sweep runs on a runner pool of the team. The pool has the sweep purpose. The host identity of the pool has no write access. ADR 164 decisions 1 and 5 and ADR 343 decisions 3 to 5 say so. The server has no installation sweep pool. The pool management API accepts the sweep purpose on a pool of a namespace. It applies the same rules as for any other purpose. This change names no pool: the sweep is a server task of the installation, in the worker component.

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 72: Scale out on one database with durable operations** (not owner-tagged).

- Decisions that apply: 1 (extended), 3 (current), 5 (extended).
- Changed by: ADR 73 changes decision 7; ADR 75 extends decision 10; ADR 103 changes decision 6; ADR 126 changes decision 6; ADR 151 extends decision 5; ADR 166 extends decision 1; ADR 240 extends decision 6; ADR 249 extends decision 11; ADR 280 extends; ADR 298 extends. Chain to the end: ADR 73, ADR 75, ADR 103, ADR 126, ADR 151, ADR 166, ADR 240, ADR 249, ADR 280, ADR 298, ADR 322, ADR 110, ADR 128, ADR 138, ADR 141, ADR 142, ADR 146, ADR 148, ADR 190, ADR 212, ADR 213, ADR 222, ADR 224, ADR 225, ADR 227, ADR 299, ADR 129, ADR 154, ADR 210, ADR 217, ADR 220, ADR 286, ADR 297, ADR 354, ADR 281, ADR 302, ADR 337, ADR 325, ADR 326, ADR 362.
- Current rule: this ADR, with ADR 73, 75, 103, 126, 151, 166, 240, 249, 280, 298.
- Quote: "A port for durable operations, with our own adapter. A tool-neutral package in `pkg` defines a port for durable operations: operations with a start key, explicit steps, a claim, retry with backoff, cancel and schedules."
- Quote: "A schedule is a row. A periodic job that needs one runner per installation is a schedule row with `next_run_at`. One conditional `UPDATE` claims a due row and moves `next_run_at` forward."
- Quote: "Control tables stay outside the restore swap."
- Effect: The sweep is a schedule row that starts a durable run with a claim and a fencing token. A backup leaves the hold table and the cursor out, and a restore empties them, so a restore never brings back an old hold.
- Conflict: none.

**ADR 322: No migrations or compatibility code before the first tag** (owner-tagged: decision 1).

- Decisions that apply: 1 (changed).
- Changed by: ADR 325 changes decision 1; ADR 325 changes decision 5; ADR 325 changes decision 6; ADR 326 extends decision 1; ADR 362 changes decision 5. Chain to the end: ADR 325, ADR 326, ADR 362, ADR 363.
- Current rule: this ADR, with ADR 325, 326, 362.
- Quote: "One baseline for each dialect until the first tag (owner). Each dialect keeps one numbered migration file, the baseline `pkg/store/<dialect>/migrations/<NNNN>_baseline.sql`." The files are in `internal/store/<dialect>/migrations/` now (ADR 272).
- Effect: New tables and columns edit each baseline in place. No numbered migration is added. Later ADRs in the chain (325, 362) change decisions 1, 5 and 6; this change touches only the in-place edit, which they keep until the first tag.
- Conflict: none.

**ADR 286: Self-service, failover and promotion: three renames** (not owner-tagged).

- Decisions that apply: 7 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The registry service copies a staged file to its content key in a function `promote`. The glossary entry **Staged file** says that a publish "moves" it. The function takes that word."
- Effect: Text and code say that a publish moves a staged file.
- Conflict: none.

**ADR 370, 394 and 433: Housekeeping principals** (owner-tagged: ADR 394 decision 2).

- Decisions that apply: ADR 370 decision 2 (current), ADR 394 decision 2 (current), ADR 433 decision 1 (current).
- Quote (ADR 394): "Each sweep has its own narrow action (owner, 2026-11-22)." and "Six new actions in the `server` family"
- Effect: The sweep runs as `housekeeping:registry-sweep`. Its role holds only the action `server:sweep-registry` and is granted on `@server`, as the role of the sweep of job artifacts is. That sweep deletes blobs of each namespace too.
- Conflict: none.

**ADR 396: Sweeps run on the team's own runners, and the CLI does not audit its own usage errors** (owner-tagged: decision 1).

- Decisions that apply: 1 (current).
- Changed by: none. ADR 396 changes ADR 164 decision 5 and extends ADR 343 decision 3.
- Current rule: this ADR.
- Quote: "A sweep runs on a runner pool of the team that has the sweep purpose." and "The pool management API accepts the sweep purpose on a pool of a namespace. It applies the same rules as for any other purpose."
- Effect: None for the design. The change names no pool.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- How does the sweep run across namespaces without a later upload? ADR 72 decisions 1 and 3: a schedule row with next_run_at and a claimed durable run. A missed tick runs once.
- Where does the sweep run, and does it need a runner pool? Owner decision, 23 Nov 2026 (ADR 396): a sweep of a team runs on a runner pool of the team. This change names no pool and uses no runner pool. The sweep is a server task of the installation, in the worker component.
- Is the staged age 24 hours fixed or a setting? Fixed 24 hours in code, as the issue states. No setting is added.
- Does the sweep need a schema migration? ADR 322 decision 1: edit the baseline in place. No numbered migration.
- Do the holds survive a restore? No. A backup leaves them out and a restore empties them. A publish from before the restore then stores no release (fail closed). A delete from before the restore holds a blob delete lease, and the restore waits for the lease.
- Which clock measures age? The modification time that the blob store gives, compared with the database clock. A sweep deletes nothing when the two server clocks differ by more than 2 minutes. A blob with no modification time stays.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.

Updated on 21 December 2026 to match main. The mark table, the content-key rows and the staged rows of the first draft became one hold table, because main has no staged row and already has the blob delete lease and the housekeeping principals.
