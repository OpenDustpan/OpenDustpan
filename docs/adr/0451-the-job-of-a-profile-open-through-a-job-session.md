# 451. An open through a job session takes the job from the live claim

Status: accepted · 2026-12-22. Records the decision of the project owner of 22 December 2026 on [RFC 148](../rfc/0148-the-job-id-of-a-profile-open.md), option A

Changes:

- Changes ADR 203 decision 4: an open through a job session is a job open, as an open with a job token is.
- Changes ADR 273 decision 5: for an open through a job session, the job comes from the live claim of that session.

Changed by:

- ADR 484 changes decision 1: the live claim of a proxy session is also a source of the job.
- ADR 484 extends decisions 2, 3 and 4: the same job and claim checks apply to a proxy session.

## Context

The launcher asks the server for the credentials of each step with its job
session (ADR 133 decisions 11 and 12). ADR 203 decision 6 puts the open of the
profiles in that request. The design of the change `open-profiles-in-runner-jobs`
puts it before the issue of the job token, so that a refused open gives the
launcher no token.

A profile block `outputs/opendustpan` reads the outputs of another unit. ADR 273
decision 5 took the job of that read from the job token. For this open, no job
token exists yet. ADR 203 decision 4 named an open with a job token as the only
job open, so an open through a job session counted as a direct open.

RFC 148 gives the options and their costs.

## Decision

1. **The source of the job (owner, 2026-12-22).** For a read of outputs inside
   one namespace by an open of a profile:
   - When the request authenticates with a job session, the server takes the job
     from the live claim of that session.
   - When the request authenticates with a job token, the server takes the job
     from the job-ID claim of the token, as before.
   - The server accepts no other source for the job.
2. **A job open (owner, 2026-12-22).** An open through a job session is a job
   open. Each rule of ADR 203 for a job open applies to it. A direct open has no
   job, and keeps its rules.
3. **The checker reads the claim.** The route gives the `Checker` the claim, and
   never a job ID. The `Checker` reads the live claim and its job again, without
   the help of the route. It denies when the claim is not live, the job is not
   live, or the job runs another operation. The claim does not authenticate a
   caller. The proof of the session key at the route does that.
4. **A claim that ends during the open.** The server checks the claim and the job
   again after the open. When one of them is not live, no value leaves the server. The issue of the
   job token makes this check. A renewal of credentials (ADR 203 decision 7)
   issues no job token, so it makes the check itself.

Decisions 3 and 4 are the rules of option A in RFC 148.

## Consequences

- The provider `outputs/opendustpan` can read the outputs of another unit for a
  step of a job. Before this decision, no source of the job existed for it.
- Each other check of ADR 273 decision 5 stays: the sharing rule, the reference
  and the attachment authority.
- A read from another namespace does not change. ADR 393 decides it.
- This ADR covers the job session of the launcher. It does not decide the source
  of the job for a proxy session (ADR 353). Until a decision does, an open
  through a proxy session cannot read `outputs/opendustpan`.
- When the claim ends after the open and before the issue of the job token, the
  audit log has an allowed read whose values nobody got.
