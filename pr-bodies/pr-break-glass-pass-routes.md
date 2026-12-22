## What changed and why

Issue: #4116

Change: openspec/changes/archive/2026-12-22-break-glass-pass-wiring

This branch is on top of `claude/break-glass-request-audit`. Merge that pull request first.

A gate in `enforce` mode that fails refuses each write that it covers. Main has the break-glass pass for this case (ADR 224 decision 13) in `pkg/gate` and in both stores, but no person could get one. This pull request makes the path reachable.

- `POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass` with `{"reason": "..."}` issues a pass and answers 201. It needs `namespace:break-gate-error`, a console session and a fresh sign-in. The setting `freshAuthEnabled` does not turn the fresh sign-in off (ADR 385 decision 5).
- The header `X-Dustpan-Break-Glass-Pass` carries the pass on each state write that the gates check. `internal/api/stategate` reads it for all four adapters.
- A pass is for the person of the refused write, the stable ID of the unit and the operation kind. It works one time, for 15 minutes.
- A final gate of the installation in error also needs `installation:break-gate-error`. The pass stores that answer (`passes_final`), and the use checks it.
- Both actions are in no built-in role (ADR 230 decision 2).
- The issue and the use each write an `override` entry with the pass, the record and each gate. Each refusal writes a denial entry.
- The docs page is `docs/guides/state-write-gates.md#pass-a-gate-in-error`. The glossary has "Gate in error" and "Break-glass pass".

Schema: a new column in the baseline. No tag shipped this schema.

### Differences between the change and main

- The proposal said that main has no store, no header and no proof decision. The store is on main, and ADR 373 decision 3 decides the header and the proof. The text now matches.
- `pkg/gate` compared the unit reference that the adapter gave, and the adapters give no stable ID. So no pass could match. The gate service now reads the stable ID.
- The use entry on main did not name the gates that it passed. ADR 230 decision 5 asks for them. It now does.
- ADR 224 also lets a pass go through an engine that does not answer. `pkg/gate` on main refuses that case. This pull request keeps the stricter rule.
- `pulumi update` does not check the gates at `state.write` on main, so no pass applies there.

### Which client sends the header (task 3.3)

| Client | Sends the header |
| --- | --- |
| OpenTofu with the HTTP backend | Yes, with the setting `headers`. Tested with OpenTofu 1.10.10, 1.11.14 and 1.12.12. The lock uses the pass. |
| OpenTofu with the `cloud` block | No setting for a header |
| Pulumi CLI | No setting for a header |

### Known limits and open questions

- **Who can give the actions.** A granter must hold each action that it gives, and no built-in role holds these two. So only the bootstrap administrator token can make the first role and grant. With `freshAuthEnabled` on, that token is refused with `mfa.fresh-step-required`, so the first grant must come before the setting. The guide says so. No ADR settles another way.
- **Review.** ADR 224 decision 13 says that the break-glass review of ADR 142 holds for a pass. ADR 142 has no kind for it, and main wires the review service to no consumer. The audit log is the record for now.
- A revoke of the grant after the issue does not end the pass (15 minutes and one use at most).
- A decision record names its unit by name. A unit that is deleted and made again with the same name gets the pass of the old record. A unit that is gone gets no pass.

### Scenarios and tests

The route, the header and the actions are new, so these tests do not compile on main.

| Scenario | Test |
| --- | --- |
| Issue: 201 and the audit entry | `TestIssueBreakGlassPassAnswersThePass`, `TestIssueStoresThePassAndItsEntry` |
| No fresh authentication, access token | `TestIssueBreakGlassPassNeedsAFreshPerson`, `TestIssueRefuses` |
| No action, not the holder, no gate in error, unknown record | `TestIssueBreakGlassPassNeedsTheAction`, `TestIssueBreakGlassPassMapsEachRefusal`, `TestIssueRefuses` |
| Hostile input at the handler, the service and the adapter | `TestIssueBreakGlassPassRefusesHostileInput`, `TestIssueRefusesHostileText`, `TestAdmitRefusesABadPassHeader` |
| Final gate of the installation | `TestIssueForAFinalGate`, `TestBreakGlassFinalGateNeedsItsPass`, conformance case "a pass keeps its answer for final gates" |
| Stable ID of the unit | `TestBreakGlassNamedUnitUsesItsStableID`, `TestBreakGlassUnitSourceErrorRefuses` |
| No built-in role holds the actions | `TestNoBuiltInRoleBreaksAGateError` |
| Each adapter gives the header | `TestStateWriteGivesThePassHeader` in the four adapters |
| Refusal, pass, one write, refusal, with the real CLI on both stores | `TestTofuHTTPBreakGlassPass` |
| Round trips | "break-glass pass issue" 41, "lock with a break-glass pass" 68 |

### Removal of each guard

Each row is one guard that was removed for one test run, on the code after the merge of main.

| Guard removed | Test that fails |
| --- | --- |
| service: fresh step | `TestIssueRefuses` |
| service: action | `TestIssueRefuses` |
| service: person | `TestIssueRefuses` |
| service: session credential | `TestIssueRefuses` |
| service: principal record | `TestIssueRefuses` |
| service: holder of the refused write | `TestIssueRefuses` |
| service: result is error | `TestIssueRefuses` |
| service: decision point | `TestIssueRefuses` |
| service: gate in error exists | `TestIssueRefuses` |
| service: record of the namespace | `TestIssueRefuses` |
| service: record ID form | `TestIssueRefusesHostileText` |
| service: installation action | `TestIssueForAFinalGate` |
| service: final mark on the pass | `TestIssueForAFinalGate` |
| service: entry text | `TestEntryTextIsOneSafeLine` |
| service: unit is gone | `TestIssueRefuses` |
| adapter: header form | `TestAdmitRefusesABadPassHeader` |
| adapter: two header values | `TestAdmitRefusesABadPassHeader` |
| adapter tofuhttp drops the header | `TestStateWriteGivesThePassHeader` |
| adapter tfe drops the header | `TestStateWriteGivesThePassHeader` |
| adapter pulumi drops the header | `TestStateWriteGivesThePassHeader` |
| adapter inventory drops the header | `TestStateWriteGivesThePassHeader` |
| use: final gate | `TestBreakGlassFinalGateNeedsItsPass` |
| use: unknown gate reads as final | `TestUnknownGateInErrorReadsAsFinal` |
| use: unit with no stable ID | `TestStableUnitNeedsAnID` |
| roles: custom only | `TestNoBuiltInRoleBreaksAGateError` |

Not run: the removal of the guards of the HTTP handler (fresh step, record ID, reason, denied entry of the installation action, no route with no service) and of the read of `passes_final` in the store.

### Usability check

An agent followed the guide with `opendustpan dev` and OpenTofu 1.12.12. Each command worked. The guide did not need an outside source.

```text
apply under the gate in error        Error acquiring the state lock (HTTP remote state endpoint invalid auth)
find the record                      the server log names record gdr-... and the gate namespace/dev/broken
ask for a pass with an access token  403 mfa.fresh-step-required
ask with an unknown record           404 gate.not-found
ask with no reason                   422 gate.invalid
ask in the console session           201, operation "lock", expiresAt 15 minutes later
apply with the pass                  Apply complete! Resources: 0 added, 0 changed, 0 destroyed.
apply again with the used pass       Error acquiring the state lock
audit log                            two override entries (issue and use), three denied entries
```

## Use of AI tools

- Tool: Claude Code
- Parts it wrote: the code, the tests, the documentation and this text

## Checklist

- [ ] I understand all of this change and can explain it without the help of a tool.
- [x] Each commit is signed off (`git commit -s`).
- [ ] `make check` passes with zero findings. The output is below.
- [ ] A change to an endpoint passes `make e2e`.
- [x] A change that a user can see has its page in the user documentation.

## Output of the checks

`make check` was not run: CI runs it. These checks ran:

```text
After the merge of the request audit branch and main:
golangci-lint, changed packages            26 findings, all fixed; NOT run again after the fixes
golangci-lint --build-tags e2e ./e2e       1 finding, fixed; NOT run again after the fix
go test pkg/access pkg/gate internal/gatepasssvc internal/store/gatestore
        internal/api/inventory internal/api/tfe internal/api/tofuhttp      ok, after the fixes
go vet pkg/dustpan internal/api/server pkg/gate                            ok, after the fixes

After the merge, before the lint fixes:
go vet (pkg, internal, cmd, e2e)           ok
go test pkg/identity pkg/freshstep pkg/session/... internal/signinsvc internal/sessionauth
        internal/clientgen/... internal/tools/sdksurface internal/api/stategate internal/api/apidesc    ok
go test internal/api/pulumi                ok
go test internal/api/server -run 'BreakGlass|CallerAccess|Review|Pass'     428 passed
go test internal/servertest -run RoundTrip ok (the budget of the issue is 41, main adds 2)
make docs-lint                             0 hard findings
make openspec-validate                     ok

Before the merge, not run again after it:
e2e TestTofuHTTPBreakGlassPass             ok, OpenTofu 1.10.10, 1.11.14 and 1.12.12, both stores
```

Not run, left to CI: `make check`, `make test-changed`, the complete `pkg/dustpan` and `internal/api/server` suites, the complete store suites, `-race`, nilaway and the complete e2e suite.
