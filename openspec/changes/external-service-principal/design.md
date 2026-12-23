## Context

ADR 369 decision 4 lets a glob on the external username make an account a service principal. A wrong classification gives a machine a console session, so this is security code. The types and the decisions are in `internal/serviceclass`, which has no store.

## Decisions

1. **The subject is the key.** The subject of a principal is `<provider ID>:<stable ID>`. A lookup uses only the subject. The username is a label that the server stores at each sign-in, after the decision.
2. **A rule holds one glob.** A glob has 1 to 64 bytes of ASCII letters, digits, `-`, `_`, `.`, `@` and `*`, and at least one byte that is not `*`. The match compares exact bytes, with no case folding and no Unicode normalization. Only `NewGlob`, `CreateRule`, `Update` and `StoredRule` make these values.
3. **A sign-in decides.** `ClassifyNew` decides for a new account and `ClassifySignIn` for a stored principal.
   - A new account that a glob matches becomes a service principal in the transaction that makes it. It is never a person before.
   - A person whose stored username matches no glob of a rule, and whose new username matches it, becomes a service principal.
   - A rename between two names of one glob changes nothing, and a rename out of a glob changes nothing.
   - A person with no stored username is not renamed. The sign-in stores the username, and the person stays a person.
   - An evaluation that fails refuses the sign-in. A new account with no username is refused while a rule exists.
4. **A rule that the server cannot read.** The list answers the other rules and marks this one with its ID, and an administrator can delete it. Until then, a new account is refused, and an existing principal signs in. So a corrupt row stops no administrator.
5. **`existingPrincipals`.** The store reads the persons with a username in the transaction of the write and calls `Rule.CheckExisting`. `refuse` with a match gives 409 and changes nothing. `skip` writes the rule and answers the matches. No value changes an existing person. An update with the same glob counts as a write, so it needs `skip` when persons match.
6. **The preview.** It runs the same computation in a read-only transaction. The digest is the SHA-256 of the glob and the sorted principal IDs, each with its length. The answer gives the number of persons with no known username, so that nobody reads "none". The answer has at most 1,000 IDs and says when it has fewer than the count. The read of the store has pages of a fixed size.
7. **One order for a rule write and a first sign-in.** Both take the same lock in their transaction: the row lock of the rule set on PostgreSQL, and the write transaction on SQLite. A sign-in that starts after the commit of a rule sees the rule. A sign-in that commits first is in the set that the rule write reads.
8. **What a classification does.** In one transaction, the store sets the kind, writes the classification, ends the console sessions, revokes the personal tokens, ends the memberships with the source of the provider, and writes the audit entry. The entry names the rule and gives the number of sessions, tokens, memberships, remaining groups and grants, and the IDs of the agents that it leaves with no active sponsor.
   - The sign-in factors stay. The sign-in refuses each principal that is not a person, so they do not work.
   - The guard of the last site administrator runs in the same transaction. On its refusal nothing changes, the sign-in is refused, and the server writes the denial.
   - A break-glass account and a temporary administrator never reach a rule, because `SignInPrincipal` refuses them. The store refuses them too.
9. **A person again.** Only `DELETE /api/server/principals/{id}/classification` changes a classified principal to a person. It needs `server:manage-principals`, a reason of 1 to 500 characters, and a caller whose reach covers the reach of the principal. The store checks the reach in the transaction. Ended sessions, revoked tokens and ended memberships stay ended. The factors work again, and the answer gives their number. A service token of the principal is revoked, because a person has no service token.
10. **The owner.** `ownerId` names an enabled person of the installation. It gives no right. The access review shows a classified principal with no owner, and an owner who is disabled.
11. **A delete of a rule** keeps the classifications that it made. The record keeps the ID of the rule.

## Structure

- `Glob`, `Rule`, `Classification` and `Principal` have unexported fields and checked constructors. A rule that matches every account, and a break-glass account with a classification, cannot exist.
- `Decision` is a value with one of three outcomes. An error is no outcome, so a caller cannot read it as "person".
- The port has one method for the first sign-in and one for the later one. Both take the decision as a function that runs inside the transaction. So no caller can store a person and classify it later.
- No custom analyzer and no new tool (ADR 364).

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Constructor (`internal/serviceclass`) | Grammar of the glob, exact bytes, checked rows. | `TestRuleHostile`: `*`, `**`, a newline, 65 bytes, a Cyrillic letter, another case. |
| Store (both dialects) | Kind, break-glass, temporary administrator, guard of the last site administrator, reach, lock. | `serviceclasstest.RunClassification`, `serviceclasstest.RunRules`, `TestClassificationConstraints`. |
| Backup and restore | The kind and the classification of each staged row agree. | `TestCheckStagedClassifications`. |
| Sign-in (`internal/signinsvc`) | No session for a service principal, also when the store answers one. | `TestServicePrincipalNoSession`. |
| LDAP (`internal/ldapauth`) | No typed name as a username. | `TestAssertionLeavesOutTheTypedName`. |
| HTTP handler (`internal/api/server`) | Strict body, allowlist of values, the action, `If-Match`. | `TestServiceClassificationRoutesHostile`. |

## Risks

- A person can choose the username at some identity providers. A person can so become a service principal and lose the own session. A person can also choose a name outside the glob and stay a person. So a glob is a help for the administrator and no protection against a hostile account. The docs page says so.
- A provider that gives no username stops each new account while a rule exists. The rule write answers the providers that give none, when the configuration shows it.

## Contract

Every name below is NEW, except the types that `internal/serviceclass` has already.

| Method and path | Action | Answer |
| --- | --- | --- |
| `GET /api/server/service-classification-rules` | `server:read-access` | 200 with the rules |
| `POST /api/server/service-classification-rules` | `server:manage-principals` | 201 with the rule and the matches |
| `POST /api/server/service-classification-rules/preview` | `server:manage-principals` | 200 with the IDs, the count, the digest and `unknownUsernames` |
| `GET /api/server/service-classification-rules/{id}` | `server:read-access` | 200 with the rule and its `ETag` |
| `PUT /api/server/service-classification-rules/{id}` | `server:manage-principals` | 200; needs `If-Match` |
| `DELETE /api/server/service-classification-rules/{id}` | `server:manage-principals` | 204; needs `If-Match` |
| `DELETE /api/server/principals/{id}/classification` | `server:manage-principals` | 200 with the number of factors that work again |

- Port `serviceclass.Store`, suite `internal/serviceclass/serviceclasstest`, adapters in both SQL stores.
- Table `service_classification_rules`: ID, glob, `existing_principals`, owner, creator, times, revision.
- Table `external_principals`: `principal_id` (primary key, foreign key), `username`, `classification_rule_id`, `classified_at_ms`, `classified_by`, `owner_id`. They are not columns of `principals`: more columns made the planner of PostgreSQL leave the primary key (`TestAccessByIDReadsUseThePrimaryKey`).
- Error codes: `principal.reclassify-refused` (409), `principal.classification-invalid` (400).
