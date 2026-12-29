# 472. The rules that verify a write-back

Status: accepted · 2026-12-26. Decided by the lead session

Changes:

- Changes ADR 100 decision 15: the `job.verify` operation uses three rules in order, and records the rule that answered.

## Context

[ADR 100](0100-a-shared-job-model-on-durable-operations.md) decision 15 says
that a final state version closes a write-back job. The operation `job.verify`
then asks the Git host if the commit of the state version contains the delivered
commit. It records `verified` or `unverified`.

This comparison gives a wrong answer after a squash or a rebase. The Git host
then makes a new commit, and the delivered commit is not in the history of the
target branch. A correct apply would show as `unverified`.

The decision has no owner mark. The aim stays the same: show whether the apply
used the change of the job.

## Decision

1. **Three rules, in this order.** The first rule that answers gives the
   result `verified`.
   1. The commit of the state version contains the delivered commit.
   2. A person merged the review request, the Git host names the commit of the
      merge, and the commit of the state version contains it. GitHub names this
      commit also for a squash and a rebase. This answer is exact, so the rule
      comes before a comparison of files.
   3. The files at the commit of the state version have the values of the
      edits.
2. **No rule answers.** The result is `unverified`. This includes a state
   version that names no commit, and a commit that the repository does not
   have.
3. **The Git host gives no answer.** The result is `unknown`, with the reason. It
   is never `unverified`. The operation tries again before it records this
   result. An answer that the Git host cannot compare two commits gives
   `unknown` too, when no other rule answers. So do files that the server cannot
   read.
4. **The record names the rule or the reason.** The job and the API have the
   rule (`delivered-commit`, `merge-commit` or `content`) for a verified job, and
   the reason for each other result.
5. **Only the edited values count.** The third rule does not compare whole
   files, because a later commit can change other lines. The same function
   decides if a merge has the edits.
6. **The server reads the merge commit itself.** It never takes the merge commit
   from the body of a webhook.

## Consequences

- The commit of a state version comes from the tool, so no decision can trust it.
  The verification is a help for people. It gives no permission and closes no
  job.
- The Pulumi CLI reports the commit of its Git checkout. The OpenTofu CLI
  reports none, so a job of a workspace ends `unverified` with the reason that the
  state version names no commit.
- A revert that comes after the change stays `verified` by the first or the
  second rule, because its commit contains the change.
