## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main lacks" and run its proof command. Check: the pull request body lists the differences between this text and the code.

## 1. Failing tests

Each security test below sends hostile input to one layer, as if the other layers failed (ADR 250). Each guard it covers has a mutant: remove the guard and the named test fails. The pull request body lists each mutant and the test that kills it. The pull request of this change holds security code and gets the Opus security review (rev2) on the exact head before it is queued. A new push needs a new verdict.

- [ ] 1.1 SECURITY. Write the HTTP table for the view in NEW file internal/api/server/ip_allowlist_view_test.go. Rows: invalid CIDR, 65 entries, empty list for the namespace scope, a value over 4096 bytes, a widen without a fresh step when the step is on, a narrow without a step, a token caller, a caller with `namespace:read-settings` but without `namespace:manage-ip-allowlist`. Check: the table fails on main, because the view does not exist, and each guard has a mutant: the action check removed, and the session-only check removed.

## 2. Implementation

- [ ] 2.1 Add the NEW view `GET` and `PATCH` `/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist` in NEW file internal/api/server/ip_allowlist_view.go, and its label in `joinLabels` of internal/api/server/operations.go:188, with a session credential. It groups the keys with the prefix `ipAllowlist.`, adds no rule, and uses the settings actions plus `namespace:manage-ip-allowlist` for a read and a change (owner decision 10). The extension of `settingExtraActions` to the namespace scope for this key, for a change and for a read, is done in `ip-allowlists-namespace-key`. Add the operation names of the two routes in `internal/api/server/operations.go`, and add the routes to the route table in `internal/api/server/routes.go`. Add the two routes to the allow entries of the e2e route coverage in `e2e/settings.go`. Add the two routes to the table of settings routes in `docs/reference/settings-api.md`. Check: the HTTP table of task 1.1 passes, and a change through the view and a change through `PATCH .../settings` give the same revision, `ETag` and audit entry.
- [ ] 2.2 Regenerate the files that the change touches with their generators: `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and the clients (`make clients-generate`). Never edit a generated file by hand. Do not change the version of the API description or its pin. Check: the named files change in the same pull request and `make pin-frozen` passes.
- [ ] 2.3 Run the fast checks of the change with `make test-changed`. It covers `internal/api/server/ip_allowlist_view.go` and the other files of this change. Check: it passes. The pull request body lists each mutant and the test that kills it.
