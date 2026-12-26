## Context

The exchange of main gives the one service principal that the trust rule names. This change lets a trust rule name a claim, so that each account gets its own principal.

## Decisions

1. **The key.** The principal of an account belongs to one namespace. Its subject is `external-<principal ID>`, because `principals_subject` is unique in the whole installation. A separate row holds the trust rule issuer, the external ID and the ID of the namespace, with a unique index on the three.
2. **No adoption.** The exchange never uses an existing principal because its name or its subject matches.
3. **Creation.** The exchange makes the principal in one transaction with the record of the rule and an audit entry. It has the kind `service`, no grant and no owner. The transaction counts the principals of the rule and refuses one above the limit.
4. **An active account.** The exchange reads the account by its external ID in the source. An answer that it cannot read is inactive.
5. **No answer across namespaces.** A refusal in one namespace never says that the account has a principal in another one.
6. **A rule of a namespace** classifies nothing new, because each principal of a namespace is a service principal. It labels the principal with the rule for the access review.

## Structure

A trust rule holds a principal ID or a claim name, as one value with two constructors. So a rule with both or with none cannot exist.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Constructor of the trust rule | One of the two targets. | A claim `iss`, an empty claim. |
| Exchange | The active account, the automated source, the limit. | A blocked account, a source that does not answer, an unknown event. |
| Store | The namespace, the unique key, the limit in the transaction. | Two exchanges at the same time, another namespace. |

## Contract

A trust rule gets the NEW field `externalIdClaim`, which excludes `principalId`. The refusals keep 401 `trust-rule.no-match`.
