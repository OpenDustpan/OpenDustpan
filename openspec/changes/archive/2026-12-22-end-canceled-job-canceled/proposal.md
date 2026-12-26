# A job that a person cancels before a change ends canceled

Issue: #4843.

## Why

A **developer** starts a plan job on the wrong branch and cancels it. The guide (read only) `docs/guides/jobs.md` and the guide `docs/guides/job-cancel.md` tell them to read the state again. The job reads `failed`, although the person stopped it and nothing changed. The guide then tells them to check the resources, and this check has no use.

The cause is in `pkg/job/claimer.go`: a tool that stops on `SIGINT` exits with an error, the launcher reports the phase as failed, and `job.Next` moves `canceling` with `phase-failed` to `failed`. When the executor gives back its claim instead, `job.AfterLostClaim` reads the step records and ends the job `canceled`.

The user path does not change. The person sends the cancel and reads the job. The errors of these two requests do not change.

## What Changes

1. A phase that fails during a cancel ends the job `canceled` when no change began. The server decides it from its own step records.
2. A last phase that succeeds during a cancel ends the job `canceled` when no change began. So a canceled plan job never reads `succeeded`, and its plan stays readable.
3. The reason of the job names the person, the time and the reason of the cancel.
4. The state `failed` stays for a change that began, for a deliver phase and for records that do not show what ran.

### Not in this change

- The end of an apply whose change began and whose last phase succeeds during a cancel. It stays `succeeded`.
- What a canceled job can still write. The change `job-token-after-cancel` has it.

## Usability

The state and the reason now answer "what happened" with one read. What still costs time: an apply job that stopped before its first step can read `failed`, because the server has no record that proves that nothing ran.

## ADR check

**ADR 100: A shared job model on durable operations.** Decision 7 is not owner-tagged. Its table has "canceling | phase-failed | failed". This change contradicts that line. ADR 464 changes it, with the answer of the project owner of 22 December 2026.

**ADR 101: Two executors: write-back and runners.** Decision 13: "A phase that fails during a cancel ends the job `failed` (ADR 100 decision 7)." ADR 464 changes it too.

**ADR 250: Defense in depth for security code** (owner). The rule reads the records of the server and fails closed. No conflict.

The "Changed by" chains are in `docs/adr/INDEX.md`. No later ADR changes these two rules: `grep -n 'decision 7' docs/adr/0100-a-shared-job-model-on-durable-operations.md` gives only the line of ADR 464 in the list "Changed by".

## Open questions

none

Questions considered:

- Can the launcher say that nothing changed? No. The server uses only its own records.
- What does a phase with no step record mean? A plan phase cannot change resources, so the job ends `canceled`. For each other kind of phase, the job ends `failed`.
- Does a failed deliver phase end `canceled`? No. Its commit can be in git.
