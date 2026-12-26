Issue: #5857.

Short form: the ADR that records an answer of the owner. No product code, no spec delta.

## Problem

**Persona: administrator.** An administrator starts a plan. The code of the unit runs before a
person approves a change. ADR 100 decision 20 gives this code each action that the administrator has
on the unit.

## Evidence (main at the merge base)

- (read only) `docs/adr/0100-*.md` decision 20: the job token is an access token of the principal
  that started the job, limited to the unit of the job.
- A test through HTTP gave the role `admin` on the unit to another principal with the job token of a
  plan. The pull request #5838 holds the test and the first part of the fix.

## Fix boundary

- Add ADR 462 with the decision of the owner of 2026-12-22, the "Changed by" items of ADR 100
  and ADR 134, and run the generators of the index.
- No code, no spec. The bug fixes of #5838 and of the pull requests on it carry their own evidence.
  The job open of a profile is a capability and gets its own change.

## Check

`make docs-lint` and `make adr-index` pass.

## ADR check

- ADR 100 decision 20: ADR 462 changes it with the decision of the owner.
- ADR 213 decision 2, with ADR 300 decision 9 and ADR 353 (owner): the conditions for the secrets of
  a plan. ADR 462 keeps them and says so.
- ADR 405 (owner), ADR 409 and ADR 413 (owner): the profiles of a plan from a branch that is not
  protected. ADR 462 keeps them and says so.
- ADR 134 decision 6: ADR 462 extends the variables of a tool step with the host and the namespace.
- ADR 428 decision 3: a person can see the limit of the job token. ADR 462 follows it.
- ADR 203 decision 4, ADR 209 decisions 4 and 5 (owner), ADR 451: the job open of a profile. ADR 462
  keeps them.

## Open questions

none

This section is about this change only. Considered: which credential manages OpenDustpan from a job.
ADR 462 decision 8 leaves it to an ADR of its own.
