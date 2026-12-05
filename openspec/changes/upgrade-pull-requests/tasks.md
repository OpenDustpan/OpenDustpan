## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add failing test in NEW file internal/upgradesvc/scan_test.go for daily scan that creates one record for a stale pin. Check: TestUpgradeScanCreatesOneRecord fails on main.
- [ ] 1.2 Add failing test in NEW file internal/upgradesvc/scan_test.go for concurrent scans and restart with one open request. Check: TestUpgradeDuplicateOpenKeepsOneRequest fails on main.
- [ ] 1.3 Add failing test in NEW file internal/upgradesvc/scan_test.go for range, prerelease, downgrade, and second newer version. Check: TestUpgradeVersionRulesSkipRangesAndPrereleases fails on main.
- [ ] 1.4 Add failing test in NEW file internal/upgradesvc/writer_test.go for crash after forge create with branch lookup reuse. Check: TestUpgradeBranchLookupReusesRequest fails on main.
- [ ] 1.5 Add failing test in NEW file internal/upgradesvc/plan_test.go for plan start, plan failure, and close before plan end. Check: TestUpgradePlanLinksToRequest fails on main.
- [ ] 1.6 Add failing test in NEW file internal/upgradesvc/plan_test.go for plan status posted to the forge request. Check: TestUpgradeStatusPostedToForge fails on main.
- [ ] 1.7 Add failing test in NEW file internal/upgradesvc/writer_test.go for no link, revoked credential, rate limit, collision, moved base, and absent pin. Check: TestUpgradeForgeRefusalsStored fails on main.
- [ ] 1.8 Add failing test in NEW file internal/upgradesvc/poll_test.go for poll that marks merged, closed with suppression, and superseded. Check: TestUpgradeClosePollMarksClosed fails on main.
- [ ] 1.9 Add the failing tests `TestUpgradeScanWithoutRunnerPoolOpensNothing` in internal/upgradesvc/scan_test.go for the requirements of a missing runner pool: this change has no request, so no 409 answer. The test checks the audit entry with the code `runner.pool-required` and that no job is made. Check: `go test ./internal/upgradesvc/ -run 'TestUpgradeScanWithoutRunnerPoolOpensNothing'` fails on main.

## 2. Build

- [ ] 2.1 Build daily scanner with jitter, unique key, and suppression in NEW file internal/upgradesvc/scan.go. Check: Scanner compares unit settings pins with `GET /api/dustpan/v1/namespaces/{}/registry/providers/{}/versions` and modules versions routes.
- [ ] 2.2 Build writer with idempotency and audit record in NEW file internal/upgradesvc/writer.go. Check: Forge open through Forge port with branch lookup, audit entry with namespace service principal, credential reference, and reason.
- [ ] 2.3 Wire plan start and forge status post in NEW file internal/upgradesvc/plan.go. Check: Plan start through milestone 5 plan path with `GET /api/dustpan/v1/namespaces/{namespace}/upgrade-requests/{id}` showing linked result.
- [ ] 2.4 Write docs page in same pull request in NEW file docs/guides/upgrade-pull-requests.md. Check: Docs page upgrade-pull-requests runs as written. Confirmed by: CI (an e2e step in the NEW file e2e/upgrade_pull_requests_docs_test.go runs each command of the docs page against the e2e test server). `make docs-lint` passes on each edited guide.

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request
- [ ] 3.2 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 4. Definition of done

- [ ] 4.1 Wire the scanner into the server start. Add the two new upgrade-requests routes, both with action unit:read. The e2e step uses the existing route `PUT /api/dustpan/v1/namespaces/{}/registry/providers/{}/versions/{}` to publish a newer release, with a personal access token that holds unit:manage and unit:read, then reads the request with `GET /api/dustpan/v1/namespaces/{namespace}/upgrade-requests/{id}` against the fake forge. Finish the docs page and the usability check. Check: Route test shows the unit:read action on both routes; e2e step with a personal access token passes against the fake forge; docs complete; `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).
