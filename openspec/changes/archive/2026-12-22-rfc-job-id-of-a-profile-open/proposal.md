Issue: #4123.

Short form: an RFC only. No product code, no spec delta.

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

Add `docs/rfc/0148-the-job-id-of-a-profile-open.md` with status `discussing`, and its row in
`docs/rfc/README.md`. No code, no ADR, no spec.

## Check

`make docs-lint` passes.

## ADR check

- ADR 15 (not owner-tagged): an open question goes in an RFC. This change writes an RFC and no ADR.
- ADR 273 decision 5 (not owner-tagged; ADR 393 changes it): "for the job of the job-ID claim of the
  job token". The RFC asks to change this source and lists each check that stays.
- ADR 203 decision 4 (not owner-tagged): "A job open is each open with a job token". The RFC
  asks to change it, so that an open through a job session is a job open too.
- ADR 393 (owner): it changes ADR 273 decision 5 for a read from another namespace. The RFC covers a
  read inside one namespace only.
- ADR 209 decisions 4 and 5 (owner): opens with a job token. The RFC keeps them as they are.
- ADR 133 decisions 11 (owner) and 12: the job session and the credentials of each step. The RFC
  builds on them and changes nothing.

## Open questions

none

This section is about this change only. Considered: (1) how the server knows the job: open, and recorded
as the open question of the RFC, which the owner decides; (2) the RFC number: 148 is free on main and
in each branch of the repository.
