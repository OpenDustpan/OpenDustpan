## Context

ADR 369 decisions 3 to 5 add external service principals, classification rules (a claim condition, an LDAP group or OU, or a glob on the external username) and the field `existingPrincipals`. Main has the kind `service` only for principals that the API makes with the source `local` (`pkg/principal/namespace.go:47`), no external ID apart from the subject, no owner and no classification. A wrong classification gives a machine a console session, or a person the rights of a machine, so this is security code (ADR 250).

## Decisions

1. **One classification type.** NEW type `serviceclass.Classification` has unexported fields: the ID of the rule, the time, the actor and the kind that the principal had before. Only `ClassifyNew` and `ClassifySignIn` make one from a rule, and `serviceclass.StoredClassification` reads one back from a row and checks it. The zero value is "not classified", which keeps the principal as it is. A principal record holds at most one. A delete of the classification gives the previous kind back. So a service principal that a rule only labeled never becomes a person.
2. **One rule type with three matchers.** NEW type `serviceclass.Rule` has unexported fields. Only `CreateRule`, `Update` and `StoredRule` make one. The matcher is one of: a claim condition (the checks of one condition of a trust rule, in the shared package `internal/claimcond`), an LDAP group or OU (by its stable ID), or a glob. A rule names no source: a glob matches a username of each source. An update never changes the scope of a rule.
   - A glob holds 1 to 64 bytes of ASCII letters, digits, `-`, `_`, `.`, `@` and `*`. It needs at least one byte that is not `*`, so `*`, `**` and `***` are refused. The match compares exact bytes, with no case folding and no Unicode normalization.
3. **The external key.** NEW type `serviceclass.Key` holds the source (for example `gitlab:<host>` or `ldap:<directory id>`) and the external ID. The source is in lowercase, so one source has one spelling. The ID of an LDAP account is a UUID in lowercase.
   - NEW type `serviceclass.StoredPrincipal` holds a principal with its key, its last external username, its classification and its owner. They are not fields of `principal.Principal`, so a plain create cannot store an external account without the rules. Its constructor refuses a row that no write makes: a break-glass account, an agent, a record that the server makes, and a person with a classification.
   - The pair is unique among the principals of one home that are not deleted: the installation, or one namespace. So a person of the installation and a service principal of a namespace can have the same account. A lookup uses the home and the pair, never the name. A refusal in one namespace never says that the account has a principal in another home.
   - Main has a unique index on the subject of each live principal of the whole installation (`principals_subject`). So the subject cannot hold the key: the second home would get a conflict, and the conflict would show the first one. A principal that the server makes for an account of a namespace gets the subject `external-<principal ID>`. The display name shows the username.
   - A rename changes only the display name and the matched name.
4. **What a rule does at a sign-in.** `serviceclass.ClassifySignIn` answers one of three outcomes: the principal is a person, a rule classified it now, or it is a service principal already.
   - A rule changes the kind of a person only. A principal of a namespace is never a person, so a rule changes no kind in a namespace. It labels each new account there.
   - A rename into a glob of a live rule classifies the person, with an audit entry. A rename between two names that match the same glob is not a rename into it, so a principal that an administrator made a person again stays a person. A rename out of it changes nothing. The service compares the stored username and the new one before it stores the new one.
   - A rule on a claim, an LDAP group or an OU applies at each sign-in and each token exchange. It applies to a person who is not older than the effective time of the rule, and to each person when the last write had `apply`. It does not apply to a person whom an administrator made a person again after the effective time.
   - The effective time moves only when a write changes the matcher or has `apply`. So a change of the owner alone reaches no other person. A write with `apply` also classifies a person whom an administrator made a person again. The docs page says so.
   - The store takes the time of each write in its transaction, with `serviceclass.WriteTime`. The time is later than the last write of the rule and than the last time when an administrator made a principal of the home a person again. So the order of the times is the order of the writes, also with two servers whose clocks differ.
   - A claim that is there and is not a string, a group ID that is not a UUID, and claims or groups that the server did not read make the sign-in fail. An account that no rule classified is a person, so an unknown fact must not look like "no match". A claim that is not there does not match. A claim rule never matches an account of an LDAP directory, and an LDAP rule never matches an account of another source.
   - Only the NEW route `DELETE /api/server/principals/{id}/classification` (main serves `/api/server/principals/{id}`; the `DELETE` on `/classification` is NEW) with the action of the rules and a reason gives the previous kind back. The ended sessions and the revoked personal tokens stay ended. The sign-in factors work again, because the kind refuses them and their records stay. The answer gives their number.
5. **`existingPrincipals`.** The store reads the set of existing principals that the rule would classify, in the transaction of the write, and calls `Rule.Reclassify` of `internal/serviceclass`. The set is the sorted list of the IDs of the persons that match. A service principal is not in the set, because its kind does not change. The digest is the SHA-256 of the scope, the matcher and the list, with the length of each part. So the digest of the preview of one rule confirms no other rule. The set of a rule of the installation holds the principals of the installation only. The set of a rule of a namespace holds the principals of that namespace only. A new or renamed account of a namespace reads the rules of both. The database keeps the username of an account and not its claims or its groups. So for a claim, an LDAP group or an OU rule, the server learns the matches at the next sign-in of each principal. The preview of such a rule says "not known until the next sign-in" and gives the number of principals that the rule may match. It never says 0 for them. In one transaction, the store:
   - writes the rule;
   - for `refuse` (or a missing value) with a non-empty set, refuses with 409 `principal.reclassify-refused`, the count and the preview route;
   - for `skip`, classifies nothing and answers the set;
   - for `confirm`, compares the digest of the current set with `expectedDigest`, and refuses with 409 `principal.reclassify-stale` on a difference;
   - for `apply`, classifies the current set;
   - for `refuse` and `confirm`, refuses a rule whose matches are not known while a person exists in its home, with 409 `principal.reclassify-refused`, the number and the two values that work (`skip` and `apply`);
   - for `confirm` and `apply`, refuses a set of more than 10,000 principals with 409 `principal.reclassify-limit`;
   - refuses to classify a break-glass account, a temporary administrator and the last site administrator, with an audit entry. The whole write then changes nothing;
   - for each principal that it classifies, ends the sessions, revokes the personal tokens and makes the sign-in factors unusable. It keeps the records of the factors and does not delete them;
   - writes one audit entry with the rule change, the value, the set and its count.

   A value that is not one of the four is refused with 400 before the transaction. The preview runs the same computation in a read-only transaction.
   A person who sponsors an agent and becomes a service principal counts as a disabled sponsor (RFC 121 decision 4). Main does not have the rest of that rule: the notification, the days of grace and the disable of the agent. So this change writes the IDs of the agents that it leaves with no active sponsor in the audit entry and in the answer of the write. It disables no agent.
6. **The kind at the exchange.** The exchange of `internal/trustrulesvc` gives the kind of actor of ADR 369 decision 3. A token whose event source is automated (a schedule, an API trigger, a pipeline that another pipeline started, a token with no user) never acts as a person, also when a rule would name a person. The list of automated values for each issuer kind is in the code rules catalog. An unknown value counts as automated (fail closed).
7. **An active account at each exchange.** The exchange reads the account in its source by its external ID. An inactive account, a read that fails or an answer that the server cannot read gives no token.

## Structure

- `Classification`, `Rule`, `Account` and `StoredPrincipal` with unexported fields and checked constructors: a glob of `*` alone, a rule with no scope, a classification with no rule, an account whose claims were not read, and a break-glass account with an external account cannot exist.
- The outcome of a sign-in is a value of its own. So "stays a person" and "is a service principal already" cannot look the same.
- The kind of a principal changes only through the classification service, so a person record cannot become a service principal by a plain update.
- The types are in the package `internal/serviceclass` and not in `pkg/principal`. No port of the SDK reaches them, and the SDK check refuses a public type that nothing reaches.
- No custom analyzer and no new tool (ADR 364).

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Rule store (both dialects, `internal/store/classificationstore`) | The scope of the fence, the revision, the decision in the transaction, the guards of one classification, the check of each stored row, and the check of a staged backup. | `serviceclasstest.RunClassification`, `serviceclasstest.RunExternalKey`, `TestCreateRuleClassifyGuards`, `TestCheckStagedClassifications`, `TestClassificationConstraints`. |
| Rule constructor (`internal/serviceclass`) | Glob grammar, at least one byte that is not `*`, exact bytes, claim checks reused. | `TestRuleHostile`: `*`, `**`, a glob with a newline, a 65-byte glob, a lookalike Cyrillic letter, `System-*` against `system-x`, a claim condition on `iss`. Each is refused or does not match. `TestUnknownFactsAreAnError`, `TestAccountHostile` and `TestStoredPrincipalHostile`: a claim that is a list, claims that were not read, and rows that no write makes. |
| Classification service (NEW package `internal/principalsvc`) | The four values, the digest compare, the set in one transaction, the rename direction. | `TestReclassifyModes`: no value with matches (409), `skip`, `confirm` with the right digest, `confirm` with a stale digest (409, nothing changes), `confirm` with the digest of another set (409), `apply`, an unknown value (400), a rename out of the pattern (stays service), a rename into it (becomes service), a person matched by mistake (loses the console session). |
| Exchange (`internal/trustrulesvc`) | The automated sources never act as a person; the account must be active. | `TestExchangeAutomatedNeverPerson`: a schedule token of a person, an API trigger, a pipeline started by a pipeline, a token with no user, an unknown event source, a rule that names a person for a schedule. `TestExchangeInactiveAccount`: an inactive account, a source that does not answer, a malformed answer. Each gives no token or a non-person actor. |
| Sign-in (`internal/signinsvc`) and HTTP handler | A principal of kind `service` gets no console session, MFA or break-glass. | `TestServicePrincipalNoSession`: a sign-in, an MFA enroll and a break-glass mark of a service principal. Each is refused with its code and an audit entry. |

## Risks

- A glob that matches a person by mistake removes the console access of that person. This is the safe direction, and the preview shows it before the save.
- A rule on a claim that is a list or a number, for example `groups`, makes each sign-in with that claim fail. A break-glass account signs in with no external account, so it can correct the rule. The docs page says so.
- A write that marks a principal with an external account as a break-glass account is refused, because the constructor refuses the row afterward.
- A source that is down blocks the exchanges of its accounts. This fails closed.

## Contract

Every name below is NEW. Main has none of them.

Types and functions (NEW package `internal/serviceclass`):

- `serviceclass.CreateRule(scope Scope, w RuleWrite, by string) (Rule, error)`, `Rule.Update(w RuleWrite) (Rule, error)` and `serviceclass.StoredRule(f RuleFields) (Rule, error)`. They return `ErrRuleScopeMissing` for a rule with no scope and `ErrMatcherInvalid` for a rule with no matcher. `serviceclass.GlobMatcher` returns `ErrGlobInvalid` for a glob of `*` alone or a glob outside the grammar of decision 2. `serviceclass.ClaimMatcher` and `serviceclass.LDAPMatcher` return `ErrMatcherInvalid`. Each of these errors wraps `ErrRuleInvalid`.
- `serviceclass.NewTokenAccount` and `serviceclass.NewDirectoryAccount` make an `Account` with the facts that the source gave. `ErrAccountInvalid` reports an account that is not valid and a fact that is not known.
- `serviceclass.ClassifyNew` and `serviceclass.ClassifySignIn` return a `Decision`: the outcome and the classification to store. The first rule that covers the home of the account and matches it decides. The match compares exact bytes.
- `serviceclass.NewStoredPrincipal(f StoredFields) (StoredPrincipal, error)`. The fields are the principal, the `Key`, the username, the `Classification`, the time when an administrator last made it a person again, and the ID of the owner.
- `Rule.Preview` returns the set, and `Rule.Reclassify` returns the part of it that a write classifies.
- `serviceclass.Store` is the port. Each write appends its audit entry in its transaction.
- Sentinels: `ErrReclassifyRefused`, `ErrReclassifyStale`, `ErrReclassifyUnknown`, `ErrReclassifyLimit`, `ErrRuleInvalid`.

Service (package `internal/principalsvc`):

- `Service.Preview(ctx, rule) (Preview, error)`. `Preview` holds the sorted principal IDs, the count, the digest and the number of principals whose match is not known. It runs in a read-only transaction and writes nothing.
- `Service.Write(ctx, rule, existing ExistingPrincipals, expectedDigest string) (Result, error)`. It returns `ErrReclassifyRefused` for `refuse` with a non-empty set, `ErrReclassifyStale` for `confirm` with a different digest, and `ErrRuleInvalid` for a value outside the four.
- `ExistingPrincipals` is one of `refuse`, `skip`, `confirm`, `apply`.

Endpoint:

| Method and path | Action | Answer |
| --- | --- | --- |
| `POST /api/dustpan/v1/service-classification-rules/preview` | `server:manage-principals` | 200 with the principal IDs, the count and the digest |
| `DELETE /api/server/principals/{id}/classification` | `server:manage-principals` | 204 and one audit entry with the reason |

The other rule routes of the proposal follow the same form, with `namespace:manage-principals` for a namespace.

Tables (both dialects, in the baseline of each):

- `service_classification_rules`: ID, namespace (empty for the installation), kind, matcher, `existing_principals`, owner, creator, time of the creation, of the update and of the effect, revision (for `If-Match`).
- `external_principals`: principal ID (primary key, foreign key to `principals`), `external_source`, `external_id`, `external_username`, `classification_rule_id`, `classified_at_ms`, `classified_by`, `previous_kind`, `declassified_at_ms`, `namespace_id` and `owner_id`, with a unique index on `namespace_id`, `external_source` and `external_id`. `namespace_id` is the stable ID of the namespace. It is the empty text for the installation and never NULL, because two NULL values do not conflict in a unique index. `classification_rule_id` has no foreign key: a delete of a rule keeps its classifications. When an account of a deleted principal gets a new principal, the store removes the old row first.
- The values are not columns of `principals`. A test of the PostgreSQL adapter showed that seven more columns made the planner leave the primary key of `principals` for the lookup of a token and of a session on a database with no statistics (`TestAccessByIDReadsUseThePrimaryKey`). The table cannot check that a classified principal has the kind `service`, because the kind is in the other table. The two statements of a classification run in one transaction, and each read and each restore checks the pair.
- A backup holds both tables. They are access tables: a restore without `server:restore-access` keeps the current rows. The removal of dev data removes the external account of a removed principal (class `external-principals`).
- Error codes: `principal.reclassify-refused` (409), `principal.reclassify-stale` (409), `principal.reclassify-limit` (409), `principal.classification-invalid` (400).
