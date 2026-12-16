## Context

A runner operator runs runners from one docs page. The server already provides pools, join tokens, drain, and retire. This change adds one docs page and one docs test and changes no server behavior and no schema.

## Decisions

1. **One runner operator page.** Add one runner operator docs page that shows each step in order with copy-paste API calls and no new CLI command.
2. **Docs only, no behavior change.** Document only the routes and error codes in the route tables and protocol. Change no request shape, auth, or stored data.

## Structure

No new type and no new field. The page order makes an out-of-order step impossible: create pool, get join token, start runner, check the namespace and pool ID, watch claims and logs, drain and retire.

## Risks

- The page shows a call that does not run as written.
- The page names a route or error code that does not exist on main.

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| docs commands | 100 | percent runnable as written | runner operator docs page |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
  subgraph operator[Operator host]
    page[Docs page commands]
    tokenfile[Token file]
  end
  subgraph server[Server boundary]
    poolapi[GET /api/dustpan/v1/namespaces/{namespace}/runner-pools]
    protocol[POST /runner/v1/join]
  end
  page -->|access token over TLS| poolapi
  tokenfile -->|join token in body| protocol
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Operator host to server | I | A join token or access token leaks through shell history or a log. | boundary check | The commands name only private file paths and the server accepts only a valid token. | TestDocsRunnerGuideCommands fails when a command holds a token value. |
| Operator host to server | I | A join token or access token leaks through shell history or a log. | encode or contain | The page sends the token in the request body, never in the URL. | TestDocsRunnerGuideCommands fails when a URL holds a token. |
| Operator host to server | I | A join token or access token leaks through shell history or a log. | limit | A join token is single use, so a leaked used token joins no runner. | Join with a used token returns token-used. |
| Operator host to server | I | A join token or access token leaks through shell history or a log. | authorize at point of use | The server checks the grant for each pool route. | A pool call with no grant is refused. |
| Operator host to server | I | A join token or access token leaks through shell history or a log. | fail closed | An expired or revoked token returns token-expired or token-used and joins no runner. | Join with a revoked token returns token-expired or token-used. |

## ADR check

- ADR 130 decisions 3 (owner) and 9. Current rule: this ADR, with ADR 164, 300, 343. ADR 164 changes sweep access, ADR 300 adds labels, and ADR 343 decision 4 (owner) says "A pool may have more than one purpose". ADR 396 extends the sweep decision. The example uses only jobs. ADR 130 says "A runner of a pool for jobs claims only `job.runner.<pool ID>`." and "`draining`: an administrator asked the runner to claim no new work."
- ADR 131 decisions 2 and 12 (not owner-tagged). Current rule: this ADR, with ADR 139. ADR 139 extends decision 6 on work and ADR 282 replaces its module layout. The protocol rows are "| `POST /runner/v1/join` | `JoinRequest` | `JoinResponse` |", "| `retired` | 403 | stops. |" and "| `token-used`, `token-expired` | 401 | the runner asks for a new handoff token. |". A join needs a new join token. A handoff is a separate exchange.
- ADR 133 decisions 2 (owner), 3 and 8 (not owner-tagged). Current rule: this ADR, with ADR 204, 350, 386. Decision 2 says "The token is good for one join." Decision 3 says "The runner makes an Ed25519 key pair." Decision 8 says "A retired runner authenticates nothing." ADR 350 extends decision 2: "the join token is the only way to add a runner to a pool." ADR 204 concerns issuer tokens and ADR 386 extends decisions 12 and 13 on step credentials. Neither changes join authentication.

- ADR 138 decision 1 (owner-approved). Current rule: this ADR, with ADR 210. ADR 210 changes the management prefix and paths. ADRs 247 and 286 concern other resources. The join action says "Register a runner key in the pool. Only a join token holds it." The read action says "Read the pools, the runners, their status and release, and the join tokens with no secret."

The guide uses the jobs purpose, the signed join and the existing status transitions. No conflict.
