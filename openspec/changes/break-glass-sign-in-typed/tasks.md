## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Write failing tests for the reason limits, hostile characters, alert, audit failure, expiry, setting bound and per-request audit in pkg/session/breakglass_test.go. Check: TestBreakGlassReasonBounds, TestBreakGlassReasonControlChars, TestBreakGlassAuditFailureNoSession, TestBreakGlassLimitFromSetting and TestBreakGlassRequestAuditFailure fail on main
- [ ] 1.2 Write failing tests for a failed assertion with a valid reason, the exempt sign-out, and a tampered cookie in pkg/session/breakglass_test.go. Check: TestBreakGlassBadAssertionNoAlert, TestBreakGlassSignOutExempt and TestBreakGlassTamperedCookie fail on main
- [ ] 1.3 Write failing tests for the stale flag at 89 and 91 days, a refused sign-in, an account never signed in and an identity provider start in pkg/session/breakglass_test.go. Check: TestBreakGlassStaleFlag89And91Days, TestBreakGlassRefusedNotATest, TestBreakGlassNeverSignedIn and TestBreakGlassIdPStartedRefused fail on main
- [ ] 1.4 Write a conformance test for the store method that records the last test in the NEW file pkg/store/storetest/breakglass_conformance_test.go (the conformance suite package pkg/store/storetest). Run it from the NEW test files internal/store/sqlite/breakglass_conformance_test.go and internal/store/postgres/breakglass_conformance_test.go. Check: `go test -timeout 60m ./pkg/store/...` fails on main
- [ ] 1.5 Write a failing test for the early end by session generation in pkg/session/generation_test.go. Check: TestBreakGlassEarlyEnd fails on main

## 2. Implementation

- [ ] 2.1 Add the claims constructor, alert, notification, WARN line, generation read, setting read and expiry check in pkg/session. Check: `go test ./pkg/session/...`
- [ ] 2.2 Edit the baseline migration of each dialect for the last-test column, add the store method and update the table list. Add the new file internal/store/sqlite/migrations/0001_baseline.sql and add the new file internal/store/postgres/migrations/0001_baseline.sql. The store port method is NEW in pkg/store/store.go. Add the adapter of each dialect in the NEW files internal/store/sqlite/breakglass.go and internal/store/postgres/breakglass.go. The conformance suite is pkg/store/storetest. Check: `sqlc diff` is clean and the conformance test passes on both adapters
- [ ] 2.3 Add the last test time and the stale flag to the principal response in internal/api/server/principals.go. Check: `go test ./internal/api/server/...`
- [ ] 2.4 Add the console banner with the docs link in the console repository (OpenDustpan/console), in the NEW file src/BreakGlassStaleBanner.tsx. Check: Browser test of the console repository shows the banner

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request
- [x] 3.2 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Wire the route with its authorization actions in the route declaration internal/api/server/passkeysignin.go:122 and its adapter file internal/api/server/passkeysignin.go. Check: The route test lists the sign-in route with its actions
- [ ] 4.2 Extend TestBreakGlassPasskey in e2e/passkeysignin_test.go to verify the principals flag with the real binary over TLS. The existing test drives `POST /api/dustpan/v1/sign-in/passkey/finish` with a break-glass passkey credential and a typed reason and checks the session, alert and audit entry. Check: `make e2e` drives the sign-in with the real binary over TLS and reads the flag.
- [ ] 4.3 Add the docs page in the same pull request, in the NEW file docs/guides/break-glass-sign-in.md. Check: `make docs-lint` and a test that runs each command
- [ ] 4.4 Agent pre-run (human run-through in person-steps (break-glass-sign-in-typed 4.4)): Run the usability check. Check: The persona completes the path from the docs page and each error names one command. Record the transcript in the pull request body.
- [ ] 4.5 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

## 5. Reason validation on the existing passkey route

- [x] 5.1 Check the original reason against the audit text rules before recording the trimmed reason. TestPasskeySignInBreakGlassReasonLimits covers one and 500 Unicode characters, the full audit reason and the bounded notification. TestPasskeySignInBreakGlassInvalidReason covers HTTP 400, no cookie and no alert. TestCompletePasskeyBreakGlassNeedsAReason checks refusal audits.
- [ ] 5.2 The reason check alone does not provide sealed reason claims for later requests. Keep the session, expiry, generation and per-request audit tasks above open until those paths are verified.
