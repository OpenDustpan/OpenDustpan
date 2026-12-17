---
version: 4
---

## Why

**Persona: namespace administrator.** A namespace administrator lets a sweep read the cloud scopes of a sweep target, on a runner pool of the namespace with the sweep purpose. Main already checks the sweep claim, the report header and the report bounds at intake. Four gaps stay: two bounds have no test, an unknown report version has no intake test, the intake starts the blob write before it reads the header, and the intake does not check the pool of the claim again. No guide tells a runner administrator the report bounds and refusals, and no e2e step sends a sweep report.

The user path this change must make work:

1. **API.** A runner claims a sweep through the runner protocol under /runner/v1, using its runner key (poll, then PUT /runner/v1/session/sweep-report).
2. **Docs page.** Follow the NEW guide docs/guides/runners.md to pick a sweep pool of the namespace and read the report bounds and refusals.
3. **E2e.** Claim a sweep with a runner key, send a header with a scope outside the target, and expect the refusal and a failed sweep.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A report header lists a scope or a region outside the target, has a wrong format or an unknown version. | The server answers 400 with the code invalid. The sweep ends failed and closes no finding. | `GET /api/dustpan/v1/namespaces/{namespace}/runner-pools` |
| A report is over the byte, record or line bound. | The server answers 413 with the code invalid. The sweep ends failed. Narrow the regions and start again. | `GET /api/dustpan/v1/namespaces/{namespace}/runner-pools` |
| A record is over the tag bounds, or a header is over the scope bound. | The server answers 400 with the code invalid. The sweep ends failed. | `GET /api/dustpan/v1/namespaces/{namespace}/runner-pools` |
| The pool of the claim is no longer a pool of the namespace with the sweep purpose. | The server answers 409 with the code claim-lost, as for an expired claim. The sweep ends failed and the server writes an audit entry. | `GET /api/dustpan/v1/namespaces/{namespace}/runner-pools` |

Evidence for the claims above:

- The sweep report route exists on main. Proof: internal/api/runnerapi/routes.go:126 PUT protocol.PathSessionSweepReport
- The intake maps a refused header to 400 invalid and a bound to 413 invalid. Proof: internal/api/runnerapi/errors.go:307 and :352
- The intake starts the blob write before the header is read. Proof: pkg/dustpan/sweep_report.go:396 (func sweepReportStore.write)

## What Changes

- Add the missing tests: a tag key over 128 bytes, a tag value over 256 bytes, and an unknown version sent through the intake (the sweep fails and one audit entry is written).
- Read and check the report header before the intake starts the blob write, so a bad header creates no blob.
- Check the pool of the claim again at intake: a pool of the namespace with the sweep purpose.
- Add the sweep claim and report round trips to internal/servertest.
- Add the NEW e2e test e2e/sweep_claim_test.go.
- Add the NEW guide docs/guides/runners.md.

Out of scope:

- The source filter. ADR 135 decision 6 makes it a rule of the source.fetch operation: it says which submodules and Git LFS objects a snapshot holds, and failOnDenied fails the fetch. It is not a list of allowed repositories, so no check at job create applies. ADR 135 decisions 1 and 6 put the hash of the filter in the snapshot key, so a changed filter makes a new snapshot, and no check at claim applies. No code on main starts a source.fetch operation yet. The fetch path that reads the stored filter is tracked in #1994.
- Sweep target create, sweep start with namespace:start-sweep, the busy target and the pool rule at target create (160-165-sweep-targets-lifecycle).
- Findings triage and the schedule worker (160-165 items).

Issue: #4099

Depends on: none. 130-138-runner-pools-management, 130-138-runner-protocol-claims and 130-138-launcher-steps-execution are archived.

## Usability

Where the path still costs the person time or surprises them:

- A refused header answers 400 invalid and does not name the scope. The audit entry names the class of the refusal only, so a hostile report cannot write its bytes into the audit log.
- A runner administrator learns the report bounds only from the guide and the runner API reference, so the guide lists each bound.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The intake parses the header: format, version and scope count. (`internal/unmanaged/report.go:85 (func ParseHeader)`)
- The intake checks that the header is a subset of the target. (`internal/unmanaged/report.go:186 (func CheckHeaderScopes)`)
- The intake enforces the tag count and the tag key and value bounds. (`internal/unmanaged/report.go:327 (func checkTags)`)
- The intake enforces the byte, line and record bounds. (`pkg/dustpan/sweep_report.go:524 (func reportParser.next)`, `pkg/dustpan/sweep_report.go:591`)
- The intake checks the live claim before it writes a byte. (`pkg/dustpan/sweep_report.go:273 (func checkLiveClaim)`)
- A refused report fails the sweep and writes an audit entry. (`pkg/dustpan/sweep_report.go:706 (func sweepReportStore.failSweep)`)
- The claim refuses a pool of another namespace or without the sweep purpose. (`pkg/runner/sweep_claimer.go:230 (func CheckSweepClaim)`)
- The store refuses a target pool of another namespace or without the sweep purpose. (`internal/unmanaged/unmanagedtest/scans.go:953 (func testSweepStorePool)`)
- The runner API reference documents the sweep claim, the report route, its refusals and the bounds. (`docs/reference/runner-api.md:425`)

Tests on main that this change keeps and does not add again: TestParseHeader, TestCheckHeaderScopes, TestSweepReportReader (bytes, records, line, tag count, scope count), TestSweepReportHandlerChecks (declared size), TestCheckSweepClaim, TestSweepClaimRefusalIsRecorded, TestSweepClaimFlow, and in pkg/dustpan the cases runExpiredClaim, runCutStream, runOversizedReport and runStoredReportEncrypted.

## Owner decisions that apply

- **Owner decision, 23 Nov 2026 (ADR 396, replaces the 13 Nov 2026 answer P14)**: sweeps run on the user's own runners. The owner answered: "Sweeps must run on the user's own runners as we most recently re-designed it." A sweep runs on a runner pool of the namespace that has the sweep purpose. The host identity of the pool has no write access. No installation sweep pool exists.

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 135: The source pipeline: snapshots of git packs** (owner-tagged: decisions 1 and 6).

- Decisions that apply: 1 (current), 6 (current, named source filter by ADR 226 decision 9).
- Changed by: ADR 199 extends decision 1; ADR 213 extends decision 6; ADR 220 changes decision 9; ADR 222 changes decision 6; ADR 226 changes decision 6.
- Current rule: this ADR, with ADR 199, 213, 220, 222, 226.
- Quote: "The key of a snapshot is the namespace, the forge connection, the repository, the commit and the hash of the source policy (`source.SnapshotKey`)."
- Quote: "`failOnDenied` fails the `source.fetch` operation when the commit has a submodule or a pointer that the policy does not allow."
- Effect: The source filter is a rule of the fetch, and its hash is in the snapshot key. This change adds no source check at job create or at claim.
- Conflict: none.

**ADR 164: Cloud sweeps on the team's runner, with the runner's read-only identity** (not owner-tagged).

- Decisions that apply: 11 (current), 13 (current).
- Changed by: ADR 166 changes decisions 14, 15 and 19; ADR 210 changes; ADR 343 changes decision 5; ADR 343 extends decision 9. Chain to the end: ADR 166, ADR 210, ADR 343, ADR 286, ADR 247.
- Current rule: this ADR, with ADR 166, 210, 343.
- Quote: "Bounds. A report is at most 1 GiB and 5,000,000 records. A line is at most 64 KiB. A record has at most 50 tags, with a key of at most 128 bytes and a value of at most 256 bytes. A header has at most 1,000 scopes."
- Quote: "- **The header is a subset of the target.** Each scope of the header must be a scope of the target, with only regions of the target when the target lists regions."
- Effect: Enforces the bounds and the header subset at report intake.
- Conflict: none.

**ADR 343: Runner work: tool imports, sweeps and the runner repository** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Sweeps run on a runner (owner, 2026-11-07). ADR 164 decision 1 stays."
- Effect: A sweep runs only on a runner.
- Conflict: none.

**ADR 396: Sweeps run on the team's own runners, and the CLI does not audit its own usage errors** (owner-tagged: decision 1).

- Decisions that apply: 1 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR, with ADR 164, 343.
- Quote: "A sweep runs on a runner pool of the team that has the sweep purpose. The host identity of the pool has no write access."
- Effect: A sweep target names a pool of the namespace with the sweep purpose. The server refuses a pool without that purpose. No installation sweep pool exists.
- Conflict: none. ADR 396 changes ADR 164 decision 5. It extends ADR 343 decision 3.

## Open questions

none

Questions considered and answered:

- What does the source filter protect, and is it checked at job create? ADR 135 decision 6: the filter says which submodules and Git LFS objects the source.fetch operation gets, and failOnDenied fails that operation. It is not a list of repositories. No ADR asks for a check at job create, so this change has none.
- Where is the filter recorded for a later check? ADR 135 decisions 1 and 6: the hash of the filter is part of the snapshot key, and a change of the filter makes a new snapshot key. No ADR asks for a check at claim, so this change has none.
- Which pool may run a sweep? Owner decision, 23 Nov 2026 (ADR 396): a pool of the namespace with the sweep purpose. The claim checks it on main. This change checks it again at intake.
- Which statuses does a refused report get? The ones main gives: 400 invalid for a header refusal, a tag bound and a scope bound, and 413 invalid for the byte, record and line bounds. This change keeps them.
- What is the end state of a truncated or oversize report? The sweep ends failed. ADR 164 decision 13 says what a sweep may close, and a failed sweep closes nothing.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
