---
version: 6
---

Issue: #1037.

## Why

**Persona: runner operator.** An operator needs to know when to drain a runner and when to retire it. The signed join and retired key test covers part of the flow. It does not show what happens to a live claim in the full launcher flow.

The user path this change must make work:

1. **API.** Create a runner pool and mint a join token through the tool-neutral API.
2. **E2e.** Join a pinned real runner and run plan and apply jobs with a local launcher in a sandboxed process.
3. **Docs page.** Cancel one job, drain the runner, retire it, and read each answer and the docs page.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Caller without the pool read grant lists pools. | 403 with the runner forbidden code. Run `make e2e` to show the missing grant. | `make e2e` |
| Join with a revoked or used token. | 401 `token-used`. Use a fresh token. | `make e2e` |
| Join with an unknown token. | 404 `not-found`. Check the token source. | `make e2e` |
| Send a signed heartbeat after retirement. | 403 `retired`. Stop the runner. | `make e2e` |

Evidence for the claims above:

- Management uses `/api/dustpan/v1/namespaces/{namespace}`. Create a pool with POST to `runner-pools`. Drain and retire use POST to `runners/{runner}/drain` and `runners/{runner}/retire` (`internal/api/runnerpools/routes.go:64-70,106-107`).
- A signed join uses `POST /runner/v1/join` (`internal/api/runnerapi/routes.go:74`).
- No ServedRoutes symbol exists in pkg, internal or cmd outside tests. Proof: rg -n -F --glob '!*_test.go' 'e2e.ServedRoutes' pkg internal cmd matches 0

## What Changes

- Drive every runner management route and every runner protocol step in e2e with a pinned real runner and a local launcher in the sandboxed process.
- Cover plan, apply, cancel, drain and retire with no retry mask, with refusals, claim expiry, drain race, Idempotency-Key replay on drain and retire, both stores over TLS and cleanup.
- Add the operator docs page for pool setup, join, drain and retire.

Out of scope:

- Runner management path names and route behavior
- Launcher run and helper modes
- Job cancel semantics beyond driving the cancel route
- Console run page

Depends on:

- add-e2e-step-runs-real-runner-pool-route-move
- add-e2e-step-runs-real-launcher-binary-modes
- add-job-session-paths-runner-2
- add-job-service-routes-start-1
- `add-e2e-step-runs-real-launcher-binary-modes` (the part before it in the split)

## Usability

Where the path still costs the person time or surprises them:

- The operator still repeats pool, token and runner id across four calls; one worked example with copyable commands lowers that cost.
- Drain to let current work finish. Retire to revoke access now. The guide must show how to check for open work before retirement. Retirement returns 204 even with a live claim. It expires claims in the same transaction and ends job sessions. The takeover rules apply.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- `TestRunnerRefusesRevokedJoinAndRetiredKey` checks a revoked token and the runner list before a fresh join. It retires an idle runner (`e2e/runner_real_flow_test.go:20`).
- `TestJoinIsRefused` distinguishes used and unknown tokens. `TestRetiredRunnerIsRefused` polls for work before retirement and checks the next heartbeat (`internal/api/runnerapi/refusal_test.go:186,278`).
- `Retire` expires claims in both stores (`internal/store/sqlite/runner.go:897`, `internal/store/postgres/runner.go:864`). `testRetireEndsSessions` checks session lookup (`pkg/runner/runnertest/cases.go:841`).
- `TestRunnerControlRepeatedKey` checks two 204 responses and one retirement event. This does not prove stored replay (`internal/api/runnerapi/flow_test.go:1338`).
- See `ServedRoutes` (`e2e/coverage.go:43`) and `TestRunnerManagementInMaintenanceMode` (`pkg/dustpan/runners_maintenance_test.go:104`).

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 133, decisions 2 (owner), 3 and 8.** ADRs 204, 350 and 386 extend ADR 133. Decision 8 still applies.

- "The token is good for one join."
- "A retired runner authenticates nothing."
- "The retire expires its claims in the same transaction, and the takeover rules apply."
- The join tests supply the HTTP responses. Retirement needs no prior drain.

**ADR 138, decision 4 (owner).** ADR 210 changes the routes. ADRs 247 and 286 follow ADR 210. The audit rule still applies.

- "Each of these writes one audit entry in the transaction of the change (`runner.AuditRules`):"
- Check one `runner-retired` change for the principal with `namespace:manage-runners`.

**ADR 210: The tool-neutral API: one prefix, resource paths, action names, versions and a style guide** (owner-tagged: decision 6).

- Decisions that apply: 1 (current), 2 (current), 5 (current), 6 (current).
- Changed by: ADR 247 extends decision 3; ADR 286 changes. Chain to the end: ADR 247, ADR 286.
- Current rule: this ADR, with ADR 247, 286.
- Quote: "Each route of the tool-neutral REST API moves under `/api/dustpan/v1/`."
- Quote: "A protocol endpoint that an external system stores (a CLI, a runner, an IdP, a cloud trust policy) is not part of `/api/dustpan/v1` and has no API version."
- Quote: "An operation that is not a create, a read, an update or a delete is a `POST` on a sub-path of its resource"
- Quote: "Each route of the tool-neutral API that changes data (`POST`, `PUT`, `PATCH`, `DELETE`) accepts the header `Idempotency-Key`."
- Effect: This change drives the moved management routes and the runner protocol with a real runner. It moves no path. The protocol stays outside the versioned prefix and drain and retire stay POST sub-paths. Mutating tool-neutral calls send Idempotency-Key.
- Conflict: none.

**ADR 73: Until 1.0, a change can break everything except the tool-compatible APIs** (not owner-tagged).

- Decisions that apply: 1 (current), 4 (extended).
- Changed by: ADR 322 changes decision 6; ADR 322 extends decision 4. Chain to the end: ADR 322, ADR 325, ADR 326, ADR 362, ADR 363.
- Current rule: this ADR, with ADR 322.
- Quote: "Until 1.0, a change can break what is ours."
- Quote: "No compatibility code for unreleased shapes. Do not write a shim, an alias, a second read path or a data conversion for a shape that no tag shipped."
- Effect: The change adds e2e cover only. It writes no shim and no alias.
- Conflict: none.

**ADR 322: No migrations or compatibility code before the first tag** (owner-tagged: decision 1, 2).

- Decisions that apply: 1 (changed), 2 (current).
- Changed by: ADR 325 changes decision 1; ADR 325 changes decision 5; ADR 325 changes decision 6; ADR 326 extends decision 1; ADR 362 changes decision 5. Chain to the end: ADR 325, ADR 326, ADR 362, ADR 363.
- Current rule: this ADR, with ADR 325, 326, 362.
- Quote: "Until the first tag, a pull request changes the schema by an edit of the baseline of each dialect, in place."
- Quote: "Until the first tag, no pull request writes migration, upgrade, compatibility, alias or data-conversion code for a schema or an API shape that no tag shipped."
- Effect: The change writes no migration and edits no baseline because it adds only e2e cover.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Does this part move the pool and runner routes? No. The split scope states this part does not change routes. The route move ships in the pool-route-move dependency under ADR 210 decisions 1, 3 and 5. This part only drives the moved routes.
- Does the runner protocol move too? No. ADR 210 decision 2 keeps a protocol endpoint that a runner stores outside the versioned prefix. The e2e flow drives the protocol where it is.
- Is an alias for the old prefix needed? ADR 73 decision 4 answers it: no shim, alias, second read path or conversion for a shape that no tag shipped.
- Does ADR 210 decision 6 require Idempotency-Key? Yes for management writes, including token creation, drain and retire. The signed join uses the runner protocol. Stored replay on drain and retire remains a requirement. The handlers do not use the key (task 2.1a).
- Does the pinned runner count as a new dependency that needs the owner? No new dependency. The pin names the released runner artifact that the e2e suite already downloads. No package, module or phone-home destination is added.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
