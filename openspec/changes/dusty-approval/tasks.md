Implementation stays parked. These checks apply when work resumes.

## 1. Before implementation

- [ ] 1.1 Confirm each linked code fact on current main. Record differences. Check the proposal gate before starting code.
- [ ] 1.2 Supply concrete contracts for each affected interface in its own change. Check authorization, errors, time units, paging, concurrency and both dialects against the project rules.
- [ ] 1.3 Add the scenarios below as failing tests first. Show each failure on main for the stated reason before fixing it.

## 2. Scenario checks

Each name in parentheses maps a scenario to a proposed test. For each guard
run the named removal and denial tests directly at the real HTTP handler,
service and both store adapters where applicable. Keep all other inputs
valid. Remove one guard per run. Use fixed clocks and hostile restored rows.
Check the exact refusal, one scoped denial with actor and cause, no protected
lookup on early denial, no unintended write, dispatch or success metadata.
Check every returned and logged field with synthetic canaries.

- [ ] 2.1 Start and End (`TestStart`, `TestEnd`). Check source, owner, timers, cause and retries with `TestSessionGuardRemoval` and `TestSessionDenial`.
- [ ] 2.2 Request and Answer (`TestRequest`, `TestAnswer`). Check bounds, claimant, agent absence, stale batch and digest with `TestAnswerGuardRemoval` and `TestAnswerDenial`.
- [ ] 2.3 Once and Session (`TestOnce`, `TestSession`). Check races, digest, typed confirmation, object and namespace with `TestScopeGuardRemoval` and `TestScopeDenial`.
- [ ] 2.4 HoursGrant, HoursMatch and HoursUnavailable (`TestHoursGrant`, `TestHoursMatch`, `TestHoursUnavailable`). Vary each key, cap, grant, end and dependency read alone in `TestHoursGuardRemoval` and `TestHoursDenial`.
- [ ] 2.5 Always, AlwaysCap, Cut, Policy and Autonomy (`TestAlways`, `TestAlwaysCap`, `TestCut`, `TestPolicy`, `TestAutonomy`). Check no expiry with absent, finite, changed and unreadable caps. Check rule precedence, expiry, fresh step settings and stale grants with `TestPolicyGuardRemoval` and `TestPolicyDenial`.
- [ ] 2.6 Phase and Unattended (`TestPhase`, `TestUnattended`). Check manual, scheduled, background and retry paths, fences and trigger disable links with `TestDispatchGuardRemoval` and `TestDispatchDenial`. Record the dispatch race window.
- [ ] 2.7 Evidence and BadID (`TestEvidence`, `TestBadID`). Check each ID case separately, reason, audit failure, filters and event counts with `TestOriginGuardRemoval` and `TestOriginDenial`.

## 3. Delivery checks for later work

- [ ] 3.1 Check `GLOSSARY.md` for Dusty, Dusty session, approval request, approval rule and hours approval. Add each missing term and its _Avoid_ line. Run `make docs-lint`.
- [ ] 3.2 Verify wiring and routes with `make e2e`. Have a developer follow the guide alone through grant, sign-out, use and end. Record surprises and check each recovery command.
- [ ] 3.3 Compare the evidence with the diff and run `make test-changed` and `make check`. Require zero findings.
