Decision: ADR 369 decision 3. It waits for an answer.

Issue: #4453.

## Why

A CI job of a service account exchanges its token through a trust rule. The trust rule names one principal, so an administrator makes a service principal for each account by hand. An account that the source blocked can still exchange a token until its token expires.

The change `external-service-principal` classifies accounts that sign in. This change is for accounts that only exchange a token.

## What changes

- A trust rule can name the claim that holds the stable external ID, in place of one principal. The exchange then finds or makes the service principal of this account in the namespace. The principal has no grant.
- A limit on the number of principals that one trust rule makes. The default is 100.
- Each exchange of such a rule reads the account in its source. A blocked account, or a read that fails, gives no token.
- Classification rules of a namespace, with routes under `/api/dustpan/v1/namespaces/{namespace}/`.
- A hard check: a token of an automated source never acts as a person.
- Tokens for the external service principals of the installation, when the owner answers question 2.

Out of scope: a trust rule in person mode.

Depends on the change `external-service-principal`.

## Usability

- The first job of a new account works only after an administrator gives the new principal a grant. The error names the principal.
- The access review lists each principal that a trust rule made, also with no owner.

## What main already does

- A trust rule names one principal by its ID, and the principal is a service principal of the same namespace. (`pkg/trustrule/trustrule.go (Rule.PrincipalID)`, `internal/trustrulesvc/exchange.go (Exchanger.checkGrant)`)
- A refused exchange answers 401 `trust-rule.no-match`. (`internal/trustrulesvc`)
- Main has no path where an exchange gives a person. (`internal/trustrulesvc/exchange.go (Exchanger.checkGrant)`)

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
- Effect: This change builds decision 3 items 2 and 3 for a token exchange, and the rules of a namespace of decision 4.
- Conflict: none. Decision 3 names the automated sources, and no ADR gives the values of each issuer. See the open question.

**ADR 215: The namespace is the tenant, and OpenDustpan Cloud is multitenant** (owner-tagged (all decisions)).

- Decisions that apply: 12 (current).
- Changed by: ADR 248 changes decision 21. Chain to the end: ADR 248.
- Current rule: this ADR, with ADR 248.
- Quote: "The server never links two principals on a matching email address or a matching subject (ADR 216 decision 9)."
- Effect: An account has one principal in each home. The key of the principal holds the home, and no answer in one home names the principal of another home.
- Conflict: none.

**ADR 216: Namespace administration and operator scope** (owner-tagged (all decisions)).

- Decisions that apply: 9 (current).
- Changed by: ADR 273 and ADR 393 change decision 8; ADR 407 extends decision 6. Chain to the end: ADR 273, ADR 393, ADR 407.
- Current rule: this ADR, with ADR 273, 393, 407.
- Quote: "A subject is unique only in its home and its identity provider."
- Effect: Main has one unique index on the subject for the whole installation. This change does not change the index. The subject of a principal of an external account of a namespace holds the ID of the principal, so two homes never conflict.
- Conflict: none.

**ADR 54: Workload identity: OIDC and JWT token exchange, and mTLS** (not owner-tagged; its context quotes the owner on workload identity).

- Decisions that apply: 5 (changed), 6 (changed).
- Changed by: ADR 69 extends; ADR 70 changes decisions 5 and 8; ADR 204 changes decision 3; ADR 222 extends decision 5; ADR 223 extends decision 5; ADR 284 changes decision 3; ADR 369 changes decision 6; ADR 407 extends. Chain to the end: ADR 69, ADR 70, ADR 204, ADR 222, ADR 223, ADR 284, ADR 369, ADR 407.
- Current rule: this ADR, with ADR 69, 70, 204, 222, 223, 284, 369, 407.
- Quote: "A trust rule belongs to one namespace."
- Quote: "The principal is not a person."
- Effect: The exchange keeps the rules of decision 5. It gives the kind of actor of ADR 369 decision 3 in place of decision 6 alone.
- Conflict: none.

**ADR 67: Who creates and administers a service principal** (not owner-tagged).

- Decisions that apply: 1 (extended), 6 (changed), 7 (changed).
- Changed by: ADR 70 changes decisions 2, 3, 4 and 5; ADR 70 extends decision 6; ADR 210 changes; ADR 215 changes decision 7; ADR 369 extends decisions 1 and 6. Chain to the end: ADR 70, ADR 210, ADR 215, ADR 369.
- Current rule: this ADR, with ADR 70, 210, 215, 369.
- Quote: "Making a service principal of the installation is an administration action."
- Quote: "The access to a service principal is visible."
- Effect: A classification rule of the installation needs `server:manage-principals`. A rule of a namespace needs `namespace:manage-principals`. The access review lists each external service principal with its owner and its rule.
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

1. (Owner) Which claim values of each issuer are an automated source? Decision 3 names the sources: a schedule, an API trigger, a pipeline that another pipeline started, and a token with no user. No ADR maps them to `event_name` of GitHub Actions or to `pipeline_source` of GitLab.
   - **A (recommended).** An allowlist of the values that a person starts, for each issuer. Each other value counts as automated. The list is in the catalog of code rules.
   - **B.** The check comes with the trust rule in person mode, because main has no path to a person today.
2. (Owner) How does an external service principal of the installation get a token? Decision 3 says that its life follows the source, and that each exchange checks the account. A service token has no exchange.
   - **A (recommended).** Only through an exchange that checks the account. The refusal of a service token stays.
   - **B.** An administrator can make a service token. A blocked account then keeps its access until the token expires or a person revokes it.
