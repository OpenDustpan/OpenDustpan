## Context

ADR 369 decisions 3 to 5 add external service principals, classification rules (a claim condition, an LDAP group or OU, or a glob on the external username) and the field `existingPrincipals`. Main has the kind `service` only for principals that the API makes with the source `local` (`pkg/principal/namespace.go:47`), no external ID apart from the subject, no owner and no classification. A wrong classification gives a machine a console session, or a person the rights of a machine, so this is security code (ADR 250).

## Decisions

1. **One classification type.** NEW type `serviceclass.Classification` has unexported fields: the ID of the rule, the time and the actor. Only `serviceclass.Classify`, `ClassifyNew` and `ClassifySignIn` make one from a rule, and `serviceclass.StoredClassification` reads one back from a row and checks it. The zero value is "not classified", which keeps the principal as it is. A principal record holds at most one.
2. **One rule type with three matchers.** NEW type `serviceclass.Rule` has unexported fields and one NEW constructor `NewRule`. The matcher is one of: a claim condition (the checks of one condition of a trust rule, in the shared package `internal/claimcond`), an LDAP group or OU (by its stable ID), or a glob.
   - A glob holds 1 to 64 bytes of ASCII letters, digits, `-`, `_`, `.`, `@` and `*`. It needs at least one byte that is not `*`, so `*`, `**` and `***` are refused. The match compares exact bytes, with no case folding and no Unicode normalization.
3. **The external key.** NEW type `serviceclass.Key` holds the source (for example `gitlab:<host>` or `ldap:<directory id>`) and the external ID. NEW type `serviceclass.Principal` holds a principal with its key, its last external username, its classification and its owner. They are not fields of `principal.Principal`, so a plain create cannot store an external account without the rules. The pair is unique among the principals of one home that are not deleted: the installation, or one namespace. So a person of the installation and a service principal of a namespace can have the same account. A lookup uses the home and the pair, never the name. A refusal in one namespace never says that the account has a principal in another home. A rename changes only the display name and the matched name.
4. **The direction of a rename.** A rename into a glob of a live rule classifies the principal, with an audit entry. A rename between two names that match the same glob is not a rename into it, so a principal that an administrator made a person again stays a person. A rename out of it changes nothing. A rule on a claim, an LDAP group or an OU applies at each sign-in and each token exchange, through `serviceclass.ClassifySignIn`. It applies to a principal that is not older than the last write of the rule, and to each principal when that write had `apply`. It does not apply to a principal that an administrator made a person again after that write. A value that is not valid makes the sign-in fail: an account that no rule classified is a person, so an error must not look like "no match". Only the NEW route `DELETE /api/server/principals/{id}/classification` (main serves `/api/server/principals/{id}`; the `DELETE` on `/classification` is NEW) with the action of the rules and a reason makes it a person again.
5. **`existingPrincipals`.** The store reads the set of existing principals that the rule would classify, in the transaction of the write, and calls the pure function `ExistingPrincipals.Decide` of `internal/serviceclass`. The set is the sorted list of principal IDs. The digest is the SHA-256 of the list, with a line feed after each ID. The set of a rule of the installation holds the principals of the installation only. The set of a rule of a namespace holds the principals of that namespace only. A new or renamed account of a namespace reads the rules of both. The database keeps the username of an account and not its claims or its groups. So for a claim, an LDAP group or an OU rule, the server learns the matches at the next sign-in of each principal. The preview of such a rule says "not known until the next sign-in" and gives the number of principals that the rule may match. It never says 0 for them. In one transaction, the store:
   - writes the rule;
   - for `refuse` (or a missing value) with a non-empty set, refuses with 409 `principal.reclassify-refused`, the count and the preview route;
   - for `skip`, classifies nothing and answers the set;
   - for `confirm`, compares the digest of the current set with `expectedDigest`, and refuses with 409 `principal.reclassify-stale` on a difference;
   - for `apply`, classifies the current set;
   - for `refuse` and `confirm`, refuses a rule whose matches are not known while an unclassified principal exists in its home, with the number and the two values that work (`skip` and `apply`);
   - for `confirm` and `apply`, refuses a set of more than 10,000 principals;
   - refuses to classify a break-glass account, a temporary administrator and the last site administrator, with an audit entry. The whole write then changes nothing;
   - for each principal that it classifies, ends the sessions and makes the sign-in factors unusable. It keeps the records of the factors and does not delete them;
   - writes one audit entry with the rule change, the value, the set and its count.

   A value that is not one of the four is refused with 400 before the transaction. The preview runs the same computation in a read-only transaction.
6. **The kind at the exchange.** The exchange of `internal/trustrulesvc` gives the kind of actor of ADR 369 decision 3. A token whose event source is automated (a schedule, an API trigger, a pipeline that another pipeline started, a token with no user) never acts as a person, also when a rule would name a person. The list of automated values for each issuer kind is in the code rules catalog. An unknown value counts as automated (fail closed).
7. **An active account at each exchange.** The exchange reads the account in its source by its external ID. An inactive account, a read that fails or an answer that the server cannot read gives no token.

## Structure

- `Classification` and `Rule` with unexported fields and checked constructors: a glob of `*` alone, a rule with no scope, and a classification with no rule cannot exist.
- The kind of a principal changes only through the classification service, so a person record cannot become a service principal by a plain update.
- The types are in the package `internal/serviceclass` and not in `pkg/principal`. No port of the SDK reaches them, and the SDK check refuses a public type that nothing reaches.
- No custom analyzer and no new tool (ADR 364).

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Rule store (both dialects, `internal/store/classificationstore`) | The scope of the fence, the revision, the decision in the transaction, the guards of one classification, the check of each stored row, and the check of a staged backup. | `serviceclasstest.RunClassification`, `serviceclasstest.RunExternalKey`, `TestCreateRuleClassifyGuards`, `TestCheckStagedClassifications`, `TestClassificationConstraints`. |
| Rule constructor (`internal/serviceclass`) | Glob grammar, at least one byte that is not `*`, exact bytes, claim checks reused. | `TestRuleHostile`: `*`, `**`, a glob with a newline, a 65-byte glob, a lookalike Cyrillic letter, `System-*` against `system-x`, a claim condition on `iss`. Each is refused or does not match. |
| Classification service (NEW package `internal/principalsvc`) | The four values, the digest compare, the set in one transaction, the rename direction. | `TestReclassifyModes`: no value with matches (409), `skip`, `confirm` with the right digest, `confirm` with a stale digest (409, nothing changes), `confirm` with the digest of another set (409), `apply`, an unknown value (400), a rename out of the pattern (stays service), a rename into it (becomes service), a person matched by mistake (loses the console session). |
| Exchange (`internal/trustrulesvc`) | The automated sources never act as a person; the account must be active. | `TestExchangeAutomatedNeverPerson`: a schedule token of a person, an API trigger, a pipeline started by a pipeline, a token with no user, an unknown event source, a rule that names a person for a schedule. `TestExchangeInactiveAccount`: an inactive account, a source that does not answer, a malformed answer. Each gives no token or a non-person actor. |
| Sign-in (`internal/signinsvc`) and HTTP handler | A principal of kind `service` gets no console session, MFA or break-glass. | `TestServicePrincipalNoSession`: a sign-in, an MFA enroll and a break-glass mark of a service principal. Each is refused with its code and an audit entry. |

## Risks

- A glob that matches a person by mistake removes the console access of that person. This is the safe direction, and the preview shows it before the save.
- A source that is down blocks the exchanges of its accounts. This fails closed.

## Contract

Every name below is NEW. Main has none of them.

Types and functions (NEW package `internal/serviceclass`):

- `serviceclass.NewRule(f RuleFields) (Rule, error)`. It returns `ErrRuleScopeMissing` for a rule with no scope and `ErrMatcherInvalid` for a rule with no matcher. `serviceclass.GlobMatcher` returns `ErrGlobInvalid` for a glob of `*` alone or a glob outside the grammar of decision 2. `serviceclass.ClaimMatcher` and `serviceclass.LDAPMatcher` return `ErrMatcherInvalid`. Each of these errors wraps `ErrRuleInvalid`.
- `serviceclass.Classify(rule Rule, a Account, at time.Time, by string) (Classification, error)`. The result is zero when the rule does not match, or when its scope does not cover the home of the account. The match compares exact bytes. `ClassifyNew` and `ClassifySignIn` do the same for a list of rules.
- `serviceclass.Principal` holds the principal, the `Key`, the username, the `Classification`, the time when an administrator last made it a person again, and the ID of the owner.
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

- `service_classification_rules`: ID, namespace (empty for the installation), kind, matcher, `existing_principals`, owner, creator, time of the creation and of the update, revision (for `If-Match`).
- `external_principals`: principal ID (primary key, foreign key to `principals`), `external_source`, `external_id`, `external_username`, `classification_rule_id`, `classified_at_ms`, `classified_by`, `declassified_at_ms`, `namespace` and `owner_id`, with a unique index on `namespace`, `external_source` and `external_id`. `classification_rule_id` has no foreign key: a delete of a rule keeps its classifications. When an account of a deleted principal gets a new principal, the store removes the old row first.
- The values are not columns of `principals`. A test of the PostgreSQL adapter showed that seven more columns made the planner leave the primary key of `principals` for the lookup of a token and of a session on a database with no statistics (`TestAccessByIDReadsUseThePrimaryKey`). The table cannot check that a classified principal has the kind `service`, because the kind is in the other table. The two statements of a classification run in one transaction, and each read and each restore checks the pair.
- A backup holds both tables. They are access tables: a restore without `server:restore-access` keeps the current rows. The removal of dev data removes the external account of a removed principal (class `external-principals`).
- Error codes: `principal.reclassify-refused` (409), `principal.reclassify-stale` (409), `principal.classification-invalid` (400).
