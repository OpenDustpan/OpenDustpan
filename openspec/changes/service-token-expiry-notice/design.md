## Context

`internal/tokenwarnsvc` runs each hour as `housekeeping:token-sweep`. It reads the expiring tokens, reads each token and its owner again, and appends a warning to the outbox of the server.

## Decisions

1. **One check for both kinds.** The kind of the token selects the scope: a personal token gives a warning in the server scope for its owner, and a token of a service principal gives one in the scope of its namespace.
2. **The primary installation writes.** The service reads the namespace with `WritableHere` and appends under its fence. Another installation skips the token.
3. **The dedupe key** is the token ID, the level and the expiry time, as for a personal token.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | The token and its owner fit: a service token of an active service principal of a namespace | A person with a service token, a service principal with a personal token, and one with no namespace |
| service | The namespace that the reader answers is the one of the owner | An answer with another name or with no ID |
| service | A name with the prefix of a token secret is left out | A token name and a subject with the prefix |
| router | `ScopeActions` needs `namespace:manage-principal-tokens` | The table of `ScopeActions` |
| store | The fence and the scope of the append | The conformance cases of the outbox |

## Risks

- The token, the owner and the namespace are three reads. A token that a person revokes during the check can still give one warning.
