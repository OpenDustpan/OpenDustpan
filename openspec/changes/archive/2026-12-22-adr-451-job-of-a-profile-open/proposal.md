Issue: #4123.

Short form: an RFC and the ADR that records its answer. No product code, no spec delta.

## Problem

**Persona: developer.** A developer wants a job of an OpenTofu workspace to read an output of a
Pulumi stack through a profile, or the other direction. ADR 273 decision 5 takes the ID of the job
from the job token. The server opens the profile before it issues that token, so the text cannot be
followed as it is written.

## Evidence (main at 92e59b03)

- `rg -n 'job-ID claim of the job token' docs/adr` finds ADR 273 decision 5.
- (read only) `internal/api/runnerapi/session_credentials.go`, `issueWithGit`: the git credential
  comes first, so that a failure leaves "no job token issued".
- (read only) `pkg/jobtoken/store.go`: the port `Store` has `Issue` and `GetByDigest`, and no revoke.
- (read only) `internal/store/postgres/runner.go`, `Session`: the read of a job session refuses a
  retired runner, and a claim that is not live.
- (read only) `pkg/jobtoken/service.go`, `live`: the checks of a job token at each use.
- (read only) `internal/store/sqlite/runner.go`, `LookupClaim`: it answers the job of a live claim.

## Fix boundary

- Add `docs/rfc/0148-the-job-id-of-a-profile-open.md` with status `accepted`, and its row in
  `docs/rfc/README.md`.
- Add ADR 451 with the decision of the owner of 2026-12-22, option A. Add the "Changed by" items of
  ADR 203 and ADR 273, and run the generators of the index.
- No code, no spec.

## Check

`make docs-lint` passes.

## ADR check

- ADR 15 (not owner-tagged): an open question goes in an RFC. The RFC asked it. ADR 451 follows
  the answer of the owner.
- ADR 273 decision 5 (not owner-tagged; ADR 393 changes it): "for the job of the job-ID claim of the
  job token". ADR 451 changes this source with the decision of the owner, and each other check
  stays.
- ADR 203 decision 4 (not owner-tagged): "A job open is each open with a job token". ADR 451
  changes it with the decision of the owner, so that an open through a job session is a job open too.
- ADR 393 (owner): it changes ADR 273 decision 5 for a read from another namespace. ADR 451 covers a
  read inside one namespace only.
- ADR 209 decisions 4 and 5 (owner): opens with a job token. The RFC keeps them as they are.
- ADR 133 decisions 11 (owner) and 12: the job session and the credentials of each step. The RFC
  builds on them and changes nothing.

- ADR 353: the server derives the consumer `job-proxy` from the proxy session. ADR 451 does not decide
  the source of the job for a proxy session, and says so.
- ADR 386 (owner): the launcher asks for the job token of a step. The order does not change.

## Open questions

none

This section is about this change only. Considered: (1) how the server knows the job: the owner
accepted option A on 2026-12-22; (2) the RFC number: 148 is free on main and
in each branch of the repository.
