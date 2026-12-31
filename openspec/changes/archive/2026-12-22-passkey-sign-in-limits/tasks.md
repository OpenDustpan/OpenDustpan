## 1. Sign-in

- [x] 1.1 Open the challenge before the budget and use it up in memory. Removal test: `TestPasskeySignInChallengeGivesOneTry` in `internal/api/server`. Denial entry test: the same test reads the entry with the cause `challenge used before`. `TestUsedForgetsTheOldest` in `internal/signinchallenge` checks the bound.
- [x] 1.2 Refuse an end with no valid, unused challenge with 429 when the failure budget is spent, and check each other end. Removal test: `TestPasskeySignInLimits`. Denial entry test: `TestPasskeySignInOverTheBudgetIsRecorded`.
- [x] 1.3 Check the responses in lanes. Removal tests: `TestBreakGlassHasItsOwnLane` in `internal/mfasvc`, and the tests of `internal/turngate`. Entry test: `TestPasskeySignInBusyKeepsTheChallenge`.
- [x] 1.4 Check an unknown passkey against a decoy key. Removal test and denial entry test: `TestSignInCheckTakesTheSameWork`.
- [x] 1.5 Slow the starts over the budget. Removal test: `TestWebauthnStartsUseTheResolvedSourceAddress` in `pkg/dustpan`. Entry test: `TestPasskeySignInSlowedStarts`.
- [x] 1.6 Give no break-glass credential ID to a caller who has not signed in. Test: `TestNoPublicRouteNamesABreakGlassCredential`.
- [x] 1.7 Put the kind of the sign-in in the limiter key. Test: `TestSignInRouteKeysNeverClash`.
- [x] 1.8 Give each known break-glass passkey its own queue. Removal test: `TestKnownBreakGlassPassesAFloodOnASlowDatabase` in `pkg/dustpan`. Other tests: `TestKnownPasskeyHasOnePlace`, `TestRunGlassHints` and `TestNewBreakGlassPasskeyIsKnownAtOnce` in `internal/mfasvc`.
- [x] 1.9 Bound the waiting ends and their body. Removal tests: `TestWaitingEndsAreBounded` in `internal/mfasvc` and `TestPasskeySignInBodyLimit` in `internal/api/server`.
- [x] 1.10 Give the start of a passkey as a second factor a budget of its own, which only a valid pending sign-in can spend. Removal tests: `TestPasskeyStartSpendsAfterTheCheck` in `internal/mfasvc` and `TestSecondFactorStartsOverTheBudget` in `internal/api/server`.
- [x] 1.11 Answer 503 when the session keys of a pending cookie cannot be read. Removal tests: `TestPendingCookieOutage` in `internal/mfasvc` and `TestSecondFactorOutageIsNoFlood` in `internal/api/server`.
- [x] 1.12 Count the failures of the break-glass accounts outside of the requests. Removal tests: `TestFloodOfFailuresHasOneWriter` and `TestStopDuringACount` in `internal/mfasvc`, and `TestServerCountsTheFailuresOfABreakGlassAccount` in `pkg/dustpan`.
- [x] 1.13 Share the read of the IP allowlist settings between requests that arrive together. Removal tests: `TestSharedAllowRead`, `TestSharedAllowReadPanic` and `TestAllowlistGateDeniesUndeclaredSettings` in `pkg/dustpan`.

## 2. Settings and log

- [x] 2.1 Show the client address and the limits in `GET /api/dustpan/v1/settings`, and write the warning. Tests: `TestSettingsShowTheSignInProtection`, `TestUntrustedForwarderIsShown`, `TestForwardWatch`, `TestUntrustedForwarder`.

## 3. Definition of done

- [x] 3.1 Drive the floods and the replay on a new server process end to end on both stores: `TestPasskeySignInFlood` and `TestPasskeySignIn` in `e2e/`.
- [x] 3.2 Document the limits in `docs/reference/passkeys-api.md`, `docs/reference/settings-api.md`, `docs/guides/passkeys.md`, `docs/guides/several-instances.md` and `docs/explanation/security-model.md`. Check: `make docs-lint`.
- [x] 3.3 Record ADR 466 with the numbers of `BenchmarkVerifyAssertion` and `BenchmarkSignature`. Check: `make adr-index`.
- [x] 3.4 Usability check: an operator finds the untrusted proxy from `docs/guides/passkeys.md` alone. Check: a walk of the page, in the pull request body.
- [x] 3.5 Run the full check. Check: `make check` with zero findings. Confirmed by: CI.
