## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.
- [x] 0.2 Rewrite the stale tasks to the current rules (2026-12-19, main 287a757). Main keeps stored sessions (`pkg/session/store.go`, `Store.CreateSession`), not the sealed cookies of ADR 297, so the reason and the expiry live with the stored session, not in a cookie. ADR 70 decision 26 now says a test every 30 days, with a setting of at most 45 days (owner comment on issue 628, 2026-10-15), not 90 days. The list of break-glass accounts (`GET /api/dustpan/v1/break-glass/accounts`, `internal/api/server/break_glass.go`) is the API of the break-glass accounts, so the test state goes there, not on the generic principal response. The guide `docs/guides/break-glass-accounts.md` holds the break-glass sign-in, so the docs go there, not to a new page. The e2e passkey sign-in exists (`e2e/passkeysignin_test.go`, `TestBreakGlassPasskey`), so the e2e step is not blocked.

## 1. Done on main before this change

- [x] 1.1 A break-glass sign-in needs a typed reason of 1 to 500 characters with no control or hidden character, and the passkey assertion is checked first. Evidence: `internal/signinsvc/passkey.go` (`CompletePasskey`, `breakGlassStart`), `TestPasskeySignInBreakGlassReasonLimits`, `TestPasskeySignInBreakGlassInvalidReason`, `TestCompletePasskeyBreakGlassNeedsAReason`.
- [x] 1.2 The sign-in writes the alert audit entry and the `break-glass.used` notification in the transaction of the session. A failed write gives no session. Evidence: `internal/signinsvc/passkey.go` (`start.Alert`), `TestCompletePasskeyBreakGlassRaisesTheAlert`, the e2e step `TestBreakGlassPasskey`.
- [x] 1.3 The session limit is the setting `session.breakGlassMaxLength` (default 1 hour, 5 minutes to 12 hours), absolute from the sign-in. Evidence: `pkg/session/breakglass.go`, `TestBreakGlassSessionEndsAtTheLimit`, `checkBreakGlassLimitSetting` in `e2e/passkeysignin_test.go`.
- [x] 1.4 An administrator ends a session early with the session generation, and each request checks the generation. Evidence: `pkg/session/service.go` (the generation check of each session read), `pkg/session/generation_test.go`.
- [x] 1.5 A sign-in through the identity provider never gives a session of a break-glass account. Evidence: `internal/signinsvc/service.go` (`SignInPrincipal` refuses a principal with `BreakGlass`), `internal/signinsvc/refuse.go`.

## 2. The regular test (issue 628)

- [x] 2.1 Add the setting `principal.breakGlassTestPeriod`: default 30 days (`720h0m0s`), 24 hours to 45 days (`1080h0m0s`), in whole seconds. A longer period reduces security. A read of the period that fails, or a value outside the bounds, answers an error: the list and the add fail closed and never use the default in place of the stored value. Check: `TestParseBreakGlassTestPeriod`, `TestBreakGlassTestPeriodNow`, `TestBreakGlassListFailsClosedOnTestPeriodRead`, `TestBreakGlassAddFailsClosedOnTestPeriodRead`, `internal/cli/settings_api_guard_test.go`.
- [x] 2.2 Add the port `principal.BreakGlassSignInReader` and its conformance suite `principaltest.RunBreakGlassSignIns`. Both SQL adapters run it. The last test is the last sign-in of the account: the column `principals.last_sign_in_at_ms`, which the session create sets in its own transaction, so a refused sign-in is not a test and the schema does not change. Check: `TestBreakGlassSignInConformance` in `internal/store/sqlite` and `internal/store/postgres`.
- [x] 2.3 Add `Service.LastBreakGlassTests` and `principal.BreakGlassTestDue` with a hostile table: an account that is not a break-glass person of the installation, a store without the read, a read that fails, and a period outside the bounds. Check: `TestLastBreakGlassTestsHostile`, `TestBreakGlassTestDueHostile`, `TestBreakGlassTestDue` (29, 30 and 31 days, and an account that never signed in).
- [x] 2.4 Show `lastTestAt`, `testDueAt` and `testDue` on each account of `GET /api/dustpan/v1/break-glass/accounts`, and the effective `testPeriod` on the list. A failed read answers an error and shows no account. Check: `TestBreakGlassListShowsTheTest`, `TestBreakGlassListFailsClosedOnSignInRead`.
- [x] 2.5 Regenerate the API description and the clients with their generators. Check: `make generate`, `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`, `go run ./cmd/sdksurface -write`.
- [x] 2.6 Document the test in `docs/guides/break-glass-accounts.md` ("Test each account"). Check: `make docs-lint`.
- [x] 2.7 Extend the e2e step `TestBreakGlassPasskey`: after the sign-in, the list shows the last test of the account and no test of the other account, with the period `720h0m0s`. Check: `make e2e E2E_FOCUS=TestBreakGlassPasskey`.

## 3. The audit of each request of a break-glass session (issue 624)

- [x] 3.1 Keep the reason of a break-glass sign-in with its stored session: edit the baseline of each dialect in place, and update the backup table list. Check: `sqlc diff` is clean, and the session conformance suite proves the round trip in both adapters (`sessiontest`, case "a session keeps the reason of its sign-in").
- [x] 3.2 Write one audit entry for each request of a break-glass session, with the session ID and the reason. When the write fails, answer 503 and do no work. The sign-out and the end of a session are exempt, so that a person can always end a session. Check: a hostile table at the session service and at the HTTP handler, each with a test that fails when its guard is removed: `TestBreakGlassRequestHostile`, `TestBreakGlassReasonHostile`, `TestBreakGlassSignOutIsExempt`, `TestBreakGlassRefusedRequestIsRecorded`, `TestBreakGlassNeedsARecordedRequest` and `TestEveryRouteRecordsBreakGlassRequests`, which sends a request to each route of each adapter.
- [ ] 3.3 Document the audit of each request in `docs/guides/break-glass-accounts.md`, and extend `TestBreakGlassPasskey` to read the entry of a request of the session. Check: `make docs-lint` and `make e2e E2E_FOCUS=TestBreakGlassPasskey`.

## 4. Moved out of this change

- [x] 4.1 The console banner for `testDue` belongs to the repository `OpenDustpan/console` (ADR 8). It is a follow-up there, and this change does not build it.
- [x] 4.2 The mark "used, not reviewed" and the review of a use belong to the break-glass review of ADR 142. They are not part of this change.

## 5. Definition of done

- [ ] 5.1 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
- [ ] 5.2 Agent pre-run of the usability check: the persona completes the path from the guide, and each error names one command. Record the transcript in the pull request body.
