## Context

`internal/tokenwarnsvc` runs each hour as `housekeeping:token-sweep`. It reads the expiring tokens, reads each token and its owner again, and appends a warning to the outbox of the server.

## Decisions

1. **One check for both kinds.** The kind of the token selects the scope: a personal token gives a warning in the server scope for its owner, and a token of a service principal gives one in the scope of its namespace.
2. **The primary installation writes.** The service reads the namespace with `WritableHere` and appends under its fence. Another installation skips the token.
3. **The dedupe key** is the token ID, the level and the expiry time, as for a personal token.

4. **A short token gives no warning for the level that it had at its creation.** A token for one pipeline run lives some hours, and each one would give a critical warning.
5. **One failure does not stop the run.** The check goes on with the next token, logs the namespace and the step, and fails at its end. A denial, the maintenance mode and a canceled run stop it at once.
6. **The warning shows the subject of the service principal** to a person who can list its tokens, also when that person lacks `namespace:read-access`. Without the subject the person cannot find the pipeline.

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
- The dispatcher suspends a subscription when its creator can no longer read a waiting notification. A creator who loses only `namespace:manage-principal-tokens` so loses the job notifications of the same subscription too. The guide says to use a separate subscription.
- The owner row names its namespace by name. No code deletes or renames a namespace today. A change that adds this must read the owner by the ID of the namespace.
