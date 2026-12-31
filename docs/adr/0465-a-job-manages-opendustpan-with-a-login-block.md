# 465. A job manages OpenDustpan with the login block `login/opendustpan`

Status: accepted · 2026-12-31. Decided by the project owner

Changes:

- Changes ADR 207 decision 1: the built-in profile providers get one more adapter, `login/opendustpan`.
- Changes ADR 209 decision 4: for the objects that it manages, the OpenDustpan provider uses the token file of `login/opendustpan` before the credentials helper. For a profile it uses the credentials helper, as before.
- Changes ADR 70 decision 1: the right to save or attach a profile with this block is an act-as edge to both principals.
- Changes ADR 201 decision 7: no expression, export or other block can read the output of this block.
- Changes ADR 203 decision 2: an open that must leave out this block still gives the other values.
- Changes ADR 203 decision 4: a job open of this block needs a check of its own for the attachment authority.
- Changes ADR 203 decision 5: a person needs the act-as right to bring in this block. This holds for a save, a rollback, a tag move, a draft and an import.
- Changes ADR 206 decision 3: the provider port gets a way to issue a stored token that is bound to the job.
- Changes ADR 405 decision 1: the value `read` does not open this block for a plan of a branch that is not protected.
- Extends ADR 134 decision 6: the variable `DUSTPAN_MANAGEMENT_TOKEN_FILE` of a step of the role `tool`.
- Extends ADR 240 decision 3: the credential value `job-login-token`.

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

## Owner decision of 31 December 2026

The project owner answered the three questions of the proposal:

1. May a job manage OpenDustpan through this block? **Yes.** Permit
   `login/opendustpan` with two distinct installation service principals by stable
   ID, for `read` and `write`.
2. May a job write grants? **No, not in the first release.**
3. May a job change approval rules and ownership rules? **No, not in the first
   release.**

The decision also sets the requirements in the Decision section below.

## Decision

1. **The block.** `login/opendustpan` is a login block of a profile. It names two
   distinct service principals of the installation by their stable IDs: `read` and
   `write`. Each field is optional. A missing principal for a phase is a refusal, as
   decision 2 says. The IDs are literals, not expressions. The server refuses the
   same principal in both fields. It refuses an unknown ID, a principal that is not
   a service principal of the installation, a service principal of a namespace and
   each principal that the server makes for itself.
   The unit attaches the profile (ADR 203 decision 5).
2. **The phase selects the principal.** The plan opens with the access `read` and gets
   a token of the `read` principal only. A phase that passed the apply decision opens
   with `write` and gets a token of the `write` principal only. A missing principal
   for the phase is a refusal. The open fails and names the phase and the missing
   field. The server never uses the other principal. It does not fall back to the
   rights of the starter or to the job token of ADR 462.
3. **The rights are stored grants.** The token can do what the grants of its principal
   allow, and nothing else. The starter of the job adds no right, also when the starter
   is an administrator. There is no fallback to the rights of the starter or to the
   ADR 462 job token. On each request, the server intersects the live grants of the
   principal with the fixed list of its phase. A grant that a person revokes or
   changes takes effect on the next request. A person can list, audit and revoke
   these grants. Two fixed lists in the server are the ceiling, whatever the grants
   are:
   - **The `read` token** gets read actions only. A read of a secret value is not on
     the list. So the code of a plan changes nothing.
   - **The `write` token** gets the read actions and the writes of the table below.
     In the first release, no grant write, no approval rule edit and no ownership
     rule edit is on the list.

   | Object | On the list of `write` | Not on the list |
   | --- | --- | --- |
   | Namespace | create | its settings, delete, issuer, identity provider, IP allowlist |
   | Collection | create, update | delete, access |
   | Unit | the unit setting `reviewRequests` | executor, pool, code location, steps, write-back, collection, access, sharing, transfer, delete, attachments |
   | Runner pool | create, update of the name and the size | join tokens, source filter, protected branches |
   | Notification destination | create, update, delete | the value of its secret |
   | Role, grant, group, principal | none | all writes. No grant write in the first release |
   | Gate, approval rule, ownership rule | none | all writes. No approval rule edit and no ownership rule edit in the first release |

   The pool, the code location and the steps of a unit decide which code runs with the
   credentials of this unit. The collection decides its access and its profiles. So a job
   that could change them could take the rights of another unit.

   The lists name routes and fields too, not only actions, because one action can guard
   a safe field and a dangerous field. An action, a route or a field that is not on the
   list is refused, also a new one.
   These are never on a list: each write that makes a credential or an act-as right
   (access tokens, trust rules, SCIM tokens, join tokens of runners, issuer keys), the
   start, the cancel and the approval of a job, each write of state, and the open, the
   save and the attach of a profile.

   Today the create of a namespace gives its creator the role `namespace-admin` on it.
   A create with this token makes no such grant, also not for the `write` principal. At
   first only the people with a grant on the installation can administer the new
   namespace. One of them gives the first grant on it. The answer of the create says so.
4. **The token.** The server issues a separate stored access token of the principal, of
   a kind of its own. It is not the job token. Its credential value is
   `job-login-token` (ADR 240), so a gate and an approval rule can tell it from a
   person. It is not a JWT of the issuer of a namespace, so ADR 204 decision 7 and ADR
   284 decision 3 do not change. It lives for 15 minutes, and the launcher renews it
   as ADR 203 decision 7 says. The server refuses it immediately when the launcher
   loses its claim, when the job is canceled, when the phase ends, when the principal
   is disabled, and when the attachment authority loses the act-as right. Each request
   checks all of this, so no cleanup job is a condition for it.
5. **Only the launcher gets it.** Only the launcher opens the block, through its job
   session. The only output is the file of decision 9. No expression, no export, no
   other block and no importing profile can read it, so a profile cannot send it to
   another place. A direct open and an open with a job token leave the block out, and
   the answer names it. The other values of the profile open as usual.
6. **The right to use the block.** A person needs `principal:manage-tokens` on each
   configured principal, both when the block names both, to bring the block into a
   revision or to a unit: a save, a rollback, a tag move, a draft, an import and an
   attachment. Each configured principal must also fit inside the reach of this
   person (ADR 70 decision 2). The server checks these rules again for the attachment
   authority at each open and at each renewal. The access review and the reach count
   this person as a principal that can act as each configured principal. A person who
   attaches the block to a unit also holds `profile:attach` and `profile:open` on the
   profile and `unit:manage` on the unit.
7. **Code that is not trusted gets no token.** A plan of a branch that is not protected
   does not open the block, as in ADR 409. This also holds when the namespace sets the
   value `read` of ADR 405. The block cannot have the two flags of ADR 413, so no review
   unit gets a token. The server issues the `write` token only when a person approved
   the plan of this job. A job that needs no approval, for example a `refresh`, gets no
   `write` token, and the open names the apply phase and the missing approval. A unit
   with no approval rule has no approval, so it gets no `write` token too, and the open
   names the apply phase and the missing approval rule. With `authorMayApprove` (ADR
   225) the approver can be the author of the change. A change that needs a fresh
   authentication fails with `mfa.fresh-step-required`, as ADR 270 decision 7 says.
8. **The records.** The issue of the token writes an audit entry with the job, the
   phase, the profile, its revision, the attachment authority and the principal. Each
   later entry names the principal as the subject, and the job in a field of its own.
   This is not the job field of a job token: the services refuse an access change with
   that field (ADR 462 decision 7). A refused open, a renewal, and a request that the
   lists of decision 3 refuse also write an entry.
9. **The provider block is empty.** The person writes `provider "opendustpan" {}`. The
   launcher writes the token to a file on its memory-backed volume. It gives the path in
   the variable `DUSTPAN_MANAGEMENT_TOKEN_FILE`, not the token. The same file holds the
   origin of the installation: scheme, host and port. The provider sends the token
   only to this origin, compares it exactly, and follows no redirect to another one.
   This check protects against a wrong module and not against hostile code, which can
   read the file. The provider uses the job token to read profiles. The Pulumi build
   of the provider does the same. The attributes `token` and `token_file` of the block
   come first, as in ADR 209 decision 4.
10. **The error with no credential.** When the plan phase lacks its `read` credential
    or the apply phase lacks its `write` credential, the provider sends no request with
    the job token. It also sends no request with the other principal. The error names
    the phase that lacks the credential and the reason: no block, a missing principal
    of that phase, code that is not trusted, or a missing approval. Then it names who
    can attach or change the block. With no block, it says:

    ```text
    This job has no credential to manage OpenDustpan in the plan phase. The job token
    cannot do this. A person with profile:attach and profile:open on the profile,
    unit:manage on the unit, and principal:manage-tokens and reach on each configured
    principal can attach a profile with the block login/opendustpan to this unit.
    ```

    For the apply phase, the text names the apply phase. For a missing principal of a
    phase, the text names the phase and the field to add to the block.

## Example: manage OpenDustpan from a job

This example needs the parts that the context lists as missing.

1. An administrator makes two service principals of the installation: `iac-plan` with a
   role that reads, and `iac-apply` with a role that writes. A service principal of a
   namespace cannot get grants outside it (ADR 67 decision 7), so it does not fit here.
2. A person saves the profile `platform/opendustpan`. They need `profile:write` and
   `profile:open` in the namespace, and the right of decision 6 on both principals. The profile has only this
   block:

   ```yaml
   schemaVersion: 1
   providers:
     opendustpan:
       use: login/opendustpan
       with:
         read: <ID of iac-plan>
         write: <ID of iac-apply>
   ```

3. The person attaches the profile to the unit `platform/access`. They need
   `profile:attach` and `profile:open` on the profile, `unit:manage` on the unit, and
   the right of decision 6 on both principals.
4. The module of the unit has the provider block of the example in ADR 462, and the
   resources that it manages:

   ```hcl
   resource "opendustpan_collection" "payments" {
     namespace = "payments"
     name      = "production"
   }
   ```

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
- The code of an approved apply has the rights of the `write` principal, within the list
  of decision 3, until the phase ends. A change that it made stays after the job. A person
  approved the plan, but the code can do other changes than the plan shows.
- A person who can push code to the unit can use both principals within these limits.
  When the profile is attached to a namespace or a collection, this is each person who
  can push code to a unit in it, or make one.
- A resource that makes access tokens, grants, approval rules or ownership rules does
  not work in a job in the first release.
- The change that builds this adds the guide page with the example above.
- Only service principals of the installation fit. So a namespace administrator cannot
  set this up alone: an administrator of the installation makes the two principals.
