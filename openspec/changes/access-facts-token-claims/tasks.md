## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Write a failing test in NEW file pkg/gate/facts_claims_test.go that an access limit on `context.refProtected` refuses a state write with a job token from an unprotected ref and allows one from a protected ref, and refuses a subject with no job. Check: NEW test `TestStateWriteLimitReadsTokenClaims` fails on main
- [ ] 1.2 SECURITY. Add a hostile table in NEW file pkg/gate/facts_claims_test.go for the service layer: a claim with the credential `session` gives the zero facts, an empty ref gives `refProtected` false, and a limit on `context.ref` and on `context.eventSource` reads the claim. The names `Ref`, `RefProtected` and `EventSource` of the claim and the facts are NEW. Check: NEW test `TestAccessFactsClaims_HostileInput` fails on main
- [ ] 1.3 SECURITY. Add a failing schema test in NEW file pkg/gate/cedargo/schema_minor_test.go: the access schema 1.1 is known, access 1.0 and 1.2 are refused, and a decision point schema at 1.1 is refused. Check: NEW test `TestSchemaMinorPerSubject` fails on main
- [ ] 1.4 SECURITY. Add a failing hostile test in NEW file pkg/gate/cedargo/schema_minor_test.go that an access request with a wrong type in `refProtected` and one with a missing field are refused. Check: NEW test `TestAccessContext_HostileInput` fails on main
- [ ] 1.5 Add a failing test of the claim of a job token in NEW file pkg/dustpan/jobclaim_claims_internal_test.go: a job with a protected ref, an unprotected ref and an empty ref gives the three values, and a missing job is denied. Check: NEW test `TestJobClaimCarriesTokenClaims` fails on main
- [ ] 1.6 Update the literals of the access schema in pkg/gate/wire_test.go, pkg/gate/gatetest/run_engine.go and pkg/gate/cedargo/cedargo_test.go to version 1.1 with the three new fields. Check: `go vet ./pkg/gate/...` passes. The existing tests of those files fail on main until `accessSchema` in `pkg/gate/access.go:27` returns minor 1, because it returns minor 0 there

## 2. Access facts

- [ ] 2.1 Add `Ref`, `RefProtected` and `EventSource` to the access facts in pkg/gate/facts.go, and the same three fields to the job claim in pkg/gate/service.go. The task adds the NEW top-level test `TestAccessFactsFields` in a `_test.go` file of `pkg/gate`, so that the Check runs it. Check: `go test ./pkg/gate/... -run TestAccessFactsFields -count=1` passes
- [ ] 2.2 SECURITY. Set the access schema to 1.1 and fill the three facts from the claim, for a job token only, in pkg/gate/access.go. The task adds the NEW top-level test `TestStateWriteLimitReadsTokenClaims` in a `_test.go` file of `pkg/gate`, so that the Check runs it. Check: `go test ./pkg/gate/... -run TestStateWriteLimitReadsTokenClaims -count=1` passes
- [ ] 2.3 SECURITY. Replace the one known minor with the known minor of each subject, and add the three fields to the Cedar context of the access schema, in pkg/gate/cedargo/schema.go. The task adds the NEW top-level test `TestSchemaMinorPerSubject` in a `_test.go` file of `pkg/gate/cedargo`, so that the Check runs it. Check: `go test ./pkg/gate/cedargo/... -run TestSchemaMinorPerSubject -count=1` passes
- [ ] 2.4 Copy the ref, the protected flag and the source of the job into its claim in pkg/dustpan/jobclaim.go. The task adds the NEW top-level test `TestJobClaimCarriesTokenClaims` in a `_test.go` file of `pkg/dustpan`, so that the Check runs it. Check: `go test ./pkg/dustpan/... -run TestJobClaimCarriesTokenClaims -count=1` passes

## 3. Definition of done

- [ ] 3.1 Add an e2e step that runs one runner job from a protected ref and one from another ref against a stored access limit on `context.refProtected`. The step writes state through `POST /api/v2/state-versions` with a job token, in NEW file e2e/access_limit_token_claims_test.go. It checks that only the first job writes state and that the refusal names the limit. Check: E2E step shows state version for the protected ref, 403 with the code gate.limited for the other, and no state change from the refused job.
- [ ] 3.2 Update the docs page for access limits in docs/guides/state-write-gates.md: list `context.ref`, `context.refProtected` and `context.eventSource`, say that a subject with no job has the zero value, and give one example limit that tests the credential first. Check: Docs page ships in the same pull request. `make docs-lint` passes on each edited guide.
- [ ] 3.3 Run usability check of the namespace administrator path: a person reads the docs page, stores the example limit, runs a job from each kind of ref and reads the decision record of the refusal. Check: the person reaches the end of the page with the commands of the page alone, and each refusal shows its exact error text.
- [ ] 3.4 Run full check suite Check: `make check` passes with zero findings. Confirmed by: CI (the agent runs the fast checks only)
