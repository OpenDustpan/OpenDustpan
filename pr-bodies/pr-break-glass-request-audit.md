## What changed and why

Issue: #624

Change: openspec/changes/break-glass-sign-in-typed

ADR 70 decisions 24 to 26 say that the audit log records each action of a break-glass session, and that the server refuses an action that it cannot record. Main wrote the sign-in only, and it dropped the typed reason after the sign-in.

- The stored session keeps the reason of a break-glass sign-in (`sessions.sign_in_reason`, at most 500 characters, in the baseline of each dialect and in the backup column lists).
- Each request of a break-glass session writes one audit entry `session:break-glass-request` in the installation scope before the request does work. The entry holds the session, the method, the pattern of the route and the reason.
- A failed write answers 503 with `break-glass.request-unrecorded` and `Retry-After`. The request does no work.
- `POST /api/server/sign-out` is exempt. It writes its own entry, with the reason, in the transaction that ends the session.
- A session with no valid stored reason answers 401. It can still sign out.
- A refused request of an ended, expired or disabled session leaves a bounded `denied` entry: the first one in a minute, and a count of the others.
- The sign-in writes one WARN line after the commit.

**One place.** `sessionauth.Checker` is the only code that turns a session cookie into a principal, for every adapter. `Sessions.Authenticate` takes the facts of the request as an argument and writes the entry before it answers. So an adapter cannot get the principal of a break-glass session with no entry. The checker refuses a match that the service did not mark as recorded (second layer). The exemption is the route scope `ScopeSignOut`, so a new route gets the audit by default. `TestEveryRouteRecordsBreakGlassRequests` sends a request to each route of the served handler.

Schema: a new column in the baseline. No tag shipped this schema.

### Differences between the change and main

- The change named "session end routes" as exempt. Main has only the sign-out. The end by an administrator is a request of the administrator.
- Main has no refresh route and no streaming route that takes a session. The design says what each kind of route does.
- The change text promised a special 401 text for an expired session. Main answers the plain `auth.unauthenticated`. The text now matches.
- Task 1.2 was ticked and the spec asks for a WARN line at a sign-in. Main had none. This pull request adds it.
- ADR 297 describes sealed cookies. Main keeps stored sessions, so the reason is in the stored session.

### Known limits

- A database that refuses every write also refuses the sign-out, because the end of the session writes its entry in its own transaction. This rule is on main.
- A request that fails the site check or the CSRF check stops before the server reads the session, so it has no entry.
- A poll writes one entry each time. The session limit bounds the count.

### Scenarios and tests

| Scenario | Test | On main |
| --- | --- | --- |
| Session actions recorded, for each adapter | `TestEveryRouteRecordsBreakGlassRequests` | 0 entries for each route, want 1 |
| The entry holds the session, the route and the reason | `TestBreakGlassRequestIsRecorded`, `TestEntryHoldsTheFactsOfTheRequest` | does not compile: the API is new |
| Refused request: 503 and no work | `TestBreakGlassRequestHostile`, `TestEveryRouteRecordsBreakGlassRequests` | does not compile |
| Sign-out exempt | `TestBreakGlassSignOutIsExempt`, `TestEveryRouteRecordsBreakGlassRequests` | does not compile |
| Missing or hostile stored reason | `TestBreakGlassReasonHostile`, `TestBreakGlassSessionWithNoReason` | does not compile |
| The session keeps the reason, both adapters | `sessiontest`, "a session keeps the reason of its sign-in" | does not compile |
| WARN line of a sign-in | `TestCompletePasskeyBreakGlassRaisesTheAlert` | `log = "", want one line of the break-glass sign-in with the reason` |
| Real server | `TestBreakGlassPasskey` (e2e) | not run on main |

Routes that took a session in the coverage test: server 217, inventory 46, pulumi 33, profiles 23, registry 20, runnerpools 13, sinks 13, jobs 11, trustrules 10, context 9, unitsettings 7, issuer 6, selfservice 6, triggers 6, audit 4, changeorders 4, decisionrecords 2, drift 2, sourcefilter 2, state 1, tfe 1. The runner protocol, the Git host webhook and the OpenTofu HTTP backend take no session.

### Removal of each guard

Each row is one guard that was removed for one test run. The runs were before the merge of main.

| Guard removed | Test that fails |
| --- | --- |
| no recorder accepted | `TestBreakGlassRequestNeedsARecorder` |
| bad request name accepted | `TestBreakGlassRequestHostile` |
| failed write ignored | `TestBreakGlassRequestHostile` |
| missing reason accepted | `TestBreakGlassReasonHostile`, `TestBreakGlassRequestHostile` |
| hostile reason accepted | `TestBreakGlassReasonHostile` |
| reason not checked at admission | `TestBreakGlassRequestHostile` |
| refused request not recorded | `TestBreakGlassRefusedRequestIsRecorded`, `TestBreakGlassRequestHostile` |
| route length not bounded | `TestBreakGlassRequestHostile` |
| control characters in the route | `TestBreakGlassRequestHostile` |
| nil recorder set | `TestBreakGlassRequestNeedsARecorder` |
| second layer in the checker | `TestBreakGlassNeedsARecordedRequest` |
| sign-out writes the request entry | `TestBreakGlassNeedsARecordedRequest`, `TestEveryRouteRecordsBreakGlassRequests` |
| sign-out route has the common scope | `TestEveryRouteRecordsBreakGlassRequests` |
| sign-out entry has no reason | `TestEveryRouteRecordsBreakGlassRequests` |
| decision record hides the 503 | `TestEveryRouteRecordsBreakGlassRequests` |
| pulumi mapping | `TestEveryRouteRecordsBreakGlassRequests` |
| tfe mapping | `TestEveryRouteRecordsBreakGlassRequests` |
| capabilities hides the 503 | `TestEveryRouteRecordsBreakGlassRequests` |
| problem mapping | `TestEveryRouteRecordsBreakGlassRequests` |
| recorder not wired | `TestEveryRouteRecordsBreakGlassRequests` |
| refused entries have no bound | `TestBreakGlassSessionWithNoReason` |
| failed refused append keeps the window | `TestRefusedBreakGlassRequestAppendFails` |
| count of a flush dropped | `TestShutdownFlushWritesRefusedBreakGlassRequests` |
| append error swallowed | `TestBreakGlassRequestAppendFails`, `TestEveryRouteRecordsBreakGlassRequests` |
| sign-in drops the reason | `TestCompletePasskeyBreakGlassRaisesTheAlert` |
| no WARN line | `TestCompletePasskeyBreakGlassRaisesTheAlert` |

### Not done

- Task 5.1 (`make check`) is for CI.
- Task 5.2 (the usability check) stays open: the path of the guide needs a passkey in a browser, and this environment has none. `TestBreakGlassPasskey` drives the same path with a virtual passkey. The change is not archived for this reason.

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
After the merge of main (merge base 7ddd34e):
golangci-lint, changed packages            0 issues
golangci-lint --build-tags e2e ./e2e       0 issues
make generate, sdksurface, openapi.json, client golden files: new run, no difference
go build ./..., go vet (pkg, internal, cmd, e2e)   ok
go test ./pkg/dustpan -run 'BreakGlass|APIDescription|EveryRoute'   21 passed
go test internal/clientgen/... internal/tools/... pkg/session/... internal/signinsvc
        internal/sessionauth internal/errcode      1195 passed
make docs-lint                             ok
make openspec-validate                     338 passed, 0 failed

Before the merge of main, not run again after it:
go test ./pkg/dustpan                      ok (429 s)
store tests -run 'Session|Backup|Column|Portable|BreakGlass|DevData|MaintenanceRevo'
        sqlite ok (64 s), postgres ok (264 s)
e2e TestBreakGlassPasskey                  ok
the removal of each guard
```

Not run, left to CI: `make check`, `make test-changed`, the complete `internal/api/server` suite, the complete store suites, a complete `-race` run, nilaway and the complete e2e suite. An earlier `-race` run was stopped because of the load of the machine. It passed the packages up to `internal/api/selfservice`.
