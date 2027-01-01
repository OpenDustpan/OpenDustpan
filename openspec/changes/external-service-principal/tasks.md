SECURITY: this change is security code (ADR 250). Each guard has a mutation test, and each refusal has a denial entry. An independent security review reads each pull request.

## 1. Types

- [x] 1.1 Add the terms "External principal" and "Service classification rule" to `GLOSSARY.md`. Check: `make docs-lint`.
- [x] 1.2 SECURITY. Add the glob, the rule, the classification and the decisions to `internal/serviceclass`. Check: `go test -race ./internal/serviceclass/`. Removal: `TestRuleHostile` and the mutant list in the pull request. Denial: none, because the package has no store.

## 2. Store

- [x] 2.0 Check that the guard of the last site administrator on main leaves out temporary administrators and accounts that cannot sign in. Check: the suite `RunLastingAdministrator` exists on main and passes.
- [x] 2.1 SECURITY. Add the port `serviceclass.Store` and the suite `serviceclasstest`, with the lock, the pages and the corrupt rule. Check: `RunRules` and `RunClassification` fail with no adapter.
- [x] 2.2 SECURITY. Add the two tables to the baseline of each dialect, and both adapters. Check: `go test ./internal/store/... -run Classif -timeout 60m`. Removal: the kind, the break-glass account, the temporary administrator, the last site administrator, the reach, the lock, the end of the sessions, the end of the personal tokens and the agent IDs, each alone. The race test starts with no rule. Denial: each refusal in the suite.
- [x] 2.2a SECURITY. Check the kind in the insert of an access token, and refuse a service token for an external service principal. Check: `serviceclasstest.RunTokens`. Removal and denial: the same suite.
- [x] 2.2b SECURITY. Refuse a classified saver at the start of a trigger that uses the rights of the saver, and a classified author in the transaction of each save, also of a save with no run-as principal. Check: `TestClassifiedSaverStartsNoRun` in `internal/triggersvc` and `TestClassifiedAuthorSavesNoTrigger` in `pkg/trigger`. Removal and denial: the same tests.
- [x] 2.2c SECURITY. Refuse the claim of a dispatched phase when the starter of the job has a classification, in `pkg/job/claimer.go` beside the gates. The token route does not change. Check: the case `ClassifiedStarterGetsNoClaim` in `pkg/job/jobtest`, with a job that waited for an approval, a running phase whose second step still gets its token, and a classification that the server cannot read. Removal and denial: the same case.
- [x] 2.2d Add the classification to the writes of `RunLastingAdministratorWrites`. Check: the suite passes on both SQL adapters.
- [x] 2.2e SECURITY. Refuse each token of an external service principal, and a token whose owner does not fit its kind, when a request uses it and in the check of an active token. The removal of a classification revokes each live token. A restore refuses a backup with such a live token. Check: `TestTokenOfMisfitOwnerAtUse`, `TestTokenOfExternalServicePrincipalDoesNotAuthenticate`, `serviceclasstest.RunTokens` and `TestCheckStagedClassifications`. Removal and denial: the same tests.
- [x] 2.3 SECURITY. Add the tables to the backup, the restore and the removal of dev data. Check: `TestCheckStagedClassifications`. Removal: the check of the kind, and the rule for a caller with no `server:restore-access`.

## 3. Sign-in

- [x] 3.1 SECURITY. Leave the typed name out of the username of an LDAP assertion. Check: `TestAssertionLeavesOutTheTypedName`. Removal: the same test.
- [x] 3.2 SECURITY. Classify in the transaction of the sign-in, and store the username. Check: `TestSignInClassifies` with a new account, a record that never signed in, each rename, an unknown username, a corrupt rule and a corrupt row, and a record that never signed in beside a corrupt rule. Removal: the same test. Denial: the same test.
- [x] 3.3 SECURITY. Refuse a session, a factor and the break-glass mark for a service principal. Check: `TestServicePrincipalNoSession`. Removal and denial: the same test.

## 4. Routes

- [ ] 4.1 SECURITY. Add the service and the rule routes with `If-Match`, and the three error codes. Check: `TestServiceClassificationRoutesHostile`. Removal: the action, the body and the revision. Denial: the same test.
- [ ] 4.2 SECURITY. Add the delete of the classification and the field `ownerId`. Check: `TestDeleteClassificationNeedsTheReach`, `TestDeleteClassificationNeedsAReason` and `TestOwnerIsAnEnabledPerson`. Removal and denial: the same tests.
- [ ] 4.3 Add the username, the rule and the owner to the access review. Check: `TestAccessReviewListsClassification`.
- [ ] 4.4 Regenerate the API description and the clients. Check: the golden tests.

## 5. Definition of done

- [ ] 5.1 Add the e2e test `e2e/external_service_principal_test.go`: preview, `refuse`, `skip`, the first sign-in of a matching account, a rename, a person again, and the way back with `opendustpan host create-temp-admin`. Check: `make e2e`.
- [ ] 5.2 Add `docs/guides/external-service-principals.md`. Check: `make docs-lint`, and a test runs its commands.
- [ ] 5.3 Usability check: complete the path from the docs page alone. Check: the transcript is in the pull request.
- [ ] 5.4 Full check. Check: `make check` has zero findings.
