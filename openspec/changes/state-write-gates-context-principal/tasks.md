## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add a failing test in internal/api/stategate: the audit entry of a refused subject has the fixed reason, for an agent, an unknown kind and a disabled principal. Check: the test finds one entry for each, and fails on main.
- [x] 1.2 Main has it: `TestGuardStateWriteGates`. Add failing gate evaluation tests in pkg/gate/gate_test.go at state.write (pkg/gate/statewrite.go:65, Service.GuardStateWrite) for an agent gate against each caller kind. Check: New GuardStateWrite test with context.principal.kind == agent passes only for the agent kind.

- [x] 1.3 Check that an agent record with a person label or no label, an unknown or empty stored kind and a disabled principal fail before group lookup. Check: `TestSubjectRefusesIneligibleStoredPrincipal` fails before the stored record check and passes after it.

## 2. Fix

- [ ] 2.1 WAITS for the credential of an agent. Give gate.PrincipalAgent for a caller with a credential that proves the agent and the person of the Dusty session or of the approval (ADR 402). Keep the refusal and `TestSubjectRefusesAgentKind` for each agent with no such credential. Check: both tests pass, and the first fails when the proof is not read.
- [ ] 2.2 WAITS for 2.1. Use the same subject at the access limits and at change.propose. Check: a test at each point sees the kind agent for a proven agent and a refusal for each other agent.
- [ ] 2.3 Say in docs/guides/state-write-gates.md which reason the audit entry has, that no caller has the kind agent yet, and that a stored gate for agents starts to match when the first such credential exists. Check: `make docs-lint` passes.

- [x] 2.4 Refuse ineligible stored principals before group lookup. Correct the guide on unknown kinds. The gate suite checks an agent-only condition with resolved facts. It does not issue agent credentials.
- [ ] 2.6 Change the reason of the existing entry in internal/api/stategate/stategate.go for a refused subject. A denial of the job model reaches it as identity.ErrDenied too, so give the refused subject its own sentinel in pkg/gate that wraps identity.ErrDenied. Do not add a second entry. Check: test 1.1 passes, and a denial of the job model keeps its reason.

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 WAITS for 2.1. Run an e2e step with a forbid gate on context.principal.kind == agent and a proven agent. Check: the write is denied with gate.denied, and the same write by a person passes.
- [ ] 4.2 Complete the usability check for the namespace administrator path. Check: Usability check: a namespace administrator writes the agent gate from the docs page alone and predicts the outcome for each kind.
- [ ] 4.3 Run make check with zero findings. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
