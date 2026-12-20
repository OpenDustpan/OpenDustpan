# 429. The exit test of milestone 9 for one environment per operation

Status: accepted · 2026-12-19. Records a decision of the project owner of 19 December 2026 on question 1 of [RFC 145](../rfc/0145-one-environment-per-operation.md)

Changes:

- Changes ADR 304 decision 3: milestone 9 keeps its goal, run-all on OpenDustpan runners, with one environment per operation and no fan-out. This ADR replaces the exit test of milestone 9.
- Extends ADR 416 decision 4: the owner decides the goal and the exit test of milestone 9 that ADR 416 left open.

## Context

ADR 304 decision 3 says: "Milestone 9 adds native run-all support: fan-out
applies (owner)." ADR 304 then gives the exit test of milestone 9. Its step
3 expects 1 discovery job, 1 change order, 3 plan jobs and 3 apply jobs.

ADR 416 ends the fan-out method. Decision 4 removes the shim, the discovery
job and the automatic change order: Terragrunt selects the units, orders
the work and handles a partial failure. ADR 416 left the goal of milestone 9
and its exit test in force until the owner decides. RFC 145 holds that
question as question 1. The PM gave the owner two options: drop the goal,
or keep the goal and write the exit test again.

The project owner selected the second option on 19 December 2026, in a
voice call: "I'd say rewrite the test."

The new test depends on two more questions of RFC 145: question 2 (which
workspaces the token of a multi-workspace operation reaches) and question 3
(how the apply of each workspace binds to its approved plan). The owner
said: "I don't think I can reasonably answer that. I think this needs
research." So the steps that depend on them wait for the owner.

## Decision

1. **The goal stays (owner, 2026-12-19).** Milestone 9 delivers run-all on
   OpenDustpan runners.
2. **One environment per operation (owner, 2026-12-19).** The exit test
   below follows ADR 416: one operation, one job, one disposable
   environment. The test expects no discovery job, no fan-out of jobs and no
   change order that the server makes by itself.
3. **Steps that wait for the owner (owner, 2026-12-19).** Steps 4 and 5 of
   the test depend on RFC 145 questions 2 and 3. The test marks each one
   "waits for the owner". Milestone 9 does not end while a step waits. Until
   the owner decides, ADR 416 decision 5 applies: a multi-workspace
   Terragrunt operation stays disabled.
4. **The drafts of the fan-out plan end (owner, 2026-12-19).** The OpenSpec
   changes that follow the fan-out plan of ADR 304 are withdrawn:
   `run-all-on-runner-discovery`, `run-all-on-runner-fanout-plan-apply-jobs`
   and `run-all-on-runner-dependency-gated-apply`. The changes that follow
   the steps of the old exit test (`review-holds`, `record-names-cause` and
   `failure-in-one-unit`) get a new version for the new test, or the lead
   withdraws them.

## Exit test of milestone 9

On Linux, on PostgreSQL, through the real binary over TLS, with real
OpenTofu, real Terragrunt and a test provider that records each call with a
time, the e2e suite does these steps. Each step passes or fails on the fact
that it names.

1. **Local run-all.** `terragrunt run --all apply` on a laptop over 3 units
   uses OpenDustpan as the backend. Pass: the suite finds 3 workspaces, each
   with 1 new state version and 1 history entry, and no change order.
2. **Run-all in the CI of a team.** The same command in a CI job gives the
   same result as step 1.
3. **One operation on a runner, one workspace.** A Terragrunt operation on
   one unit runs on an OpenDustpan runner. Pass: the suite finds 1 job and
   1 environment, no discovery job and no change order. The unit has 1 new
   state version and 1 history entry. A `cloud` block that names a second
   workspace gets a refusal for each backend request on that workspace, and
   the server writes a denied audit entry for each one (ADR 416 decision 5).
4. **Run-all on a runner (waits for the owner, RFC 145 question 2).**
   `terragrunt run --all apply` over 3 units runs as 1 operation in 1
   environment. Pass: the suite finds 1 job, no discovery job and no
   change order that the server made by itself. Each of the 3 workspaces
   has 1 new state version and 1 history entry. The token reaches only the
   set of workspaces that the server fixed before dispatch. A request for a
   workspace outside the set gets a refusal and a denied audit entry.
5. **The review holds (waits for the owner, RFC 145 question 3).** Pass:
   no workspace applies before its own plan passes the gates of its own
   workspace (ADR 224 and ADR 395 decision 1). The apply of each workspace
   uses its approved plan. The call record of the test provider has no
   apply call before the approval.
6. **The record names the cause.** Pass: the history entry and the audit
   entry of each state write name the job and the principal that started
   it.
7. **A failure in one unit.** One of the 3 units fails at the apply.
   Pass: the failed unit has no new state version. The job record and the
   history of each workspace show the result that Terragrunt reported for
   it.

## Consequences

- ADR 304 and ADR 416 get a "Changed by" item for this ADR.
- RFC 145 question 1 has its answer. Questions 2 and 3 stay open, and need
  research before the owner decides them.
- The roadmap of milestone 9 points to this exit test.
