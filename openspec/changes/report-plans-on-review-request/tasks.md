## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Write failing report tests for one summary check, three unit checks and one edited comment in pkg/reviewrequest/report_test.go (NEW). Check: reviewrequesttest report cases fail on main.
- [ ] 1.2 Write failing Forge conformance cases for the check method in pkg/forge/github/review_test.go (the Forge interface is at pkg/forge/forge.go:214). Check: forgetest check cases fail on main.
- [ ] 1.3 Write failing renderer and summary tests in internal/planreport/planreport_test.go (NEW), and the cases of the comment on the Git host with the report service of 2.1: pending, failed, failed while another plan runs, missing plan, passed with an approval that is due, a preview approval that is missing with the text that says who can approve, a new head after an approval, a match that failed, a refused push, a later push that touches no unit, no change, zero units, stale head, Git host error, deleted comment, duplicate marker, foreign marker, long list. Check: renderer table test fails on main.
- [ ] 1.4 Write failing timing tests in pkg/unitsettings/timing_test.go (NEW) across three levels, with an unset level, a later forbid, a bad value, a caller without the permission at each level, and audit entries. Check: unitsettings timing matrix test fails on main.

- [ ] 1.5 SECURITY. Write a failing hostile test for the webhook intake layer in pkg/reviewrequest/report_test.go (NEW), test name TestWebhookIntakeRefusesBadSignatureAndReplay. It sends a payload with a bad signature and a replayed payload straight to the intake. Check: the test fails on main and passes when the intake reports nothing for both payloads.

## 2. Definition of done

- [x] 2.0 Implement the pure renderer, the rule of the summary check and the unit checks in `internal/planreport`. They have no caller in the server yet. Check: `go test ./internal/planreport` passes.
- [x] 2.0a Implement the apply timing for the namespace and the unit: the resolution, the refusal of a forbidden override, the audit entries, the stores, the backup and the API. The server refuses pre-merge until the change `pre-merge-apply-option` can use it. Check: `go test ./pkg/unitsettings/... ./internal/unitsettingssvc ./internal/api/settings` passes.
- [x] 2.0b Implement the apply timing for the collection: the table in both stores, the resolution, the override check in the transaction of the write, the delete with the collection, the backup, the action, the API, the docs and the e2e step. Check: the same packages, `go test ./internal/store/...` and `make e2e E2E_FOCUS=TestUnitSettingsAPI` pass.
- [ ] 2.1 Implement the report service, GitHub adapter and timing setting. Check: go test ./pkg/reviewrequest/... ./pkg/forge/... ./pkg/unitsettings/... passes.
- [ ] 2.2 Wire the settings routes and the route that matches a review request again, with their authorization actions, and the webhook intake. Check: The route test passes with an action on each route.
- [ ] 2.3 Add the e2e step in e2e/report_plans_on_review_request_test.go (NEW) with the fake GitHub API: three units, one push, one second push, then PUT to /api/dustpan/v1/namespaces/{namespace}/settings with an access token of a principal that holds the settings manage grant. BLOCKED by the push-to-plan item (start-plan-on-push-review) for the plan results. Check: make e2e shows one summary check, three unit checks and one edited comment.
- [ ] 2.4 Write the docs page docs/guides/review-request-plan-report.md (NEW) and run the usability check from the page alone. The page says that a green check does not mean that a person approved the apply, who can give a preview approval, and what the check shows when no stack or workspace is affected. Check: make docs-lint passes.
- [ ] 2.5 Run the full check. Check: make check reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
