# 464. A job that a person cancels before a change ends canceled

Status: accepted · 2026-12-22. Decision 1 records the answer of the project owner of 22 December 2026

Changes:

- Changes ADR 100 decision 7: a phase that fails during a cancel, or a last phase that succeeds, ends the job `canceled` when no change began.
- Changes ADR 100 decision 14: a canceled direct push whose commit began ends `failed`.
- Changes ADR 101 decision 13: the same rule applies to a phase that a runner reports as failed after a cancel.

## Context

A person cancels a running job. The runner sends `SIGINT` to the tool, and the
tool stops with an exit code that is not zero. The launcher then reports the
step and the phase as failed.

ADR 100 decision 7 moved such a job to `failed`, and ADR 101 decision 13 says
the same. The rule was there because a step can have changed resources before it
stopped. It also applied to a plan job that stopped during `tofu init`. The
person canceled that job, nothing changed, and the job read `failed`.

The end of a canceling job had a second path. When the executor gave back its
claim, or lost it, the job ended `canceled` unless a step that changes resources
began. So the state depended on how the executor stopped.

A plan job that stored its plan in the last moment before it saw the cancel read
`succeeded`, although it changed nothing.

The question to the project owner was: "Should a job you cancel before it
changes anything end as "canceled" instead of "failed"?" The answer: "Yes, show
as canceled".

## Decision

1. **The end of a canceled job (owner, 2026-12-22).** A job that a person cancels
   before it changes anything ends `canceled`. When a change began, the job still
   ends `failed`.
2. **The server decides.** It uses its own record of the cancel and its own
   records of the steps. It never uses what the executor says about a change. So
   an older launcher gets the right end too.
3. **It fails closed.** The job ends `failed` when the records do not show that no
   change began:
   - A step that changes resources began, in this phase or an earlier one.
   - The record names a step that the job does not have.
   - A direct push began, or the job has a record of a delivery. Its commit can be
     on the branch of a person. The reason names the trailer to search for. The
     commit of a review request does not count when the executor gives back its
     claim or loses it: it is only on the branch of the job. The server starts the
     cleanup of that branch, and the job shows if the branch stays. When the open of
     the review request began, a person can have merged it, so it counts.
   - The executor reports the failure of a deliver phase, or of another phase that
     can change resources, with no record of a step.

   The rules also apply to a last phase that succeeds. With no change, the job
   ends `canceled`. With a change, it ends `succeeded`, as before.

   The first three rules also apply when the executor gives back its claim or loses
   it.
4. **The reason names the person.** The reason of the job says who canceled it, the
   time and the reason that the person gave. A second cancel does not replace it.
   The durable operation keeps the message of the executor.

Decisions 2 to 4 are the rules that carry out decision 1.

## Consequences

- A canceled plan job reads `canceled`, also when the tool stopped with an error,
  and also when the plan was complete. A person can still read that plan.
- A tool can fail by itself in the time between the cancel and the stop. When no
  change began, the job reads `canceled`. The message of the tool is in the job
  log and in the durable operation.
- A deliver phase that fails during a cancel still ends the job `failed`. Its
  commit can be in git although the phase failed, and no step says so.
- An apply job that a person cancels before the first step of its apply phase can
  read `failed`, because decision 3 cannot tell "no step began" from "no record".
  It reads `failed` only when the executor reports the phase as failed. When the
  executor gives back its claim, the job reads `canceled`, as before.
- The runner reports the begin of each step, and the server writes the record. A
  runner that hides the begin of a step can make a job read `canceled` after a
  change. The server cannot see that. A runner that runs the change can hide it in
  other ways too.
- A damaged job, whose stored record the server cannot read, ends `failed` when a
  person cancels it. The server cannot read its steps, so a change can have begun.
  The lead decided this on 23 December 2026, from decision 1.
- Two paths do not follow decision 3. A job that waits for the merge of its review
  request ends `canceled`, and the server abandons the delivery. This is an older
  rule of the cancel, and this decision does not change it.

  The other path is a gap, which issue #6011 records. A direct push that began, and
  whose executor then gave back its claim, waits for the next claim. A cancel in
  that time ends the job `canceled` at once, and no reason names the trailer.
- An apply whose change began and whose last phase succeeds during a cancel still
  ends `succeeded`: the change happened (ADR 100 decision 7).
