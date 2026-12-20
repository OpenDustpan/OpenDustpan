---
version: 1
---

Issue: #2220.

## Why

**Persona: operator of an installation.** The operator runs runner jobs for months. Each job writes plan and log blobs. The schedule `job.artifact-sweep` deletes the blobs that no row names. The operator expects that each orphan blob goes after the grace period, and that the blob store does not grow with blobs that no job can read.

Two cases kept orphan blobs for good:

1. **The cap of each pass.** One pass reads at most 10 pages of 200 jobs, newest first, and the next run starts again from the newest job. When more than 2,000 jobs match a pass, the older jobs are never swept.
2. **Jobs that ended before the first run of the sweep.** The second pass reads only the jobs whose state changed in the last 25 hours. A job that ended earlier is in no pass.

Evidence: `pkg/job/artifactsweep.go` on main: `maxArtifactSweepPages = 10`, `artifactSweepBatch = 200`, and `run` lists two filters, the live states and `StateChangedAfter: now.Add(-ArtifactSweepWindow)`. Each run builds its filters with `After: ""`.

## What Changes

- The sweep gets a third pass, the walk: all jobs, newest first, at most 10 pages of 200 in one run. The walk starts after the place that the walk of the run before stored, and stores the ID of the last job that it read. When it reaches the oldest job, it stores no place, so the next walk starts at the newest job.
- The port `job.ArtifactKeyStore` gets two methods, `ArtifactSweepCursor` and `SetArtifactSweepCursor`. SQLite and PostgreSQL keep the place in a one-row table `job_artifact_sweep_cursor`. The methods go on the existing port, not a new one, so the SDK surface gets no new type that pkg/dustpan cannot reach. The store refuses a place that is not a job ID, and reads a stored value that is not a job ID as `job.ErrDamaged`. The sweep starts the walk at the newest job for a damaged place and records the reason.
- The step output of each run gives `walkFrom`, `walkNext` and `walkRestarted`. The audit entry of a run that swept names the two places.
- A backup leaves the table out and a restore empties it: the place is a hint, not state.
- The docs page `docs/reference/write-attempts.md` describes the walk.

Fix boundary: the artifact sweep, its port and the two SQL adapters. The first two passes, the grace period and the delete rules do not change.

Upgrade path: none. No tag shipped the sweep without the walk.

## ADR check

- ADR 322, "Until the first tag, each dialect has one migration file, the baseline": the table goes into the baseline of each dialect. Not owner-tagged. No conflict.
- CLAUDE.md "No magic", "Each automatic action writes a record of who or what did it and why": the step output and the audit entry name the places of the walk. No conflict.
- No ADR sets the passes of the artifact sweep (`rg -n "artifact-sweep|artifact sweep" docs/adr` gives no decision line about passes).

## Check

- An internal test lists 4,003 jobs over four runs. Each walk reads at most 2,000 jobs, starts at the place of the run before, and the third walk stores no place.
- A hostile table gives the walk a place that is not a job ID. The walk starts at the newest job and gives the reason.
- The conformance suite of `job.ArtifactKeyStore` runs on the memory store, SQLite and PostgreSQL: read back, refusal of a bad place, a damaged row, the walk from a stored place and a damaged place.

## Open questions

none

- Must the cursor carry a claim, so that two instances do not move it back? No. One tick of the schedule runs on one instance. A place that moves back makes the walk sweep some jobs again, which deletes nothing more.
- Can the job of the stored place be removed? Yes, by retention. The list then reads an empty page, the walk ends and the next walk starts at the newest job. The jobs after the removed one wait for a later cycle of the walk; the docs page says so.
- Why not sweep the blobs of a job when its retention purges its rows? That covers only purged jobs, not a job that the cap skipped and that stays. The walk covers both cases.
