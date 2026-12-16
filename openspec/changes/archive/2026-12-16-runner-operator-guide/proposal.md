---
version: 4
---

## Why

**Persona: runner operator.** A runner operator tries to run a runner pool for a namespace. Today the operator has no single page that shows the full path and the fix for each common error.

The user path this change must make work:

1. **Docs page.** Open the runner operator docs page and create a runner pool.
2. **API.** Create a join token and start a runner against the server API.
3. **API.** Check the namespace of the pool, watch claims and logs, then drain and retire through the server API.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Join fails because the join token was already used | Server returns `token-used`. Make a new single-use token and join again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/join-tokens` |
| Pool or runner lookup fails | Server returns `runner.not-found`. List pools and check the pool id. | `GET /api/dustpan/v1/namespaces/{namespace}/runner-pools` |
| Claim fails because the runner is retired | Server returns `retired`. The retire is final, so join a new runner to the pool. | `GET /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/runners` |
| Join fails because the join token expired or was revoked | The protocol returns `token-expired` or `token-used` for revocation. Make a new join token and join again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/join-tokens` |
| Pool gets no claims because it is scoped to the wrong namespace | No claims reach the pool. List pools and check the namespace and pool ID before more work. | `GET /api/dustpan/v1/namespaces/{namespace}/runner-pools` |

Evidence for the claims above:

- Main has runner test helpers for join tokens. Proof: joinToken in pkg/runner/runnertest/runnertest.go:235 (func joinToken)
- Main has a store method for join tokens. Proof: JoinTokens in internal/store/postgres/runner.go:452 (func Runners.JoinTokens)
- Main has the runner pool route. Proof: GET /api/dustpan/v1/namespaces/{namespace}/runner-pools in route table or API description
- Main has the runner drain and retire routes. Proof: POST /api/dustpan/v1/namespaces/{namespace}/runners/{runner}/drain and POST /api/dustpan/v1/namespaces/{namespace}/runners/{runner}/retire in route table or API description
- Main has the join-token revoke route. Proof: POST /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/join-tokens/{id}/revoke in route table or API description
- Main has the runner protocol route. Proof: POST /runner/v1/join in route table or API description
- The management errors are in internal/api/runnerpools/errors.go. The protocol codes are in pkg/runner/protocol/protocol.go. The mappings are in internal/api/runnerapi/errors.go and pkg/runner/token.go (CheckUse).

## What Changes

- One runner operator docs page with the full path: create pool, join token, start runner, scope, watch claims and logs, drain, retire, and common errors.
- No new CLI command and no new route. Pool work uses the existing runner API routes with an access token and runner work uses POST /runner/v1/join with proof of possession after the join.

Out of scope:

- Server behavior for runners, pools, claims, and tokens
- New CLI commands for runner management
- Tagging and publishing a release
- Install, upgrade, and SDK guides

Depends on:

- docs-commands-run-in-tests

## Usability

Where the path still costs the person time or surprises them:

- The operator copies a join token that expires before use and must make a new one.
- An operator who selects a pool in another namespace sees no claims.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Test helper makes a join token for runner tests. (`pkg/runner/runnertest/runnertest.go:235 (func joinToken)`)
- Test helper makes a join token at a fixed time. (`pkg/runner/runnertest/runnertest.go:243 (func joinTokenAt)`)
- Postgres store lists join tokens for runners. (`internal/store/postgres/runner.go:452 (func Runners.JoinTokens)`)

## ADR check

- ADR 130 decisions 3 (owner) and 9. Current rule: this ADR, with ADR 164, 300, 343. ADR 164 changes sweep access, ADR 300 adds labels, and ADR 343 decision 4 (owner) says "A pool may have more than one purpose". ADR 396 extends the sweep decision. The example uses only jobs. ADR 130 says "A runner of a pool for jobs claims only `job.runner.<pool ID>`." and "`draining`: an administrator asked the runner to claim no new work."
- ADR 131 decisions 2 and 12 (not owner-tagged). Current rule: this ADR, with ADR 139. ADR 139 extends decision 6 on work and ADR 282 replaces its module layout. The protocol rows are "| `POST /runner/v1/join` | `JoinRequest` | `JoinResponse` |", "| `retired` | 403 | stops. |" and "| `token-used`, `token-expired` | 401 | the runner asks for a new handoff token. |". A join needs a new join token. A handoff is a separate exchange.
- ADR 133 decisions 2 (owner), 3 and 8 (not owner-tagged). Current rule: this ADR, with ADR 204, 350, 386. Decision 2 says "The token is good for one join." Decision 3 says "The runner makes an Ed25519 key pair." Decision 8 says "A retired runner authenticates nothing." ADR 350 extends decision 2: "the join token is the only way to add a runner to a pool." ADR 204 concerns issuer tokens and ADR 386 extends decisions 12 and 13 on step credentials. Neither changes join authentication.

- ADR 138 decision 1 (owner-approved). Current rule: this ADR, with ADR 210. ADR 210 changes the management prefix and paths. ADRs 247 and 286 concern other resources. The join action says "Register a runner key in the pool. Only a join token holds it." The read action says "Read the pools, the runners, their status and release, and the join tokens with no secret."

The guide uses the jobs purpose, the signed join and the existing status transitions. No conflict.

## Open questions

none

Which scope applies? The namespace in the path owns the pool. The guide checks pool IDs against jobs. The pool request and patch in internal/api/runnerpools/admin.go have no namespace selector.

Which runner starts? An operator supplies a compatible coordinator. The guide covers the server API and the signed join. The runner lives in a separate repository. The test drives that protocol with the existing test coordinator.
