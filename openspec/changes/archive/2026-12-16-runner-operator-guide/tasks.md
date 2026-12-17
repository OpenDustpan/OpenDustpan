## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing test first

- [x] 1.1 Add a docs test in the NEW file `e2e/runner_guide_test.go` with the existing signed join helper in `e2e/launcher.go`. Register the page in `docs/commands-pending-pages.txt` for the separate shell corpus. The end-to-end test runs each command of the runner operator page as written. Check: TestDocsRunnerGuideCommands fails on main before the page exists and passes after, covering scenarios expired-token-renew, wrong-scope-no-claims, drain-lets-claim-finish, secret-not-in-shell-history, token-used-help, not-found-help, retired-help.

## 2. Guide content

- [x] 2.1 Write the NEW file `docs/guides/runner-operator-guide.md` as the runner operator docs page with pool create, join token, runner start, namespace scope, claims and logs, drain and retire. Check: TestDocsRunnerGuideCommands passes and the page uses only the routes GET and POST /api/dustpan/v1/namespaces/{namespace}/runner-pools, GET /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/runners, GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}, GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}/logs/{phase}, POST /runner/v1/join, POST /api/dustpan/v1/namespaces/{namespace}/runners/{runner}/drain, POST /api/dustpan/v1/namespaces/{namespace}/runners/{runner}/retire, POST /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/join-tokens, and POST /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/join-tokens/{id}/revoke.
- [x] 2.2 Document common errors including expired token and wrong scope in the NEW file `docs/guides/runner-operator-guide.md`. Check: TestDocsRunnerGuideCommands passes and each error section names one code from token-used, runner.not-found, retired or token-expired and one API call in backticks. A pool mismatch has no protocol error. Show the namespace lookup for it.

## 3. Side effects (computed from main)

- [x] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change for a changed request flow. This guide adds no request flow.
- [x] 3.2 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: regeneration leaves the API description unchanged because this guide adds no request flow. Confirmed by: the driver's gates.

## 4. Definition of done

- [x] 4.1 Agent pre-run (human run-through in person-steps (runner-operator-guide 4.1)): Run a usability check of the full path from the docs page. Check: A runner operator completes the full path from the docs page alone with an access token for pool work and a signed join for POST /runner/v1/join through the existing gates. Record the transcript in the pull request body.
- [x] 4.2 Wire the page into docs navigation in `README.md` with no route or schema change. Check: `make check` passes with zero findings. Confirmed by: CI (the agent runs the fast checks only).
