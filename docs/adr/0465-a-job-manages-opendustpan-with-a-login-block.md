# 465. A job manages OpenDustpan with the login block `login/opendustpan`

Status: proposed · 2026-12-22. The project owner did not decide yet

Changes:

- Changes ADR 207 decision 1: the built-in profile providers get one more adapter, `login/opendustpan`.
- Changes ADR 209 decision 4: for the objects that it manages, the OpenDustpan provider uses the token file of `login/opendustpan` before the credentials helper. For a profile it uses the credentials helper, as before.

## Context

ADR 462 gives a job token a short list of actions, whoever started the job. A team
that keeps its namespaces, grants and pools as code (ADR 270) needs more rights in the
apply. The project owner asked to keep the UX of the OpenDustpan provider in mind. So
the person must not copy a long-lived token into a job.

What exists on 2026-12-22:

- Service principals, stored grants and stored access tokens with an expiry.
- Trust rules (ADR 54), which accept a token of an issuer outside the installation.
  They refuse each issuer of this installation (ADR 204 decision 7 and ADR 284
  decision 3). The identity of a runner host works there, but it is the same for each
  unit and for both phases.

What is missing:

- The OpenDustpan provider (ADR 209 and ADR 270), and the open of a profile by a job.
- A credential for one job that comes from a stored grant.

## Decision

This is the proposed text. Nothing is built from it before the project owner decides.

1. **The block.** `login/opendustpan` is a login block of a profile. It names two
   service principals by their stable IDs: `read` and `write`. Each one is optional.
   The unit attaches the profile (ADR 203 decision 5).
2. **The phase selects the principal.** The plan opens with the access `read` and gets
   a token of the `read` principal only. A phase that passed the apply decision opens
   with `write` and gets a token of the `write` principal only. When the principal of
   the phase is missing in the block, the open fails and names it. The server never
   uses the other one.
3. **The rights are stored grants.** The token can do what the grants of its principal
   allow, and nothing else. The starter of the job adds no right, also when the starter
   is an administrator. A person can list, audit and revoke these grants.
4. **The token.** The server issues a stored access token of the principal, of a kind of
   its own. It is not a JWT of the issuer of a namespace, so ADR 204 decision 7 and ADR
   284 decision 3 do not change. It lives for a short time, and the launcher renews it
   as ADR 203 decision 7 says. The server refuses it when the phase ends, when the job
   is canceled, when the launcher loses its claim, and when the principal is disabled.
   Each request checks this, so no cleanup job is a condition for it.
5. **Only a job gets it.** Only the launcher opens the block, through its job session. A
   direct open and an open with a job token refuse the block, and the error names it. So
   `profile:open` alone gives nobody a token of the principal.
6. **The right to attach.** The person who saves the block or attaches the profile needs
   `principal:manage-tokens` on both principals, which is the act-as right (ADR 70). The
   server checks it again at each open and at each renewal, for the attachment authority
   (ADR 203 decision 4). The access review and the reach count this person as a
   principal that can act as both. So nobody gets more rights through a profile.
7. **The token makes no other credential.** It cannot create, rotate or renew an access
   token, save a trust rule, or save or attach a profile with this block. Otherwise a
   short apply could leave a long-lived credential. A change that needs a fresh
   authentication fails with `mfa.fresh-step-required`, as ADR 270 decision 7 says.
8. **The records.** The issue of the token writes an audit entry with the job, the
   phase, the profile, its revision, the attachment authority and the principal. Each
   later entry names the principal as the subject, and the job in a field of its own.
   This is not the job field of a job token: the services refuse an access change with
   that field (ADR 462 decision 7).
9. **The provider block is empty.** The person writes `provider "opendustpan" {}`. The
   launcher writes the token to a file on its memory-backed volume and gives the path in
   a variable, not the token. The provider uses this file for the objects that it
   manages, and only for the host of the installation that runs the job. It uses the job
   token to read profiles. The attributes `token` and `token_file` of the block come
   first, as in ADR 209 decision 4.
10. **The error with no block.** When a resource needs a management credential and the
    job has none, the provider sends no request with the job token. It says:

    ```text
    This job has no credential to manage OpenDustpan. The job token cannot do this.
    Attach a profile with the block login/opendustpan to this unit.
    ```

## Example: manage OpenDustpan from a job

This example needs the parts that the context lists as missing.

1. An administrator makes two service principals in the namespace `platform`:
   `iac-plan` with a role that reads, and `iac-apply` with a role that writes.
2. A person with the act-as right on both saves the profile `platform/opendustpan`. Its
   block `login/opendustpan` has the ID of `iac-plan` in `read` and the ID of
   `iac-apply` in `write`.
3. The person attaches the profile to the unit `platform/access`.
4. The module of the unit has the empty block `provider "opendustpan" {}`, and the
   resources that it manages.

The plan reads with `iac-plan`. After the approval, the apply writes with `iac-apply`.

## Other options

- **A trust rule for the own issuer.** It changes ADR 204 and ADR 284, which keep a
  token of the issuer out of OpenDustpan.
- **A job token with the rights of a service principal.** Then the code of each step
  has these rights by default, also in the plan.
- **A service token in a profile.** It is long-lived, and it is the copy that the
  person must not make.

## Consequences

- The code of a plan can read all that the `read` principal can read. Give this
  principal the smallest role that works.
- The code of an approved apply has the rights of the `write` principal until the phase
  ends. The approval of the apply is the control for this, as for a cloud role.
- A person who can push code to the unit can use both principals within these limits.
- A resource that makes access tokens or trust rules does not work in a job.
- The change that builds this adds the guide page with the example above.
