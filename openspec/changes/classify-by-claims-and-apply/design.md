## Context

The change `external-service-principal` gives the rule, the preview and the guards. This change adds matchers whose facts the server knows only at a sign-in, and writes that change existing persons.

## Decisions

These decisions follow the recommended answers. They change when the owner answers otherwise.

1. **Matchers.** A rule holds a glob or one condition. A condition uses `internal/claimcond`. A claim that is there and is not a string, and facts that the server did not read, refuse the sign-in. A claim that is not there does not match.
2. **At a sign-in.** Such a rule applies to an account that is new after the write. After a write with `apply`, it applies to each person who signs in. It does not apply to a person whom an administrator made a person again after that write.
3. **`confirm`.** The store compares the digest of the current set in the transaction. A difference gives 409 `principal.reclassify-stale`, and nothing changes.
4. **`apply` and `confirm`** classify at most 10,000 persons in one write. A larger set gives 409 `principal.reclassify-limit`.
5. Each classification runs the guards and ends the same access as in `external-service-principal`.

## Structure

The matcher is one type with checked constructors, so a rule with two matchers or with none cannot exist. The store has one function that classifies a person, and the sign-in and the write both use it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Constructor | The checks of a condition, one matcher. | A condition on `iss`, a list in a claim. |
| Store | The digest, the limit, the guards of each person. | A stale digest, the digest of another rule, the last site administrator. |
| Sign-in | Unknown facts refuse. | Claims that were not read. |

## Contract

`existingPrincipals` takes `refuse`, `skip`, `confirm` and `apply`. `expectedDigest` is the digest of the preview, and only `confirm` takes it.
