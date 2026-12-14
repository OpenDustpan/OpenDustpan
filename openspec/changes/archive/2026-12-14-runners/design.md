## Context

Server side of runner pools. Main already has the join tokens, the one-use join, poll and claim for jobs of both tools, renew, heartbeat, the lease takeover with its runner:claim audit entry, and the live log read (proposal, "What main already does"). This change adds the difference: the required runner labels of a job with the subset match in the claim, the missing-labels read of a queued job, the refusal of a TFE agent token, and a route test of the join-token TTL. The runner binary lives in its own repository and is out of scope.

## Decisions

1. **Required labels match as a subset inside a pool.** A job can carry required labels. The durable claim query gives the job to a runner of the pool only when the runner holds each required label, with an exact match per label. A runner with more labels matches. A job whose labels no runner holds stays queued. The comment at `pkg/runner/member.go:164` changes with the code.
2. **The read of a queued job names the missing labels.** The job read lists each required label that no runner of the pool reports, so the operator sees which label to add.
3. **A TFE agent token is refused, after a pool lookup.** The tool calls the top-level path `POST /api/v2/agent-pools/{id}/authentication-tokens`, which has no organization. The action ActionNamespaceManageRunners has a namespace as its object. So the TFE handler gets a read-only pool lookup: the existing port `runner.PoolReader`, as `Pools` in `tfe.Config`, wired in `pkg/dustpan`. The order is: an unknown pool ID gets 404 (the JSON:API not-found); a caller without the grant on the namespace of the pool gets 403; otherwise the request gets a JSON:API error that names the join-token route of the runner pools API, and the denial has an audit entry. A nil lookup or a lookup error answers 500. The TFE adapter uses the `pkg/runner` port only and never calls `internal/api/runnerpools`.
4. **A revoked join token answers token-used.** Main answers token-used for a revoked token (`pkg/runner/runnertest/cases.go:194`). The change keeps this and adds no token-revoked code: the one command that helps is the same, create a new join token.
5. **The join-token routes stay in internal/api/runnerpools.** Main declares them there (`internal/api/runnerpools/routes.go:66`). The new TTL route test goes there too.
6. **The start body names the required labels explicitly.** The REST start body and `job.StartRequest` get the field `requiredLabels` (`RequiredLabels map[string]string`). The server sets no default label: a start without the field has no required labels, and the job document shows the empty object. The label syntax is an allowlist: a key has 1 to 63 bytes of lowercase letters, digits, `.`, `_` and `-`, and starts and ends with a letter or a digit; a value has 1 to 63 bytes of letters, digits, `.`, `_` and `-`. A start has at most `runner.MaxLabels` (32) labels. A refusal is `job.ErrInvalid`, which the HTTP adapter answers with 400 and the code `job.invalid`, and the error does not repeat the value. The runner join keeps its free-text labels; a runner label outside the syntax never matches a required label. The idempotency compare covers the labels twice: `requestHash` adds each pair in sorted key order, and `sameSpec` compares the labels of the spec. The audit entry of the start gets one change `required-labels` with the sorted pairs as `key=value`, joined by `,`, only when the set is not empty.

## Structure

The required labels are a field of the job spec, checked in its constructor (at most `runner.MaxLabels` labels, each key valid). The match is in the claim query of each job store adapter, not in the HTTP adapter, so that each caller of the claim gets the same match.

## Risks

- A match outside the claim transaction can give a job to a runner that lost a label in a rejoin.
- A missing-labels read that names the labels of runners of another pool shows data of that pool.
- The 404 and 403 answers of the TFE agent token route tell a caller that a pool ID exists in some namespace. Pool IDs are random, and the answer gives no name or namespace. The lead accepted this order.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP adapter | The TFE route resolves the pool ID through the pool lookup, answers 404 for an unknown ID and 403 without the grant on the namespace of the pool, fails closed with 500 when the lookup is nil or fails, and refuses the agent token create with an audit entry. The job read lists only labels of runners of the pool of the job. | One table: an unknown ID gets 404; a pool in another namespace gets 403; a holder without the grant gets 403; a failed or nil lookup gets 500; a holder of the grant gets the refusal. No row stores a token. |
| HTTP adapter (start) | The start decode refuses a `requiredLabels` that is not an object of strings, more than 32 labels, and a key or a value that breaks the label syntax or the length limit, with 400 and `job.invalid`, before the service. | One table sent to the start handler: `null`, an array, a number value, 33 labels, the key `GPU!`, a key of 64 bytes, a value of 64 bytes, an empty value; each gets 400 and `job.invalid`, the body does not repeat the value, and the service fake gets no call. |
| service (start) | The start validates `StartRequest.RequiredLabels` with the same rules, and adds the labels to the request hash and to the audit entry. | One table sent to the service with the HTTP check skipped: each hostile set of the HTTP row gets `ErrInvalid` and no stored job; the same key with other labels gets `ErrKeyConflict`; a valid start writes the `required-labels` change. |
| service | The job spec constructor refuses more than MaxLabels labels and a label key that is not valid. | Create a job with 33 labels and with a key that is not valid; each gets invalid. |
| port adapter | The claim query matches the required labels as a subset in the claim transaction. | A runner that misses one label polls; it gets no work, and the job stays queued. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
runner->>server: ANY /runner/v1 join with token
server->>server: consume token and store runner key
runner->>server: ANY /runner/v1 poll for work
server->>server: hold up to 50s and assign claim
runner->>server: ANY /runner/v1 renew claim
server->>server: expire dead claim and allow takeover
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[internal/api/runnerapi]
P2[pkg/runner]
P3[pkg/runner/runnertest]
P1 --> P2
P3 --> P2
```

New imports of this change (each one allowed by the module rules):

- `internal/api/runnerapi` imports `pkg/runner`
- `pkg/runner` imports the job package

States on main in the touched packages:

```mermaid
stateDiagram-v2
online
offline
draining
must_rejoin
retired
```

States and transitions after this change:

```mermaid
stateDiagram-v2
queued --> claimed: poll assigns
claimed --> running: launcher starts
running --> succeeded: job ends
running --> failed: job ends
claimed --> queued: lease expires
active --> draining: drain
active --> retired: retire
active --> mustrejoin: key expired
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| availability | 90 | seconds | one pool with two live runners, one runner killed during a job |
| latency | 6 | seconds | runner poll with queued job on same instance |
| correctness | 1 | runner | concurrent joins with one join token |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph operator[Operator console and API]
OP[Namespace admin and runner operator] -->|HTTPS + access token| API
end
subgraph server[Server trust boundary]
API[REST and runner API] --> SVC[Runner service] --> STORE[(SQL store)]
end
subgraph runnerb[Runner host boundary]
R[Runner coordinator] -->|Dustpan-Proof runner key| API
L[Launcher job session] -->|Dustpan-Proof session key| API
end
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Server trust boundary | S | Forged runner poll claims the job of another pool | boundary check | Reject bad, replayed or stale Dustpan-Proof and bad Dustpan-Release before state read | Replay poll proof and mismatch release; server answers bad-proof and invalid with no claim |
| Server trust boundary | S | Forged runner poll claims the job of another pool | encode or contain | Sign proof over method, path, body hash, time and nonce; verify with stored public key | Forge proof with wrong key; server refuses with bad-proof |
| Server trust boundary | S | Forged runner poll claims the job of another pool | limit | Limit JSON to 4 MiB and poll wait to 50 seconds | Send oversize poll body; server answers invalid with no state change |
| Server trust boundary | S | Forged runner poll claims the job of another pool | authorize at point of use | Check namespace:manage-runners on join-token create and runner live on claim use | Poll with retired key; server answers retired |
| Server trust boundary | S | Forged runner poll claims the job of another pool | fail closed | Deny on unknown key, stale time or missing header with audit entry | Poll with unknown runner ID; server denies and writes audit entry |
| Server trust boundary | E | One join token joins two runners or one runner takes the claim of another runner | boundary check | Check token hash, expiry, prior use and pool match before runner insert | Join with token of another pool; server answers invalid |
| Server trust boundary | E | One join token joins two runners or one runner takes the claim of another runner | encode or contain | Store only SHA-256 of token and Ed25519 public key; never log secret | Read stored token row; only hash present, secret absent |
| Server trust boundary | E | One join token joins two runners or one runner takes the claim of another runner | limit | Enforce 1 hour default, 7 day maximum and per-namespace token cap | Create token beyond cap; server answers limit with no new token |
| Server trust boundary | E | One join token joins two runners or one runner takes the claim of another runner | authorize at point of use | Check claim owner on renew and handoff | Renew foreign claim; server refuses and keeps owner |
| Server trust boundary | E | One join token joins two runners or one runner takes the claim of another runner | fail closed | Consume join token and insert runner in one transaction keyed by token hash | Join twice at once with one token; one wins, other gets token-used |
| Runner host boundary | I | Key disclosure lets a host act as a live runner | boundary check | Check Dustpan-Proof time window and nonce cache on each request | Replay session proof after retire; server answers retired or bad-proof |
| Runner host boundary | I | Key disclosure lets a host act as a live runner | encode or contain | Runner key file mode 0600, session key in memory only | Read key from other user; OS denies read |
| Runner host boundary | I | Key disclosure lets a host act as a live runner | limit | Limit session life to claim life and step timeout plus grace | Use session after claim expiry; server refuses |
| Runner host boundary | I | Key disclosure lets a host act as a live runner | authorize at point of use | Check runner live and session claim live at point of use | Use session of retired runner; server answers retired |
| Runner host boundary | I | Key disclosure lets a host act as a live runner | fail closed | Deny session use after retire with retired | Send session request after retire; server answers retired |

## Contracts

**runner pool claim**

- Invariant: One live claim owner per operation at one time
- Invariant: One use per join token
- Invariant: Retired runner owns no live claim
- `join`: pre: Join token hash matches, unexpired, unused; pool matches. Post: Runner stored with Ed25519 public key; join token marked used.
- `claim`: pre: Runner live; pool has a queued job whose required labels are a subset of the labels of the runner. Post: Live lease with owner runner and expiry.
- `renew`: pre: Caller owns the live claim; runner live; session not open. Post: Lease expiry extended for same owner.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Claim live with renew | Runner process killed before renew | Lease expires; another runner claims same job | Claim returns to queued, then claimed by takeover runner |
| Join with one-use token | Join response lost after store insert | Operator retires orphan runner record and creates a fresh join token, then joins again | First runner record stays for audit with no live claim; second join with same token is refused with token-used |
| Long poll wait | Poller disconnects during 50s wait | Runner polls again at once | No claim made; job stays queued |
| Live log read | Log reader disconnects mid-stream | Reader resumes with last chunk number | Stream resumes in chunk order with no loss |

## Change impact (computed from main)

ADRs:

- `docs/adr/0131-the-runner-protocol.md` names `protocol.MaxPollWait`
