## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the implementer's notes (the pull request body) before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Already on main

- [x] 1.1 One-use join: a second join with one token gets token-used and stores no second runner. Confirmed by: `pkg/runner/runnertest/cases.go:166` (testJoinTokenSingleUse), `pkg/runner/store.go:96` (Join), `pkg/runner/token.go:17-77`.
- [x] 1.2 Expired and revoked join tokens: an expired token gets token-expired, a revoked token gets token-used, and no runner is stored. Confirmed by: `pkg/runner/runnertest/cases.go:194` (testJoinTokenExpiredRevoked), `internal/api/runnerapi/errors.go:154-156`.
- [x] 1.3 Join-token routes: create, list without the secret, revoke, a token of another pool, a signature of another key, and the 1 hour default and 7 day maximum of the TTL. Confirmed by: `internal/api/runnerpools/routes.go:66-103`, `internal/api/runnerpools/admin_test.go:252` (TestPoolAndTokenLifecycle), `internal/api/runnerapi/refusal_test.go:223` and `:241`, `pkg/runner/token_test.go:16` (TestJoinTTL), `pkg/runner/token.go:19-21`.
- [x] 1.4 Lease takeover and its audit entry: a takeover is a claim, and the claim writes its runner:claim audit entry in the same transaction for a phase that changes resources; a stale claim after a takeover gets ErrClaimLost. Confirmed by: `pkg/job/claimer.go:1041` (claimEntries), `pkg/job/jobtest/claimbound.go:20` (testClaimTwoTakeovers).
- [x] 1.5 Proof check, nonce, renew owner, lease, claim of both tools, heartbeat and the live log read with unit:read-logs. Confirmed by: `pkg/runner/token.go:233-339`, `pkg/runner/store.go:200` and `:244`, `internal/api/runnerapi/protocol.go:240` (heartbeat) and `:339` (poll), `internal/api/runnerapi/claims.go:225` (renewClaim), `internal/api/jobs/logs.go:286`.

## 2. Failing tests first

- [ ] 2.1 Write the route test TestJoinTokenTTLRoute in NEW file `internal/api/runnerpools/join_token_ttl_test.go`: a create with ttl 0 gives an expiry of 1 hour after the create, and a create with ttl 8 days gets 400 with runner.invalid and stores no token. Check: `go test ./internal/api/runnerpools -run TestJoinTokenTTLRoute` passes. Record in the pull request body whether it passes on main.
- [ ] 2.2 Write failing test TestTfeAgentTokenRefused in NEW file `internal/api/tfe/agent_token_refused_test.go`: `POST /api/v2/agent-pools/{id}/authentication-tokens` gives a JSON:API error that names `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/join-tokens`, and stores nothing. Check: `go test ./internal/api/tfe -run TestTfeAgentTokenRefused` fails on main (`internal/api/tfe/routes.go` has no agent token route), passes after.
- [ ] 2.3 Write failing conformance case testRequiredLabelsSubset in NEW file `pkg/job/jobtest/labels.go`, and add it to the suite list in `pkg/job/jobtest/jobtest.go`: a job with required labels is claimed only by a runner of the pool that holds each required label (exact match per label; a runner with more labels matches); a runner that misses one label gets no work, and the job stays queued. Check: `go test ./pkg/job/jobtest` fails on main (`pkg/runner/member.go:164` says that a job does not match on labels), passes after; `go test -timeout 60m -run Job ./internal/store/sqlite ./internal/store/postgres` passes after.
- [ ] 2.4 Write failing test TestJobReadMissingLabels in NEW file `internal/api/jobs/missing_labels_test.go`: the read of a queued job lists each required label that no runner of the pool reports, and lists none when a runner matches. Check: `go test ./internal/api/jobs -run TestJobReadMissingLabels` fails on main, passes after.

## 3. Build

- [ ] 3.1 Add the required labels to the job spec, and the subset match to the durable claim query of the job store adapters. Change the comment at `pkg/runner/member.go:164` to say that a job matches on its required labels. Check: 2.3 passes on the reference store, SQLite and PostgreSQL.
- [ ] 3.2 Add the list of missing labels to the job read. Check: 2.4 passes.
- [ ] 3.3 Add a row for `POST /api/v2/agent-pools/{id}/authentication-tokens` to `internal/api/tfe/routes.go` with the authorization action ActionNamespaceManageRunners. The handler refuses the request with the JSON:API error of 2.2 and writes the denial to the audit log. Check: 2.2 passes.

## 4. Side effects (computed from main)

- [ ] 4.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 5. Definition of done

- [ ] 5.1 Add e2e steps: a request to create a TFE agent token is refused with the error of 2.2; a job with a required label that no runner holds stays queued and its read lists the label; a runner with the label joins and claims the job. Update the existing guide `docs/guides/runner-pools.md` with the required labels, the missing-labels read and the TFE agent token refusal, and run each command on the page. Check: the runner slice of `make e2e` passes on SQLite and PostgreSQL. `make docs-lint` passes on the edited guide.
- [ ] 5.2 Agent pre-run (human run-through in person-steps (runners 5.2)): Usability check: a runner operator finds from `docs/guides/runner-pools.md` alone why a job stays queued and which label to add, and the TFE agent token error names its one command. Check: Manual walk-through recorded in the pull request body. Record the transcript in the pull request body.
- [ ] 5.3 Run full check with race, lint and conformance suites. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
