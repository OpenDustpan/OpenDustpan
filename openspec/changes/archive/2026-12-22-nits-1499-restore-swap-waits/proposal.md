---
version: 4
---

Issue: #1511.

## Problem

An operator runs a restore on one installation. The swap of the restore can wait behind the snapshot read of a backup. With no log line, the operator cannot tell what blocks the restore.

## What main does

The work of this change is on main. This version corrects the text to match main, and changes no code. It adds one test, which covers each later read of a past state.

- The swap logs one warning after 500 ms of waiting. (`internal/store/postgres/maintenance_revocations.go`, func `newHolderWait`)
- The unit page reads its labels with `array_agg` in the page statement. (`internal/store/postgres/inventory_query.go`, func `Store.QueryUnits`)
- `StateAt` and `WorkspaceStateAt` map a conflict at begin and at each read with `readConflict`. (`internal/store/postgres/state_at.go` and `workspace_state_at.go`) The Pulumi Cloud-compatible API and the TFE-compatible API answer it with 503.
- The high availability guide describes the wait and the warning. (`docs/guides/high-availability.md`)

## Differences between the first draft and main

| First draft | Main |
| --- | --- |
| The bound of new reads during a waiting swap is 500 ms, measured by the test. | The server measures the lock wait of each new read with a lock timeout. The change `swap-reads-lock-timeout-proof` replaced the client clock, because a stopped test process counted as lock wait. The live spec `server-restore` holds this rule. |
| The bound test and the conflict test fail on main before the change. | Main already had both behaviors when the tests came, so the tests passed at once. The tests keep the behavior. |
| The warning names the restore and the holder. | The warning holds a fixed text with no restore data. |
| The server logs one warning for each holder (scenario "Retry logs once"). | The server logs one warning for each swap. A swap that rolls back and starts again is a new swap. |
| The page returns the labels ordered by label key (scenario "Label order"). | The statement orders the keys and the values in the same way, so that they match. The server returns the labels as a map, which has no order. This version drops the scenario. |

Out of scope:

- Refusal of a new backup during a restore. The issue #1511 stays open for its item 2.
- A total maximum wait for the swap.
- Change of the page shape or the filters of the inventory.

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 280: Milestone 7: high availability on one database** (owner-tagged (all decisions)).

- Decisions that apply: 4 (extended), 7 (current).
- Changed by: ADR 281 extends decision 5; ADR 286 changes; ADR 298 extends decision 4; ADR 302 extends. Chain to the end: ADR 281, ADR 286, ADR 298, ADR 302, ADR 340, ADR 337, ADR 368, ADR 369, ADR 370.
- Current rule: this ADR, with ADR 281, 286, 298, 302.
- Quote: "503 with `Retry-After` when the store is not available (owner)."
- Quote: "The backup takes no lock and never waits."
- Effect: StateAt conflict mapping follows decision 4. This change adds no backup lock and no backup wait, so it follows decision 7. Refusal of a backup during restore apply is out of scope.
- Conflict: none.

**ADR 298: PostgreSQL failover readiness** (not owner-tagged).

- Decisions that apply: 2 (current), 8 (current).
- Changed by: ADR 337 changes decision 9. Chain to the end: ADR 337.
- Current rule: this ADR, with ADR 337.
- Quote: "Requests fail fast with 503."
- Quote: "A database transaction commits all its rows or none."
- Effect: Snapshot-read conflicts map to unavailable so the request fails fast with 503. Snapshot reads commit or roll back as one transaction with no resend.
- Conflict: none.

**ADR 72: Scale out on one database with durable operations** (not owner-tagged).

- Decisions that apply: 5 (extended).
- Changed by: ADR 73 changes decision 7; ADR 75 extends decision 10; ADR 103 changes decision 6; ADR 126 changes decision 6; ADR 151 extends decision 5; ADR 166 extends decision 1; ADR 240 extends decision 6; ADR 249 extends decision 11; ADR 280 extends; ADR 298 extends. Chain to the end: ADR 73, ADR 75, ADR 103, ADR 126, ADR 151, ADR 166, ADR 240, ADR 249, ADR 280, ADR 298, ADR 322, ADR 110, ADR 128, ADR 138, ADR 141, ADR 142, ADR 146, ADR 148, ADR 190, ADR 212, ADR 213, ADR 222, ADR 224, ADR 225, ADR 227, ADR 299, ADR 129, ADR 154, ADR 210, ADR 217, ADR 220, ADR 286, ADR 297, ADR 354, ADR 281, ADR 302, ADR 337, ADR 325, ADR 326, ADR 362.
- Current rule: this ADR, with ADR 73, 75, 103, 126, 151, 166, 240, 249, 280, 298.
- Quote: "Control tables stay outside the restore swap."
- Effect: The swap keeps its control-table semantics. This change only adds a log line and narrows reads.
- Conflict: none.

## Open questions

none

Out of scope: item 2 of #1511, which asks to refuse a new backup during a restore. Main allows a new backup during a restore today. The decision for it changes that (lead, 2026-12-22):

- From the start of the swap until the checks of the restored data pass or the restore ends, the server refuses a new backup. A scheduled backup records why it did not run, and runs once after the end.
- After a restore whose checks did not pass, the server allows a new backup and marks it.

This change does not build it. The issue #1511 stays open for that work.

Questions considered and answered:

- Does the swap need a total maximum wait? No. The restore waited for the export before #1499 too. The warning makes the wait visible. Restore cancel ends a stuck apply. Item 2 of #1511 limits new backups, in a later change.
- Does mapping StateAt conflicts through readConflict follow the 503 rule? Yes. ADR 280 decision 4 and ADR 298 decision 2 require 503 with Retry-After for store conflicts.
- Does one-statement QueryUnits change the page contract? No. The page shape stays the same. A unit with no labels has an empty map. The labels have no order.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
