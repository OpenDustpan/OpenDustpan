## Context

Runners on team hosts send sweep reports that the server cannot trust. Main checks the claim, the header and the bounds at intake. This change closes four gaps: two bounds without a test, an unknown version without an intake test, a blob write that starts before the header check, and no pool check at intake.

## Decisions

1. **No source check.** The source filter is a rule of the source.fetch operation (ADR 135 decision 6). It is not a list of allowed repositories. Its hash is part of the snapshot key (ADR 135 decisions 1 and 6), so a changed filter makes a new snapshot. This change adds no check at job create and no check at claim.
2. **Statuses as on main.** A header refusal (format, version, scope or region outside the target) and a tag or scope count bound are 400 with the code invalid. A byte, record or line bound is 413 with the code invalid. A pool that is no longer a pool of the namespace with the sweep purpose is 409 with the code claim-lost, as for an expired claim. Each error repeats no byte of the input.
3. **Header before blob.** The intake reads the first line of the stream, at most 64 KiB, and checks the header against the target before it calls blobs.Put. It then gives the store the checked line and the rest of the stream (an io.MultiReader). A bad header creates no blob.
4. **Pool at intake.** The intake reads the stored pool of the claim and checks that it is a pool of the namespace of the sweep with the sweep purpose, with the same rule as CheckSweepClaim. A pool that changed after the claim fails the report.
5. **Failed end state.** Any header refusal, truncation, bound breach or pool refusal moves the sweep to failed with one audit entry. It never reaches matching and closes no finding.

## Structure

The header read and check stay in one unexported function of pkg/dustpan/sweep_report.go that returns the checked header line and the rest of the stream. The blob write accepts only its result. The pool check reuses the rule of CheckSweepClaim; it is not a second copy of the rule.

## Risks

- A header line without a newline uses memory. The 64 KiB line bound stops the read.
- A pool check that reads a cached pool. The check reads the stored pool row in the intake call.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | The header check refuses a wrong format, an unknown version and a scope or region outside the target, before any blob is created. | TestBadHeaderCreatesNoBlob |
| encode or contain | The intake reads JSON Lines with a 64 KiB line cap. The blob is an encrypted stream. | runStoredReportEncrypted |
| limit | 1 GiB, 5,000,000 records, 64 KiB per line, 50 tags, key 128 bytes, value 256 bytes, 1,000 scopes. | TestSweepReportReader (NEW cases: tag key 129 bytes, tag value 257 bytes) |
| authorize at point of use | The intake checks the live claim and the pool of the claim for the namespace and the sweep purpose. | TestReportPoolCheckedAtIntake |
| fail closed | An unknown version, a cut stream or a pool refusal fails the sweep and writes an audit entry. | TestUnknownReportVersionFailsTheSweep, runCutStream |

## Diagrams

Today on main: the intake starts the blob write, and the header is read from the stream that the blob write consumes.

```mermaid
sequenceDiagram
participant R as runner
participant H as runnerapi
participant I as sweep report intake
participant B as blob store
R->>H: PUT /runner/v1/session/sweep-report
H->>I: StoreSweepReport
I->>I: checkLiveClaim
I->>B: blobs.Put (stream)
I->>I: parse header and records
I-->>H: ok or error
H-->>R: 200, 400, 409 or 413
```

After this change:

```mermaid
sequenceDiagram
participant R as runner
participant H as runnerapi
participant I as sweep report intake
participant P as pool store
participant B as blob store
R->>H: PUT /runner/v1/session/sweep-report
H->>I: StoreSweepReport
I->>I: checkLiveClaim
I->>P: read the pool of the claim
I->>I: read and check the header line
I->>B: blobs.Put (header line and rest)
I-->>H: ok or error
H-->>R: 200, 400, 409 or 413
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| latency | 100 | ms p95 | report intake before the first blob byte |
| memory | 64 | KiB | header read before blobs.Put |
| round trips | 2 | requests | sweep poll and report in internal/servertest |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
subgraph Untrusted[team host]
R[runner]
end
subgraph Server[server]
H[runner protocol handler]
I[report intake]
P[pool store]
B[blob store]
end
R-->H
H-->I
I-->P
I-->B
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Runner to server report stream | T | A runner sends a scope outside the target to close findings it does not own. | boundary check | The header check refuses a scope or region outside the target. | TestCheckHeaderScopes |
| Runner to server report stream | T | A runner sends an unknown version to skip the header rules. | fail closed | The intake fails the sweep and writes an audit entry. | TestUnknownReportVersionFailsTheSweep |
| Runner to server report stream | D | A runner sends a large report to use memory or storage. | limit | The bounds of the report. | TestSweepReportReader, runOversizedReport |
| Runner to server report stream | E | A runner of a pool that left the sweep purpose or the namespace keeps sending reports. | authorize at point of use | The intake checks the pool of the claim again. | TestReportPoolCheckedAtIntake |
| Runner to server report stream | E | A runner sends a report under an expired claim. | authorize at point of use | checkLiveClaim reads the stored lease. | runExpiredClaim |
| Report blob write | D | A runner sends many bad headers to fill the blob store. | boundary check | The header is checked before any blob is created. | TestBadHeaderCreatesNoBlob |
| Report blob write | I | A runner puts secrets in tags. | encode or contain | The blob is encrypted with the data key of the namespace. | runStoredReportEncrypted |
| Report blob write | T | A cut stream leaves a prefix that matching reads. | fail closed | A cut stream ends the sweep failed. | runCutStream |

## Contracts

**sweep report intake**

- Invariant: No blob exists for a report whose header the intake refused.
- Invariant: A stored report has a live claim of a pool of the namespace with the sweep purpose.
- `StoreSweepReport`: pre: the claim is live. Post: it stores the report, or it fails the sweep with one audit entry and returns the error that maps to 400, 409 or 413.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Header check | The header is refused. | The namespace administrator fixes the target or the runner and starts a new sweep. | failed |
| Pool check | The pool is no longer a sweep pool of the namespace. | The administrator puts the pool back or moves the target to a sweep pool, then starts a new sweep. | failed |
| Report stream | The stream breaks or breaks a bound. | The administrator starts a new sweep. The server keeps no prefix for matching. | failed |

## Change impact (computed from main)

Tests:

- `pkg/dustpan/sweep_report_internal_test.go` (TestSweepReportReader, TestSweepReport)
- `pkg/dustpan/sweep_claim_flow_test.go` (TestSweepClaimFlow)

Docs pages:

- `docs/reference/runner-api.md:425` documents the sweep report and its refusals. The pool refusal at intake adds one row.
