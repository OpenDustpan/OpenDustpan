---
version: 12
---

Roadmap: `docs/roadmap.md:259` (Runners).

Issue: #4122.

## Why

**Persona: runner operator.** A runner operator runs one pool for Pulumi jobs and OpenTofu jobs. The operator creates a join token, joins runners, and trusts that a dead runner loses its claim and another runner takes the job while the log stays readable.

The user path this change must make work:

1. **API.** Create a pool and a join token from the docs page, then join a real runner with the token on standard input.
2. **CLI.** Start a Pulumi plan job and an OpenTofu plan job; each runner polls and claims work for its pool.
3. **E2e.** Kill a runner during a job; the claim expires and another runner takes the job; read the live log while it runs.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Second join with one join token fails. | {"code":"token-used","message":"join token already used; create a new join token with POST /pools/{pool}/join-tokens of the runner API"} | `POST /pools/{pool}/join-tokens` |
| Plan job with unmatched labels stays queued. | {"state":"queued","reason":"job stays queued; no runner reports labels <labels>"} | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{id}` |
| Killed runner loses its claim after lease expiry. | {"code":"claim-expired","message":"claim lease expired; claim returned to queue"} | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{id}` |

Evidence for the claims above:

- Runner protocol code exists in internal/api/runnerapi and pkg/runner with conformance suite pkg/runner/runnertest. Proof: internal/api/runnerapi, pkg/runner, pkg/runner/runnertest
- Job e2e files cover claims, jobs API and plan jobs. Proof: e2e/claim_gate_test.go, e2e/jobs_api_test.go, e2e/jobs_plan_test.go
- No e2e file names a join token flow. Proof: Join token e2e: [] with e2e_count 0

## What Changes

Main already has the join tokens, the join, poll, claim, renew, heartbeat, the lease takeover with its audit entry and the live log read (see "What main already does"). This change adds only the difference:

- Required runner labels on a job, matched as a subset inside a pool in the durable claim query (ADR 300 decision 3). A job whose labels no runner holds stays queued.
- The read of a queued job lists each required label that no runner of the pool reports.
- A field `requiredLabels` in the REST start body of a job and in `job.StartRequest`. The caller sets it explicitly. The server sets no default label. The start refuses a label set that breaks the label syntax, the count limit or the length limit with 400 and the code `job.invalid`.
- A request to create a TFE agent token is refused with a JSON:API error that names the join-token route of the runner pools API. The TFE handler first resolves the pool ID to its namespace through the read-only `runner.PoolReader` port: an unknown ID gets 404, and a caller without namespace:manage-runners on that namespace gets 403.
- A route test for the 1 hour default and the 7 day maximum of the join-token TTL in internal/api/runnerpools.

Out of scope:

- Runner binary, coordinators, launcher, isolation and sandbox runs
- Plan and apply job execution, stored plans, profiles in jobs
- Log upload, chunk hash check and session writes (add-job-session-paths-runner)
- Cross-instance wake of long poll (wake-long-poll-when-operation)
- Policy checks, approvals, pull-request automation, write-back
- Console changes

Depends on:

- add-job-service-routes-start-1
- add-job-session-paths-runner-2
- add-e2e-step-runs-real-runner-pool-route-move

Removed from Depends on (14 Nov 2026, not a code dependency):

- wake-long-poll-when-operation: out of scope of this change (cross-instance wake), not a code dependency

## Usability

Where the path still costs the person time or surprises them:

- A join failure names the one command that creates a fresh token.
- A queued job with unmatched labels shows which labels miss a runner.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Runner error codes exist with runner.token-used (`internal/errcode/catalog_runner.go:27`)
- Runner error codes exist with runner.retired (`internal/errcode/catalog_runner.go:24`)
- Job state machine reaches every state from queued (`pkg/job/state_test.go:135`)
- Lost claim ends the step (`pkg/launcher/run/run_test.go:162`)
- Join tokens and the one-use join (`pkg/runner/token.go:17-77`, `pkg/runner/store.go:52-64`, Join at `pkg/runner/store.go:96`)
- Conformance cases testJoinTokenSingleUse and testJoinTokenExpiredRevoked (`pkg/runner/runnertest/cases.go:166`, `:194`); a revoked token answers token-used
- Join-token routes in the runner pools API, not in the runner protocol (`internal/api/runnerpools/routes.go:66-103`)
- Proof check, nonce, renew owner, lease and claim (`pkg/runner/token.go:233-339`, `pkg/runner/store.go:200`, `:244`, `internal/api/runnerapi/protocol.go`, `internal/api/runnerapi/claims.go`)
- A takeover is a claim and writes its runner:claim audit entry (`pkg/job/claimer.go:1041`, claimEntries)
- Live log read with unit:read-logs (`internal/api/jobs/logs.go:286`)
- A job does not match on runner labels yet (`pkg/runner/member.go:164`)
- No TFE agent token route (`internal/api/tfe/routes.go`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 131: The runner protocol** (owner-tagged: decision 5).

- Decisions that apply: 1 (current), 2 (current), 4 (current), 5 (current), 7 (current), 8 (current).
- Changed by: ADR 139 extends decision 6. Chain to the end: ADR 139, ADR 282, ADR 304, ADR 343, ADR 310.
- Current rule: this ADR, with ADR 139.
- Quote: "Two callers, two credentials. The runner (the coordinator) calls the paths of the runner, with a proof of its runner key."
- Quote: "The long poll (owner). A poll waits for work for at most 50 seconds (`protocol.MaxPollWait`), below the idle timeout of common proxies."
- Effect: Change follows the runner protocol paths, credentials, poll, renew and heartbeat rules under ANY /runner/v1. Log upload and hash checks stay in add-job-session-paths-runner. Cross-instance wake stays in wake-long-poll-when-operation.
- Conflict: none.

**ADR 133: Runner identities, join tokens, handoff tokens and job sessions** (owner-tagged: decision 2, 7).

- Decisions that apply: 1 (current), 2 (extended), 3 (current), 7 (current), 8 (current).
- Changed by: ADR 204 extends; ADR 350 extends decision 2. Chain to the end: ADR 204, ADR 350, ADR 248, ADR 286.
- Current rule: this ADR, with ADR 204, 350.
- Quote: "A runner is not a principal. A runner has its own credential kind: a runner key in one pool."
- Quote: "Join tokens (owner). A principal with `namespace:manage-runners` creates a join token for one pool."
- Effect: Change uses one-use join tokens and runner keys, refuses expired and retired runners, and never uses a principal credential for runners.
- Conflict: none.

**ADR 282: Runners and remote runs: the project accepts RFC 6** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current), 4 (extended).
- Changed by: ADR 304 changes decision 5; ADR 343 extends decision 4. Chain to the end: ADR 304, ADR 343, ADR 310.
- Current rule: this ADR, with ADR 304, 343.
- Quote: "The project accepts RFC 6. Its decided parts are the decisions of ADRs 100 to 103 and 130 to 139, with the amendment of decision 4 to ADR 139."
- Effect: Runner binary lives outside this change; this change covers only server pool, join, claim, lease and log read paths.
- Conflict: none.

**ADR 343: Runner work: tool imports, sweeps and the runner repository** (owner-tagged (all decisions)).

- Decisions that apply: 6 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The runner repository is an exception for the runner only (owner, 2026-11-07)."
- Effect: Change builds no runner binary and keeps all runner code out of this repository, as the exception allows only the runner repository.
- Conflict: none.

**ADR 350: OpenDustpan runners replace HCP Terraform agents, and a gap in security is a documented gap** (owner-tagged (all decisions)).

- Decisions that apply: 2 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "A TFE agent token is refused (owner, 2026-11-07). A TFE agent token is long-lived and has many uses."
- Effect: Change refuses a request to create a TFE agent token with a JSON:API error that names POST /pools/{pool}/join-tokens of the runner API.
- Conflict: none.

**ADR 300: PM answers on runs, recorded** (project manager answers; not owner-tagged).

- Decisions that apply: 3 (current).
- Changed by: none.
- Current rule: this ADR.
- Quote: "Required runner labels match as a subset inside a pool."
- Quote: "The required set must be a subset of the labels of the runner."
- Effect: Change adds the required labels of a job and the subset match to the durable claim query. A job whose labels no runner holds stays queued, and its read lists the missing labels.
- Conflict: none. It answers the open question of ADR 130 on labels inside a pool.

## Open questions

none

Questions considered and answered:

- Does the change need separate pools for Pulumi and OpenTofu? No. ADR 131 decision 4 says poll calls job.Claimer.Claim for jobs, and ADR 282 decision 1 accepts one runner design for both tools.
- Is the join token one-use with short life? Yes. ADR 133 decision 2 says one join, one-hour default, secret shown once with only SHA-256 kept, revocable.
- What happens when a runner dies during a job? ADR 131 decisions 7 and 8 give renew, heartbeat, lost-claim and takeover behavior; the milestone exit test expects lease expiry and takeover.
- What lease length, renew interval and takeover delay does the server use? Provisional decision, not security semantics and touching no owner-tagged words: lease 60 seconds, renew every 20 seconds, takeover after expiry plus 30 seconds grace. Benchmark: AWS SQS visibility timeout practice of a short lease with renewal. The effective values show on the pool read, so an operator sees them.
- How does a runner recover when the join response is lost after the store insert? Retry with the same token gets token-used. The operator retires the orphan record and creates a fresh token. ADR 133 decision 2 gives one-use consume and token-used.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
