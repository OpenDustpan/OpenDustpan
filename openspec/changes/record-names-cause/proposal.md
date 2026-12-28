Issue: #4100.

**Do not schedule this draft.** ADR 416 decision 4 ends the discovery job and the shim that this draft builds. The exit test step of ADR 304 that it names stays in force until the owner decides the goal of milestone 9 (open owner question 1 of [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md)). See [native Terragrunt](../operation-terragrunt/proposal.md). The text below records the earlier design.

Exit test: `docs/adr/0304-native-run-all-fan-out-applies-in-milestone-9.md:164` (The record names the cause).

## Why

**Persona: developer.** A developer runs `terragrunt run-all` as a discovery
job on an OpenDustpan runner. The discovery job makes one change order, and
the change order starts one plan job and one apply job for each unit. Later,
the developer, or an auditor, reads the history of one unit and its audit
entries. The developer must see why each plan and each apply ran: the change
order, the discovery job, the principal that requested the discovery job, and
the reason `terragrunt run-all fan-out`. A rename of the principal or of the
workspace must not break the link.

The user path this change must make work:

1. **API.** The developer reads the history of one unit with
   `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/context`. The
   history item of the apply shows `cause` with the change order, the
   revision, the discovery job, the requester and the reason.
2. **API.** The developer reads the audit entry of that apply job with
   `GET /api/audit/entries/{sequence}`. The entry shows the same `cause`.
3. **API.** The developer follows the discovery job with
   `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}`.
4. **Docs page.** The developer follows the section "Why a job ran" of
   `docs/guides/terragrunt-run-all.md`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A history item has no `cause`. | The item did not come from a change order that a discovery job made. This is not an error. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` with the job of the item |
| A job start request sends a `cause` field. | The server refuses the request with 400 and `request.body-invalid`, and starts no job. The server sets the cause. A client cannot set it. | `POST /api/dustpan/v1/namespaces/{namespace}/jobs` without the field |
| The requester of the discovery job was removed. | The audit entry keeps the stable principal ID and the subject that the entry copied when it was written. The history item shows the stable ID. | `GET /api/audit/entries/{sequence}` |

Evidence for the claims above:

- An audit entry holds a job ID and an optional block with a constructor. Proof: `pkg/audit/audit.go:414` (`type Entry struct`) has `JobID`, `Reason` and `Origin *Origin`, and `pkg/audit/audit.go:256` (`func NewOrigin`) refuses a partial block.
- A history item names the job that made it. Proof: `pkg/history/history.go:148` (`type Actor struct`) has `JobID`.
- The unit context shows the history items. Proof: `pkg/objectcontext/reader.go:153` (`type HistoryItem struct`).
- The audit read routes exist. Proof: `internal/api/audit/routes.go:49` and `:50` declare `/api/audit/entries` and `/api/audit/entries/{sequence}`.
- The strict decode refuses an unknown field. Proof: `internal/textbody/decode.go:143` calls `DisallowUnknownFields`.
- No change order package exists on main. Proof: `ls pkg/changeorder` fails with "No such file or directory".

## What Changes

- The audit entry of each plan job and each apply job of a change order that
  a discovery job made gets a `cause` block: the change order ID, the
  revision, the discovery job ID, the stable ID of the requester, a copy of
  the subject of the requester, and the reason `terragrunt run-all fan-out`.
  The store copies the values from the change order row, through the
  `changeorder.Origin` of the job, in the transaction of the entry. The block
  is in the hash of the entry.
- The history item of the unit context gets `cause` with the same values.
  The read joins the job of the item, its origin and its change order. The
  server stores no second copy for history.
- No client can set the cause. The job start request has no `cause` field,
  and the strict decode refuses one.
- An entry of a job with no origin, or with an origin whose change order has
  no discovery job, has no `cause`.

Out of scope:

- Discovery, the change order and its `DiscoveryJob` reference
  (run-all-on-runner-discovery).
- The plan jobs and the apply jobs (run-all-on-runner-fanout-plan-apply-jobs).
- The order of the applies (run-all-on-runner-dependency-gated-apply).
- The `skipped` result (failure-in-one-unit, which the lead withdrew under ADR 429 decision 4). A skipped apply has no job, so
  it has no job audit entry and no history item.
- Local run-all and run-all in the CI of a team (ADR 304 decision 4).

Depends on:

- The change order core of ADR 190 and ADR 196 (`pkg/changeorder`, its store
  and the change order API of ADR 197). It is not on main, and no OpenSpec
  change builds it yet.
- run-all-on-runner-discovery (the `DiscoveryJob` reference).
- run-all-on-runner-fanout-plan-apply-jobs.

## Usability

Where the path still costs the person time or surprises them:

- The developer reads two places, the unit context and the audit entry, to
  see one cause. The guide shows both reads in order.
- The reason is the fixed text `terragrunt run-all fan-out`. The guide gives
  the exact value, so that a script can filter on it.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- An audit entry holds the job ID, the reason and an optional agent origin. (`pkg/audit/audit.go:414`, `type Entry struct`)
- `NewOrigin` builds the agent origin and refuses a partial block. (`pkg/audit/audit.go:256`, `func NewOrigin`)
- The hash of an entry covers its fields. (`pkg/audit/audit.go:646`, `func ComputeHash`)
- A history item records the job that made it. (`pkg/history/history.go:148`, `type Actor struct`)
- The unit context shows the history items. (`pkg/objectcontext/reader.go:153`, `type HistoryItem struct`)
- The audit API reads one entry. (`internal/api/audit/routes.go:50`, `readRoute("/api/audit/entries/{sequence}", h.getEntry)`)
- The strict decode of a request body refuses an unknown field. (`internal/textbody/decode.go:143`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 401: Run-all on runners discovers units, orders applies and skips dependents** (owner-tagged (all decisions)).

- Decisions that apply: 4 (current), 8 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The requesting principal becomes the author of the change order."
- Quote: "The change order and revision 1 are the record of the discovery. There is no new runner protocol message and no separate discovery record."
- Quote: "That apply ends `skipped`, with a reason that names the failed unit and its job."
- Effect: the cause comes from the change order, which records the discovery job and the requester. The change adds no discovery record. A skipped apply has no job, so it gets no job cause.
- Conflict: none.

**ADR 304: Native run-all: fan-out applies in milestone 9** (owner-tagged (all decisions)).

- Decisions that apply: 6 (changed), 7 (current).
- Changed by: ADR 310 changes decision 8; ADR 401 changes decisions 6 and 10. Chain to the end: ADR 310, ADR 401.
- Current rule: this ADR, with ADR 310 and ADR 401.
- Quote: "Each plan job and each apply job records the change order and the discovery job that caused it, with the reason "terragrunt run-all fan-out". The history and the audit entry of each job show them."
- Quote: "The shim lives in the runner and the launcher. It uses only the change order API."
- Effect: the change builds this part of decision 6. ADR 401 changes the grant and the job kind of decision 6, not this part. The TFE-compatible API adapter does not change.
- Conflict: none.

**ADR 190: Change orders: an object above jobs** (owner-tagged: decision 5).

- Decisions that apply: 5 (current).
- Changed by: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401. Chain to the end: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401.
- Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365 and 401.
- Quote: "The spec of each job holds the origin `changeorder.Origin`: the change order ID and the revision number. The job keeps it, so a reader of a job finds its change order."
- Effect: the store finds the change order of a job through its origin, and reads the discovery job and the author from the change order row.
- Conflict: none.

**ADR 362: Owner decisions of 8 November 2026: stable IDs, store order, MySQL, baseline hashes and portable backups** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: ADR 363 extends decision 2 only. Chain to the end: ADR 363.
- Current rule for decision 1: this ADR.
- Quote: "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it. A name is a label for people only."
- Effect: the cause stores the stable ID of the requester and of the jobs. The subject copy in the audit entry is a label for people, written once with the entry.
- Conflict: none.

## Open questions

The owner decides the goal and the exit test of milestone 9 (open owner question 1 of RFC 145). ADR 416 decision 4 ends the discovery job that this draft builds. Decides: the owner.

Questions considered and answered:

- Where does the cause come from? From the change order row, through the origin of the job (ADR 190 decision 5). The change order records the discovery job and the author (ADR 401 decision 4). No client sends it.
- Does the change need a discovery record? No. The change order is the record (ADR 401 decision 4).
- Does history store a second copy? No. A history item names its job, and the read joins the job, the origin and the change order. A derived copy could drift. An audit entry is different: it is append-only and hashed, so it holds the values that were true when it was written.
- Does the discovery job carry a cause? No. It has no origin and writes no state. Its own audit entries have no cause.
- Does a skipped apply carry a cause? It has no job (ADR 401 decision 8). The change order shows the skip and its reason (failure-in-one-unit, which the lead withdrew under ADR 429 decision 4).
- Does a retry change the cause? A retry is a new plan revision of the same change order (ADR 401 decision 8). The jobs of the new revision carry the same discovery job and the new revision number.
- Does the TFE-compatible API change? No (ADR 304 decision 7).
- Does this need a new action or grant? No. The unit context and the audit entries keep their read actions. The cause holds IDs only, and a reader follows each ID through its own route and its own grant.
