## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" in `proposal.md` at its file and line on the current main. Confirm that ADR 407 and the changes `blueprints` and `write-back` are on main. Record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.
- [ ] 0.2 Struct-field preflight for `job.Spec` and `job.StartRequest` (38 and 16 files with literals). F4 lands `ReviewRequest ReviewRequest` (zero value only) in both, with the fillfield fixer run untagged and with `-tags e2e`. This change then drops those files from its touches. Check: the preflight pull request is on main, and `go build ./... && go vet -tags e2e ./...` passes.

## 1. Failing tests first

Each test fails on main. The pull request lists each scenario of `specs/upgrade-offers/spec.md` with its test.

- [ ] 1.1 U1, the type: add failing tests in `pkg/job/review_request_test.go` (NEW). Cover a valid value, a branch outside `dustpan/upgrade/`, a title with CR or LF, a title above 256 bytes and a body above 64 KiB. Check: `go test -run 'TestNewReviewRequest' ./pkg/job/` fails on main.
- [ ] 1.2 U1, the service guard: add failing tests in `pkg/job/service_start_review_test.go` (NEW). A start with a non-zero review request and the source `api`, `agent`, `forge`, `schedule` or `trigger` returns `ErrInvalid`. A start with delivery `direct-push` and a review request returns `ErrInvalid`. The removal test is `TestStartRefusesReviewRequestFromOtherSource`. The denial entry test is `TestStartReviewRequestDenialAudited`. Check: both tests fail on main.
- [ ] 1.3 U1, the boundary: add a failing case to `internal/api/jobs/start_test.go` for a body with `reviewRequest`. Check: `go test -run TestStartRefusesReviewRequestField ./internal/api/jobs/` fails on main.
- [ ] 1.4 U1, the conformance suite: add failing cases to `pkg/job/jobtest/writeback.go`. A write-back job with a review request opens the review request on its branch with its title and body. A job with the zero value keeps the branch `dustpan/<job ID>`. Check: `go test -run TestMemConformance ./pkg/job/jobtest/` fails on main.
- [ ] 1.5 U3, the filter: add failing tests in `internal/selfservice/version_filter_test.go` (NEW) for `ParseVersionFilter` (`4`, `lt:4`, `lt:0`, `lt:x`, `gt:4`, empty). Add failing cases to the store conformance suite of change `blueprints` for `ListFilter.BlueprintVersion`. Check: `go test -run 'TestParseVersionFilter' ./internal/selfservice/` fails on main.
- [ ] 1.6 U2, offers: add failing tests in `internal/selfservicesvc/offers_test.go` (NEW), one table for the skip and replace rules: `in-flight`, `declined`, `offerAgain`, replace of an older rollout offer, no cancel of a consumer revision, `ErrDelivered` on the cancel, `check-failed`, `no-upgrade-path`. Check: `go test -run 'TestOffer' ./internal/selfservicesvc/` fails on main.
- [ ] 1.7 U2, limits and authorization: add failing tests in `internal/selfservicesvc/offers_limits_test.go` (NEW). The 101st request and the 501st open offer give `ErrLimit` and store nothing (`TestRolloutLimitWritesNothing`). A rollout without `blueprint:roll-out` is refused (`TestRolloutRefusesWithoutAction`, removal test) and writes a denial entry (`TestRolloutDenialAudited`). Check: each test fails on main.
- [ ] 1.8 U2, contain: add failing tests in `internal/selfservicesvc/offer_text_test.go` (NEW) for the title and the body. Hostile blueprint names, reasons and answers with CR, LF, backticks, Markdown links and HTML give escaped text (`TestOfferTextEscapes`). Check: the test fails on main.

## 2. Build

- [ ] 2.1 U1: add `job.ReviewRequest` and `job.NewReviewRequest` in `pkg/job/review_request.go` (NEW). Add the guard to the start in `pkg/job/service_start.go`. Give the guard a defense-in-depth comment that names the strict decoder of the REST start. Check: tasks 1.1, 1.2 and 1.3 pass.
- [ ] 2.2 U1: the write-back executor of change `write-back` uses a non-zero review request for its branch, title and body. Check: task 1.4 passes for each adapter that runs the suite.
- [ ] 2.3 U3: add `VersionFilter` and `ParseVersionFilter` in `internal/selfservice/version_filter.go` (NEW) and the field `BlueprintVersion` in `internal/selfservice/request.go`. Implement it in the request store of change `blueprints` for SQLite and PostgreSQL. Add the query parameter, `home` and `lastRevisionState` to the list route. Check: task 1.5 passes, and `sqlc diff` is clean.
- [ ] 2.4 U2: add `OriginRollout` in `internal/selfservice/selfservice.go`. Add the offer step in `internal/selfservicesvc/offers.go` (NEW): the limits first, then the skip and replace rules, then one revision and one job for each request in the home `git`, with `job.SourceSelfService` and `job.DeliveryReviewRequest`. Check: tasks 1.6 and 1.7 pass.
- [ ] 2.5 U2: add the text builder in `internal/selfservicesvc/offer_text.go` (NEW). Check: task 1.8 passes.
- [ ] 2.6 Add the error code `self-service.rollout-limit` in `internal/errcode/catalog_selfservice.go`. Check: `go test ./internal/errcode/` passes.

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budget of the list with the new filter in `internal/servertest/roundtrips_test.go`. Check: the file changes in the same pull request.
- [ ] 3.2 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`), then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the generated files change in the same pull request. Confirmed by: CI.
- [ ] 3.3 Add the glossary entry "Upgrade offer" in `GLOSSARY.md`, with the words of RFC 56 "Proposed glossary lines". Check: `make docs-lint` passes.

## 4. Definition of done

- [ ] 4.1 Wiring: the offer step runs from the rollout call (open question 1). The list filter is on the route of change `blueprints`, with `self-service:read` on the namespace. Check: a route test shows each action.
- [ ] 4.2 E2e: add steps 1 to 5 of RFC 56 in `e2e/upgrade_offer_test.go` (NEW). It uses the bare git repository of (read only) `e2e/githost.go` and the real CLIs. Check: `make e2e` passes the new steps.
- [ ] 4.3 Docs page `docs/guides/upgrade-offers-in-git.md` (NEW) in the same pull request: the list with `lt:N`, the rollout, each skip reason with its one call, `offerAgain`, the merge and the close. Check: the docs test runs each command of the page against the e2e test server, and `make docs-lint` passes.
- [ ] 4.4 Usability check: a Namespace administrator and a Developer complete the user path from the docs page alone. Record where the path still costs time. Check: the pull request body holds the record.
- [ ] 4.5 `make check` with zero findings. Confirmed by: CI.
