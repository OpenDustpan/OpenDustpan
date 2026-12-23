Decision: ADR 369 decisions 4 and 5. Milestone 8 follow-up.

Issue: #4453.

## Why

**Persona: site administrator.** An organization has non-human accounts in its identity provider, for example `system-deploy`. Such an account can sign in to the console and then counts as a person. The administrator needs each one to be a service principal with grants and an owner, and with no console session. The organization may have no group to key on, so a name pattern must work, and the pattern must never grant a right.

The user path that this change makes work:

1. **API.** The administrator previews the glob `system-*` with `POST /api/server/service-classification-rules/preview`. The answer lists the 3 existing persons that match, their count, a digest, and the number of persons whose username the server does not know. Nothing changes.
2. **API.** The administrator creates the rule with `existingPrincipals: skip`. The 3 persons stay persons, and the answer lists them.
3. **Sign-in.** The new account `system-release` signs in. The server makes a principal of the kind `service`, refuses the console session and writes an audit entry with the rule.
4. **API.** The administrator gives the service principal a grant and an owner, and makes a service token for it.
5. **API.** The access review lists the principal, its owner and the rule that classified it.
6. **API.** A rule matched a person by mistake. The administrator deletes the classification with a reason, and the person signs in again.
7. **Docs page.** The NEW file `docs/guides/external-service-principals.md` gives these steps.

Errors that the person may see, and the step that helps:

| Error | What the answer says | The step that helps |
| --- | --- | --- |
| The rule matches existing persons, and `existingPrincipals` is `refuse` or missing. | 409 `principal.reclassify-refused` (NEW) with the count and the preview route. Nothing changes. | Preview, then send `skip`. |
| The glob is `*` alone or has a character that is not allowed. | 400 `principal.classification-invalid` (NEW) with the field. | Correct the glob. |
| `existingPrincipals` has another value. | 400 `principal.classification-invalid` with the two values. | Send `refuse` or `skip`. |
| A service principal signs in to the console. | 403 `sign-in.refused` (the code of main). The audit entry gives the reason. | `GET /api/server/principals/{id}` |
| A new account has no username while a rule exists. | 403 `sign-in.refused`. The audit entry names the missing username and the provider. | Set the attribute or the scope that gives the username. |

## What changes

- NEW stored classification rules of the installation. A rule holds a glob on the external username. NEW routes `/api/server/service-classification-rules` (list, create), `/{id}` (read, update, delete) and `/preview`.
- NEW field `existingPrincipals` on create and update: `refuse` (the default) or `skip`.
- NEW stored values of a principal: the last external username, the classification (rule, time, actor) and the owner. The API and the access review show them.
- A sign-in classifies a new account that matches a glob, and an existing person whose username changed into a glob.
- A classification ends the console sessions, revokes the personal tokens and ends the memberships that the identity provider gave. The sign-in factors stop working, and their records stay.
- NEW route `DELETE /api/server/principals/{id}/classification`, with a reason. It makes the principal a person again.
- NEW field `ownerId` on `PATCH /api/server/principals/{id}` for a service principal of the installation.
- An LDAP sign-in gives a username only when the configuration names an attribute for it. The name that the person typed is not such a username.
- A docs page.

Out of scope:

- Rules on a claim, an LDAP group or an OU, and the values `confirm` and `apply`: the change `classify-by-claims-and-apply`.
- Principals that a token exchange makes, the rules of a namespace and the automated event sources: the change `external-principals-from-exchange`.
- SCIM.

Depends on:

- none

## Usability

Where the path still costs the person time or surprises them:

- A glob that matches a person by mistake refuses the next first sign-in of this person. The audit entry names the rule, and one request corrects it.
- A rename out of the pattern does not make the account a person again. The docs page says so.
- The server learns a username only at a sign-in. After the upgrade it knows none, so each preview shows the number of persons with no known username.
- A rule changes no existing person at the write. An administrator who wants that disables the person, or waits for `classify-by-claims-and-apply`.

## What main already does

- A subject of an identity provider is `<provider ID>:<stable ID>`, and `SignInPrincipal` finds the principal by it. (`pkg/principal/service.go (Service.SignInPrincipal)`)
- A sign-in refuses each principal that is not a person, a break-glass account and a temporary administrator with `ErrNotSignInTarget`. (`pkg/principal/service.go (Service.SignInPrincipal)`)
- The assertion of a sign-in has the username of the identity provider. (`pkg/session/method.go (Assertion.UserName)`)
- LDAP gives the typed name when the configuration names no attribute. (`internal/ldapauth/method.go (Method.assertion)`)
- The refusal of a sign-in has the code `sign-in.refused`. (`internal/errcode (SignInRefused)`)
- The store refuses a change that leaves no site administrator who can sign in. (`internal/store/sqlite`, `internal/store/postgres (guardSiteAdministrator)`)
- No classification rule, no stored username and no owner exists. Proof: `rg -n -i 'classification_rule|external_username' pkg internal --glob '*.sql'` gives no line.

## ADR check

Each quote is copied from the file in `docs/adr/`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 369: The actor of a job: trust rules, conditions on token claims, and external service principals** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current), 4 (current), 5 (current).
- Changed by: ADR 370 changes; ADR 378 extends decision 1. Chain to the end: ADR 370, ADR 378.
- Current rule: this ADR, with ADR 370, 378.
- Quote: "It is keyed by its stable external ID (for example the GitLab user ID, or the LDAP `entryUUID` or `objectGUID`), never by its name (ADR 362 decision 1)."
- Quote: "A glob only classifies. It never grants."
- Quote: "A rename that leaves the pattern does not make a service principal a person again."
- Quote: "`refuse`: the default."
- Quote: "A schedule that a person owns never takes the identity or the rights of that person. This is a hard check in code."
- Quote: "`skip`: the rule applies only to new accounts. The existing matches stay as they are, and the answer lists them."
- Quote: "A preview route (a dry run) answers the principals that a rule would classify again, their count and the digest of the set, and changes nothing."
- Effect: This change builds the glob of decision 4 for the rules of the installation, and the values `refuse` and `skip` of decision 5. The change `classify-by-claims-and-apply` builds the claim and LDAP rules and the values `confirm` and `apply`. The change `external-principals-from-exchange` builds decision 3 item 2, the principals of an exchange and the rules of a namespace.
- The guard of main that keeps one site administrator who can sign in refuses a classification, as it refuses each other change. This is no new exception to decision 5: this change has no write that classifies an existing principal.
- Conflict: none.

**ADR 215: The namespace is the tenant, and OpenDustpan Cloud is multitenant** (owner-tagged (all decisions)).

- Decisions that apply: 10 (current), 12 (current).
- Changed by: ADR 248 changes decision 21. Chain to the end: ADR 248.
- Current rule: this ADR, with ADR 248.
- Quote (decision 10): "The installation setting `identity.principalHome` has two values"
- Quote: "The server never links two principals on a matching email address or a matching subject (ADR 216 decision 9)."
- Effect: the rules of this change belong to the installation and classify only principals of the installation. No principal gets a second one.
- Conflict: none.

**ADR 216: Namespace administration and operator scope** (owner-tagged (all decisions)).

- Decisions that apply: 9 (current).
- Changed by: ADR 273 and ADR 393 change decision 8; ADR 407 extends decision 6. Chain to the end: ADR 273, ADR 393, ADR 407.
- Current rule: this ADR, with ADR 273, 393, 407.
- Quote: "A subject is unique only in its home and its identity provider."
- Effect: the subject of main is `<provider ID>:<stable ID>`, and it is the external key. This change adds no second key.
- Conflict: none.

**ADR 354: Agent principals, delegation and the kind agent** (owner-tagged (all decisions)).

- Decisions that apply: 6 (current), which takes over RFC 121 decisions 4 and 16.
- Changed by: ADR 402 changes decisions 3 and 6; ADR 402 and ADR 406 extend decision 2. Chain to the end: ADR 402, ADR 406.
- Quote (RFC 121 decision 4): "When the last active sponsor is disabled or deleted, the server writes an audit entry, notifies the members of the fallback group, and flags the agent in the access review."
- Quote (RFC 121 decision 16): "A delegation and its work stop at the next resolve when any of these happens: the person revokes it, it expires, the agent is disabled or deleted, or the person is disabled, deleted, removed by SCIM or terminated by the identity provider"
- Effect: a service principal is no person, so it sponsors no agent and delegates nothing. The audit entry of a classification names the agents that it leaves with no active sponsor. Main has no days of grace, and this change adds none.
- Conflict: none.

**ADR 67: Who creates and administers a service principal** (not owner-tagged).

- Decisions that apply: 1 (extended), 6 (changed), 7 (changed).
- Changed by: ADR 70 changes decisions 2, 3, 4 and 5; ADR 70 extends decision 6; ADR 210 changes; ADR 215 changes decision 7; ADR 369 extends decisions 1 and 6. Chain to the end: ADR 70, ADR 210, ADR 215, ADR 369.
- Current rule: this ADR, with ADR 70, 210, 215, 369.
- Quote: "Making a service principal of the installation is an administration action."
- Quote: "The access to a service principal is visible."
- Effect: a rule of the installation needs `server:manage-principals`. The access review lists each classified principal with its owner and its rule.
- Conflict: none.

**ADR 362: Owner decisions of 8 November 2026** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: ADR 363 extends decision 2; ADR 424 and ADR 435 extend decision 1. Chain to the end: ADR 363, ADR 424, ADR 435.
- Current rule: this ADR, with ADR 363, 424, 435.
- Quote: "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it."
- Effect: the principal keeps its key, the subject with the stable ID. The username is a label that the glob reads. A rule is named by its ID.
- Conflict: none.

**ADR 270: Manage OpenDustpan as code with a CLI and two providers** (owner-tagged: decisions 1 to 3).

- Decisions that apply: 6 (current), 8 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "A create never adopts an existing object."
- Quote: "Every update and delete sends `If-Match`. The server does not reconcile."
- Effect: The rule routes take `If-Match`. The value of `existingPrincipals` stays the same between two runs, so a provider stays idempotent.
- Conflict: none.

**ADR 250: Defense in depth for security code** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: ADR 382 extends decision 3; ADR 396 extends decision 5. Chain to the end: ADR 382, ADR 396.
- Current rule: this ADR, with ADR 382, 396.
- Quote: "Each layer must stop the attack alone, without help from the others."
- Effect: the constructor, the store, the sign-in and the handler each refuse alone, each with its own hostile test.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which action writes a rule? `server:manage-principals` (ADR 67 decision 1). ADR 369 records this choice under "Not decided here".
- Is a glob of `*` alone refused? Yes, as decision 4 says.
- What does a sign-in do for a new account with no username while a rule exists? It refuses, because the server cannot know the kind. An existing person with no username continues to sign in.
- Is the first username that the server reads a rename? No. A person who signed in before the upgrade stays a person, and the preview counts this person.
- What happens when the classification would end the last site administrator who can sign in? The guard of main refuses the change. The server refuses the sign-in too, writes the denial, and the principal stays as it is.
- Which rights does a classified person keep? The grants of the principal. The memberships that the identity provider gave end, because no later sign-in would correct them. The audit entry gives both numbers.
- How does a service principal of an account get access? With a service token, as each service principal of the installation.

Drafted by the PM from ADR 369. Divided on 2026-12-23.
