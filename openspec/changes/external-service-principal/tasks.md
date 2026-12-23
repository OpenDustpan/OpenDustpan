SECURITY: this change is security code (ADR 250): identity, classification and token exchange. Each layer has its own hostile test, and each guard has a mutation test. Review: a cheap-model review of the change, a Claude review for security, and the Opus review of the stack.

## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 SECURITY. Rule constructor hostile table. Check: NEW test `TestRuleHostile` in `internal/serviceclass` fails on main.
- [ ] 1.2 SECURITY. The four values of `existingPrincipals`, a stale digest, the digest of another set, an unknown value, and the rename directions. Check: NEW test `TestReclassifyModes` in the NEW package `internal/principalsvc` fails on main.
- [ ] 1.0 BLOCKED(owner): SECURITY. Blocked by the owner decision on the event-source vocabulary: ADR 369 decision 3 (owner) names the automated sources (a schedule, an API trigger, a pipeline that another pipeline started, a token with no user) and the person sources (a push, a start in the web interface, a merge request), but no ADR maps them to the claim values of each issuer kind (for example `event_name` of GitHub Actions, `pipeline_source` of GitLab), and main has no path where a trust rule makes a person the actor (`Exchanger.checkGrant`, internal/trustrulesvc/exchange.go:436, refuses each kind that is not a service kind). The vocabulary, its entry in the catalog of code rules, and the person-actor path wait for that decision. Check: the decision is recorded as an ADR or an ADR amendment.
- [ ] 1.3 SECURITY. Automated sources never act as a person. Check: NEW test `TestExchangeAutomatedNeverPerson` in `internal/trustrulesvc` fails on main.
- [ ] 1.4 SECURITY. An inactive account gets no token. Check: NEW test `TestExchangeInactiveAccount` in `internal/trustrulesvc` fails on main.
- [ ] 1.5 SECURITY. A service principal gets no console session, MFA or break-glass. The test is in the NEW file pkg/dustpan/service_principal_session_internal_test.go. Check: NEW test `TestServicePrincipalNoSession` fails on main.
- [ ] 1.6 Conformance cases for the store of the rules and the external key, on both dialects. Check: the NEW functions `serviceclasstest.RunExternalKey` and `serviceclasstest.RunClassification` do not compile on main, because main has no `serviceclass.Store`.

## 2. Build

- [x] 2.1a Add the terms "External principal" and "Service classification rule" to `GLOSSARY.md`. Check: `make docs-lint` passes.
- [x] 2.0 Not necessary: the external values are in the NEW type `serviceclass.Principal` and not in `principal.Principal`, so no existing literal changes. Check: `git diff` of the change shows no existing literal of `principal.Principal`.
- [x] 2.1b SECURITY. In the NEW files `account.go`, `rule.go` and `reclassify.go` of `internal/serviceclass` add the rule, the classification, the external key and the decision of `existingPrincipals`, with no store. Check: `go test -race ./internal/serviceclass/` passes.
- [ ] 2.1 SECURITY. In the NEW files `store.go` of `internal/serviceclass` add the port. The transaction takes its time from `serviceclass.WriteTime`. The mark of a break-glass account refuses a principal with an external account. Add the baseline tables of each dialect (ADR 322), both adapters, and the backup and restore of the rows. Check: `go test -race ./pkg/principal/...` passes; the mutation list of each guard is in the pull request.
- [ ] 2.2 SECURITY. In the NEW file `internal/principalsvc/service.go` add the classification service with the four values, the digest and the rename rules. Check: `TestReclassifyModes` passes.
- [ ] 2.3 SECURITY. In `internal/trustrulesvc/exchange.go` give the exchange the kind of actor, as the NEW field `ExchangeResult.ActorKind` (`ExchangeResult` at :153 has none), and the active check through the NEW read port `trustrule.AccountReader` (read the account of the source by its external ID; an inactive account, a failed read or an unreadable answer maps to 401 `auth.unauthenticated` and no token, design decision 7). Check: `TestExchangeAutomatedNeverPerson` and `TestExchangeInactiveAccount` pass.
- [ ] 2.4 SECURITY. In the NEW file `internal/signinsvc/serviceprincipal.go` refuse a console session, MFA and break-glass for a service principal. Check: `TestServicePrincipalNoSession` passes.
- [ ] 2.5 In the NEW files `internal/principalsvc/routes.go` (declaration) and `internal/principalsvc/http.go` (adapter) add the routes with their actions (`server:manage-principals`, `namespace:manage-principals`), `If-Match` on update and delete, and the error codes. In `internal/errcode` add the NEW catalog codes `principal.reclassify-refused`, `principal.reclassify-stale`, `principal.reclassify-limit` and `principal.classification-invalid`, and add the NEW route `DELETE /api/server/principals/{id}/classification` in the route table and the adapter of `internal/api/server/principals.go` (main serves `/api/server/principals/{id}` there), and add its label to `joinLabels` in `internal/api/server/operations.go` (the one join point of the labels). Check: the route test shows the actions; `go test ./internal/errcode/...` passes.
- [ ] 2.6 In the NEW file `internal/principalsvc/accessreview.go` add the classification, the rule and the owner to the access review export. Check: NEW test `TestAccessReviewListsClassification` passes.

## 3. Side effects

- [ ] 3.1 Regenerate the API description and the clients (`make generate`, `make clients-generate`). Check: the generated files change in the same pull request. Confirmed by: the driver's gates.

## 4. Definition of done

- [ ] 4.1 BLOCKED by the NEW routes of tasks 2.5 and the NEW exchange check of 2.3, which main lacks. E2e in the NEW file `e2e/external_service_principal_test.go`, over `POST /api/dustpan/v1/service-classification-rules/preview` with an administrator token, and the token exchange with a CI job token: a token exchange of a classified account, a preview, a create with each value of `existingPrincipals`, and a refused console sign-in. Check: `make e2e` passes.
- [ ] 4.2 Add the new file `docs/guides/external-service-principals.md`. Check: `make docs-lint` passes, and a test runs each command of the page.
- [ ] 4.3 Agent pre-run (human run-through in person-steps (external-service-principal 4.3)): Usability check: the site administrator completes the path from the docs page alone, and each error names its one command. Check: the check is recorded in the pull request. Record the transcript in the pull request body.
- [ ] 4.4 Full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
