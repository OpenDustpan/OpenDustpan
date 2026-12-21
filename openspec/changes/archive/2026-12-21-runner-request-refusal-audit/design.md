## Structure

`refuseRequest` and `refuseJoin` in `internal/api/runnerapi/request_refusal.go` record a refusal and return its error unchanged. A check returns their result, so the refusal and the record are one statement. No type can force a new check to use them, because a check returns a plain error. The table tests hold that rule: each reason has a case that fails when its record is removed.

## Contract

No route, status or error code changes. The audit log gets two shapes of entry in the installation scope, with the outcome denied:

| Action | Subject | Reasons |
| --- | --- | --- |
| `runner.request.refused` | `unverified-caller`, or the runner ID after the proof verified | `release`, `proof-header`, `runner-unknown`, `proof-key`, `runner-retired`, `key-expired`, `nonce-replay`, `runner-store` |
| `runner.join.refused` | `unverified-runner` | `invalid-body` (exists), `release`, `join-request`, `token-unknown`, `token-used`, `token-expired`, `pool-mismatch`, `challenge`, `runner-online`, `limit`, `namespace-not-home`, `join-store` |

## Layers

1. The check refuses the request. It does not depend on the entry.
2. The entry holds a fixed code, the route and the client address. It holds no header, no token, no hash of a token and no unverified runner ID.
3. The limiter bounds the entries for each client and reason, or for each verified runner and reason.
4. A failed append does not change the answer. The recorder logs and counts it.

A poll above its rate keeps its one entry `runner.poll.refused`: `refuseNonce` writes no second entry for it.
