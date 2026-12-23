# 465. A job manages OpenDustpan with the login block `login/opendustpan`

Status: proposed · 2026-12-22. The project owner did not decide yet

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

## Decision

This is the proposed text. Nothing is built from it before the project owner decides.

1. **The block.** `login/opendustpan` is a login block of a profile. It names two
   service principals by their stable IDs: `read` and `write`. Each one is optional. The
   IDs are literals, not expressions. The server refuses the same principal in both
   fields. It also refuses a service principal of a namespace and each principal that
   the server makes for itself.
   The unit attaches the profile (ADR 203 decision 5).
2. **The phase selects the principal.** The plan opens with the access `read` and gets
   a token of the `read` principal only. A phase that passed the apply decision opens
   with `write` and gets a token of the `write` principal only. When the principal of
   the phase is missing in the block, the open fails and names it. The server never
   uses the other one.
3. **The rights are stored grants.** The token can do what the grants of its principal
   allow, and nothing else. The starter of the job adds no right, also when the starter
   is an administrator. A person can list, audit and revoke these grants. Two fixed
   lists in the server are an upper limit, whatever the grants are:
   - **The `read` token** gets read actions only. A read of a secret value is not on
     the list. So the code of a plan changes nothing.
   - **The `write` token** gets the read actions and the writes of the table below.
     Open questions 2 and 3 can add to it.

   | Object | On the list of `write` | Not on the list |
   | --- | --- | --- |
   | Namespace | create, update | delete, issuer, identity provider, IP allowlist |
   | Collection | create, update | delete, access |
   | Unit | settings that give no access | access, sharing, transfer, delete, attachments |
   | Runner pool | create, update of the name and the size | join tokens, source filter, protected branches |
   | Notification destination | create, update, delete | the value of its secret |
   | Role, grant, group, principal | none | all writes. Open question 2 has the grants |
   | Gate, approval rule, ownership rule | none | all writes. Open question 3 |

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
4. **The token.** The server issues a stored access token of the principal, of a kind of
   its own. Its credential value is `job-login-token` (ADR 240), so a gate and an approval
   rule can tell it from a person. It is not a JWT of the issuer of a namespace, so ADR
   204 decision 7 and ADR 284 decision 3 do not change. It lives for 15 minutes, and the
   launcher renews it as ADR 203 decision 7 says. The server refuses it when the phase
   ends, when the job is canceled, when the launcher loses its claim, when the principal
   is disabled, and when the attachment authority loses the act-as right. Each request
   checks all of this, so no cleanup job is a condition for it.
5. **Only the launcher gets it.** Only the launcher opens the block, through its job
   session. The only output is the file of decision 9. No expression, no export, no
   other block and no importing profile can read it, so a profile cannot send it to
   another place. A direct open and an open with a job token leave the block out, and
   the answer names it. The other values of the profile open as usual.
6. **The right to use the block.** A person needs `principal:manage-tokens` on both
   principals to bring the block into a revision or to a unit: a save, a rollback, a tag
   move, a draft, an import and an attachment. Both principals must also fit inside the
   reach of this person (ADR 70 decision 2). The server checks both rules again for the
   attachment authority at each open and at each renewal. The access review and the
   reach count this person as a principal that can act as both.
7. **Code that is not trusted gets no token.** A plan of a branch that is not protected
   does not open the block, as in ADR 409. This also holds when the namespace sets the
   value `read` of ADR 405. The block cannot have the two flags of ADR 413, so no review
   unit gets a token. The server issues the `write` token only when a person approved
   the plan of this job. A job that needs no approval, for example a `refresh`, gets no
   `write` token, and the open names the missing approval. A change that needs a fresh authentication fails with
   `mfa.fresh-step-required`, as ADR 270 decision 7 says.
8. **The records.** The issue of the token writes an audit entry with the job, the
   phase, the profile, its revision, the attachment authority and the principal. Each
   later entry names the principal as the subject, and the job in a field of its own.
   This is not the job field of a job token: the services refuse an access change with
   that field (ADR 462 decision 7). A refused open, a renewal, and a request that the
   lists of decision 3 refuse also write an entry.
9. **The provider block is empty.** The person writes `provider "opendustpan" {}`. The
   launcher writes the token to a file on its memory-backed volume. It gives the path in
   the variable `DUSTPAN_MANAGEMENT_TOKEN_FILE`, not the token. The same file holds the origin of the installation: scheme,
   host and port. The provider sends the token only to this origin, compares it exactly,
   and follows no redirect to another one. This check protects against a wrong module and
   not against hostile code, which can read the file. The provider uses the job token to
   read profiles. The Pulumi build of the provider does the same. The attributes `token` and `token_file` of the block come
   first, as in ADR 209 decision 4.
10. **The error with no block.** When a resource needs a management credential and the
    job has none, the provider sends no request with the job token. It says:

    ```text
    This job has no credential to manage OpenDustpan. The job token cannot do this.
    Attach a profile with the block login/opendustpan to this unit.
    ```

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
- A resource that makes access tokens or trust rules does not work in a job.
- The change that builds this adds the guide page with the example above.

- Only service principals of the installation fit. So a namespace administrator cannot
  set this up alone: an administrator of the installation makes the two principals.

## Open questions for the project owner

1. May a job manage OpenDustpan through this block?
   - **Yes (recommended).** The team uses the provider in a job and copies no token. The
     risk: hostile code in an approved apply can change each object on the list of `write`
     within the grants of its principal.
   - **No.** A person runs the provider outside a job with their own access token, or a
     pipeline outside OpenDustpan runs it with a trust rule. There is no new risk in a job.
     The team loses the runs, the approvals and the history of OpenDustpan for this code.
     The likely result is a long-lived token that somebody copies into a job.
2. May a job write grants? A grant that an apply makes stays after the job. So hostile
   code in an approved apply can give a lasting right to another person.
   - **A. No grants (recommended for the first release).** A user of the provider can
     manage namespaces, collections, pools and destinations in a job. They lose teams and access as
     code in a job, which is a main use of such a provider. They run that part with
     their own access token outside a job.
   - **B. Grants with four limits.** The person who attached the block must hold each
     right that the grant gives. The grant never goes to one of the two principals of the
     block, or to a group that holds one. It never gives a right that makes credentials
     or grants. The plan and the approval show each grant, and the server refuses a
     grant that the approved plan does not show. A user can manage most access as
     code. They lose grants of administrators, and grants that are wider than the rights of the
     person who attached the block. The last limit needs a new part that reads the grants from the plan.
   - **C. All grants inside the reach of the `write` principal.** A user loses nothing.
     Hostile code can give each right of this principal to anybody, for good.
   The recommendation is A now, and B as its own decision when the provider manages grants.
3. May a job change approval rules and ownership rules? They are the first objects of the
   provider, together with the collection (ADR 270 decision 5). They also decide who
   approves the next apply, also the apply of this unit.
   - **No (recommended for the first release).** The provider manages these rules only
     outside a job. A user loses a part of the first objects in a job.
   - **Yes, but not for the unit of the job.** The server refuses a rule that covers the
     unit of the job or its collection or namespace. Hostile code can still weaken the
     approvals of other units.
   - **Yes, all.** Hostile code in one approved apply can turn off the approval of each
     later apply.
