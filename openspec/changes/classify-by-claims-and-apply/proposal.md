Decision: ADR 369 decisions 4 and 5. It waits for the owner.

Issue: #4453.

## Why

The change `external-service-principal` classifies by a glob, and only at a sign-in. An administrator whose identity provider marks service accounts with a claim, an LDAP group or an OU cannot use this mark. The administrator can also not change the existing persons with one write.

This change waits for the answers of the owner. Nobody builds it before that.

## What changes

- A rule on a claim of the token, an LDAP group or an LDAP OU, by its stable ID.
- The values `confirm` with `expectedDigest`, and `apply`, of `existingPrincipals`.
- NEW error codes `principal.reclassify-stale` and `principal.reclassify-limit`, both 409.

Depends on the change `external-service-principal`.

## Usability

- The preview of a claim rule says "not known until the next sign-in" and gives a number, never 0 names with no reason.
- A write with `confirm` needs a preview first. A provider sends the digest at the apply.

## What main already does

- The checks of one condition on a claim are shared. (`internal/claimcond`)
- LDAP gives the groups of a person by their stable ID at a sign-in. (`internal/ldapauth`)
- Main stores no claims and no groups of an account. Proof: `rg -n 'claims' internal/store --glob '*.sql'` gives no table of the claims of a person.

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
- Effect: This change builds the rest of decisions 4 and 5: the rules on a claim, an LDAP group or an OU, and the values `confirm` and `apply`.
- Conflict: yes, in three points. The server stores no claims and no groups. So a preview cannot give "the principals that a rule would classify again", and `apply` cannot classify "each existing principal that matches at the time of the write". Decision 5 names no exception for the last site administrator, a break-glass account or a temporary administrator. The decisions have the mark of the owner, so the owner answers.

**ADR 362: Owner decisions of 8 November 2026** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: ADR 363 extends decision 2; ADR 424 and ADR 435 extend decision 1. Chain to the end: ADR 363, ADR 424, ADR 435.
- Current rule: this ADR, with ADR 363, 424, 435.
- Quote: "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it."
- Effect: an LDAP group and an OU are named by a stable ID.
- Conflict: none.

**ADR 250: Defense in depth for security code** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: ADR 382 extends decision 3; ADR 396 extends decision 5. Chain to the end: ADR 382, ADR 396.
- Current rule: this ADR, with ADR 382, 396.
- Quote: "Each layer must stop the attack alone, without help from the others."
- Effect: the constructor, the store, the sign-in and the handler each refuse alone, each with its own hostile test.
- Conflict: none.

## Open questions

1. (Owner) The server does not store claims or groups. What does the preview of a rule on them answer?
   - **A (recommended).** The number of persons that the rule may match, with "not known until the next sign-in". `refuse` and `confirm` are refused while such a person exists.
   - **B.** The server stores the claims and the groups of each person at a sign-in. This stores more personal data.
2. (Owner) When does `apply` of such a rule classify a person?
   - **A (recommended).** At the next sign-in. A write with `skip` reaches only accounts that are new after the write.
   - **B.** Such a rule has no `apply`.
3. (Owner) What does a write do that would classify the last site administrator, a break-glass account or a temporary administrator?
   - **A (recommended).** The server refuses the whole write with an audit entry.
   - **B.** The server leaves out this principal and classifies the others.
4. (Owner) Does `apply` leave out the existing service principals?
   - **A (recommended).** Yes, because their kind does not change.
   - **B.** No. The rule then labels them, and the record keeps the previous kind.

The answers go into an ADR before this change is built.
