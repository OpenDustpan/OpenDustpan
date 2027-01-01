## Context

ADR 369 decision 4 lets a glob on the external username make an account a service principal. A wrong classification gives a machine a console session, so this is security code. The types and the decisions are in `internal/serviceclass`, which has no store.

## Decisions

1. **The subject is the key.** The subject of a principal is `<provider ID>:<stable ID>`. A lookup uses only the subject. The username is a label that the server stores at each sign-in, after the decision.
2. **A rule holds one glob.** A glob has 1 to 64 bytes of ASCII letters, digits, `-`, `_`, `.`, `@` and `*`, and at least one byte that is not `*`. The match compares exact bytes, with no case folding and no Unicode normalization. Only `NewGlob`, `CreateRule`, `Update` and `StoredRule` make these values.
3. **A sign-in decides.** `ClassifyNew` decides for a new account and `ClassifySignIn` for a stored principal.
   - A new account that a glob matches becomes a service principal in the transaction that makes it. It is never a person before.
   - A person whose stored username matches no glob of a rule, and whose new username matches it, becomes a service principal.
   - A rename between two names of one glob changes nothing, and a rename out of a glob changes nothing.
   - A person record with no stored username that never signed in counts as a new account. An administrator made it before, for example for a provider that makes no accounts. The column `principals.last_sign_in_at_ms` of main says if it signed in.
   - A person with no stored username who signed in before is not renamed. The sign-in stores the username, and the person stays a person. When a rule matches the username, an audit entry names the rule.
   - An evaluation that fails refuses the sign-in. Decision 4 has the one exception. A new account with no username is refused while a rule exists.
4. **A rule that the server cannot read.** The list answers the other rules and marks this one with its ID, and an administrator can delete it. Until then, a new account is refused, also one with a person record that never signed in. A person who signed in before signs in (`ClassifyUnread`). So a corrupt row stops no administrator. The server does not store a changed username in this time, so the first sign-in after the repair still sees the rename. It writes an audit entry for each such sign-in. The table checks the form of the ID and of the revision, so the list always gives an ID and an `ETag` for the delete.
5. **A principal row that the server cannot read.** Only the sign-in of this account is refused, with an audit entry. The preview and the rule write count it in `unreadable` and go on. `DELETE /api/server/principals/{id}/classification` removes the row, with the same check of the reason and the reach. The principal is then a person with no known username and no owner.
6. **`existingPrincipals`.** The store reads the persons with a username in the transaction of the write and calls `Rule.CheckExisting`. `refuse` with a match gives 409 and changes nothing. `skip` writes the rule and answers the matches. No value changes an existing person. An update with the same glob counts as a write, so it needs `skip` when persons match.
7. **The preview.** It runs the same computation in a read-only transaction. The digest is the SHA-256 of the glob and the sorted principal IDs, each with its length. The answer gives the number of persons with no known username, so that nobody reads "none". The answer has at most 1,000 IDs and says when it has fewer than the count. The read of the store has pages of a fixed size.
8. **One order for a rule write and a sign-in.** A rule write takes a lock in its transaction. So does each sign-in that makes a principal or stores another username than before. It reads the rules after it has the lock. On PostgreSQL the lock comes after the lock of the audit scope, in each path, so that two paths cannot wait for each other. PostgreSQL uses one advisory lock of the transaction with a fixed key, so the lock works with no rule too. SQLite has one write transaction at a time. A sign-in that starts after the commit of a rule sees the rule. A sign-in that commits first is in the set that the rule write reads.
9. **What a classification does.** In one transaction, the store sets the kind, writes the classification, ends the console sessions, revokes the personal tokens and writes the audit entry. The insert of a token checks the kind of the principal in the same statement, so a request that started before gives no personal token. The entry names the rule and gives the number of sessions, tokens, groups and grants, the number of saved triggers, of running jobs and of waiting jobs, and the IDs of the agents that it leaves with no active sponsor.
   - A start that uses the rights of a saver with a classification is refused, with the record that main writes for a disabled saver. The save of a trigger reads the author again in its transaction and refuses a classified author too. A classification that the server cannot read stops the start and the save as well. The caller gets the answer of a fault, not of a missing permission, and the audit log gets a denied entry. On PostgreSQL each save takes the lock of the server audit scope first, as a classification does, so one of the two runs after the other. A trigger that runs as a service principal does not use the rights of the saver, so this rule does not change it. The check reads the classification, not the kind, and it is in the start and in the save only. The output reads of a job that runs stay.
   - A phase of a job that runs already goes on to its end, because a stop in the middle of an apply can damage the state. A job that waits for a runner, an approval or a state fails before its next phase, with a record that names the classification. The check is in the claim of a dispatched phase, beside the gates. The transaction of the claim reads the classification again. That read takes no lock, so on PostgreSQL a classification that commits between it and the commit of the claim does not stop this one phase, which then counts as a phase that runs already. The takeover of a running phase is not checked here, and each step of a running phase still gets its token. When the server cannot read the classification, it gives the claim back.
   - The sign-in factors stay. The sign-in refuses each principal that is not a person, so they do not work.
   - The guard of the last site administrator runs in the same transaction. It must not count a temporary administrator: the way back below makes one. On its refusal nothing changes, the sign-in is refused, and the server writes the denial. A delete of the rule needs no recent sign-in, so the token of `opendustpan host create-temp-admin` can do it.
   - A break-glass account and a temporary administrator never reach a rule, because `SignInPrincipal` refuses them. The store refuses them too.
10. **A person again.** Only `DELETE /api/server/principals/{id}/classification` changes a classified principal to a person. It needs `server:manage-principals`, a reason of 1 to 500 characters, and a caller whose reach covers the reach of the principal. The store checks the reach in the transaction. Ended sessions and revoked tokens stay ended, and the owner is removed. The removal also revokes each live token that another path left, and the entry has the number. The factors work again, and the answer gives their number.
11. **The owner.** `ownerId` names an enabled person of the installation, for an external service principal only. It gives no right. The access review shows a classified principal with no owner, and an owner who is disabled.
12. **No service token.** The store refuses a service token for a principal that has a row in `external_principals`, and so does the route. The form of the subject does not decide, because the API can make a service principal with a colon in its subject. The server cannot check the account in its source. The lookup of a token reads the same fact, so a live token that another path left does not authenticate, and the staged check of a restore refuses it.
13. **A delete of a rule** keeps the classifications that it made. The record keeps the ID of the rule.

## Structure

- `Glob`, `Rule`, `Classification` and `Principal` have unexported fields and checked constructors. A rule that matches every account, and a break-glass account with a classification, cannot exist.
- `Decision` is a value with one of three outcomes. An error is no outcome, so a caller cannot read it as "person".
- The port has one method for the first sign-in and one for the later one. Both take the decision as a function that runs inside the transaction. So no caller can store a person and classify it later.
- No custom analyzer and no new tool (ADR 364).

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Constructor (`internal/serviceclass`) | Grammar of the glob, exact bytes, checked rows. | `TestRuleHostile`: `*`, `**`, a newline, 65 bytes, a Cyrillic letter, another case. |
| Store (both dialects) | Kind, break-glass, temporary administrator, guard of the last site administrator, reach, lock, no token. | `serviceclasstest.RunClassification`, `serviceclasstest.RunRules`, `TestClassificationConstraints`. |
| Backup and restore | The kind and the classification of each staged row agree. | `TestCheckStagedClassifications`. |
| Sign-in (`internal/signinsvc`) | No session for a service principal, also when the store answers one. | `TestServicePrincipalNoSession`. |
| LDAP (`internal/ldapauth`) | No typed name as a username. | `TestAssertionLeavesOutTheTypedName`. |
| HTTP handler (`internal/api/server`) | Strict body, allowlist of values, the action, `If-Match`. | `TestServiceClassificationRoutesHostile`. |

## Risks

- A person can choose the username at some identity providers. A person can so become a service principal and lose the own session. A person can also choose a name outside the glob and stay a person. So a glob is a help for the administrator and no protection against a hostile account. The docs page says so.
- A provider that gives no username stops each new account while a rule exists. The docs page says which providers give none.
- The server learns a rename only at the next sign-in. Until then, the current session and the personal tokens of the person work.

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
- Error codes: `principal.reclassify-refused` (409), `principal.external-token` (409), `principal.classification-invalid` (400).
