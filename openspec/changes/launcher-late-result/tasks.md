## 1. Launcher

- [x] 1.1 SECURITY. The late result: when, what and how. `TestLateResult`, `TestNoLateResultWithoutAChange`, `TestLateFinishOfAnEarlierLauncher`, `TestLateFinishOfABadState` and `TestLateFinishAfterASandboxFailure` pass. `TestNoLateResultAfterATakenFinish`, `TestLateResultOfALostBegin`, `TestLateResultWaitsForTheRenewal` and `TestLateResultWhenTheFirstRenewalIsRefused` pass. With each guard removed, one of these tests fails.
- [x] 1.2 The tries and their limits. `TestLateResultTries`, `TestLateResultEnds` and `TestLateResultAtAStop` pass. `TestLateResultWithABadClock` and `TestLateWait` pass. With a limit removed, one of them fails.
- [x] 1.3 The normal finish goes on while the claim is live. `TestTheFinishGoesOnWhileTheClaimIsLive` and `TestTheClaimEndsBetweenTwoFinishes` pass.

## 2. Docs

- [x] 2.1 `docs/reference/launcher.md` and `docs/reference/runner-api.md`. `make docs-lint` passes.

## 3. End to end

- [ ] 3.1 A test with the real launcher binary and a real server: the network ends during a step that changes resources, the launcher kills the step, and the server gets the result after the network is back. It needs the late window of `operation-lifecycle` on main.
