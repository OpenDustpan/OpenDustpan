## 1. The job token (one pull request)

- [x] 1.1 SECURITY. A canceling job gets no new step, no new job token and no new proxy session. Removal tests: `TestIssueNeedsARunningJob`, `TestCanceledJobStartsNoStep`, `TestCanceledJobGetsNoCredentials`, `TestCanceledJobGetsNoProxy`.
- [x] 1.2 SECURITY. Add `identity.CancelingJobRule` and the mark of the last write. Removal and denial entry tests: `TestCancelingJobRuleAuthorize`, `TestCanceledJobDoesNothingElse`.
- [x] 1.3 SECURITY. A job writes state only under the lock that it took itself, and asks again after the body. Removal tests: `TestAJobUsesOnlyItsOwnLock`, `TestAJobThatEndsDuringTheBodyWritesNoState`, `TestAJobThatEndsDuringTheBodyMergesNoState`, `TestTheUploadURLOfACanceledJobEndsWithItsGrace`.
- [x] 1.4 The e2e step. Check: `TestCanceledApplyKeepsItsState` passes on SQLite and PostgreSQL.
- [x] 1.5 Write `docs/guides/job-cancel.md` and the rule in `docs/reference/code-rules.md`. Check: `make docs-lint` passes.

## 2. The lease of a Pulumi update (one pull request)

- [ ] 2.1 SECURITY. The update service asks about the job at each request with a lease and again before the commit. Removal tests: `TestALeaseEndsWithItsJob`, `TestASaveThatOutlivesItsJobIsRefused`, `TestTheLeaseOfAPulumiUpdateEndsWithItsJob`. Denial entry test: `TestEachLeaseRouteAuditsTheRefusalOfAnEndedJob`.

## 3. The encryption for the last write (one pull request)

- [ ] 3.1 SECURITY. The rule and the update service let a canceled apply encrypt for its own stack while a step runs. Removal tests: `TestCancelingJobRuleEncryptsForARunningApplyStep`, `TestUpdatesCheckEncrypt`, `TestCanceledApplyEncryptsForItsStack`. Denial entry test: `TestEncryptAsksAboutTheJob`.
