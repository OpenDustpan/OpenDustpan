## 1. Failing tests first

- [x] 1.1 Test the allowlist: `TestCheckNameHostile` and `TestCheckNameAllowed` in `internal/instance/instance_test.go`. Check: fails on main (no `CheckName`).
- [x] 1.2 Test the flag layer: `TestServeCheckRefusesHostileInstanceName` and `TestServeCheckKeepsInstanceName` in `cmd/opendustpan/serve_instance_name_test.go`. Removal test: the test fails when the flag check is removed. No denial entry: a start that the flag check stops sends no request. Check: fails on main (no flag).
- [x] 1.3 Test the server layer: `TestInstanceNameHostile` in `pkg/dustpan/instance_name_test.go` sends each hostile name straight to `NewServer`. Removal test: fails when `checkInstanceName` is removed. Check: fails on main (no `WithInstanceName`).
- [x] 1.4 Test the row: `TestInstanceNameReplacesTheRowOfAnEarlierStart` in `pkg/dustpan/instance_name_test.go`. Check: fails on main.

## 2. Implementation

- [x] 2.1 Add `CheckName`, `MaxNameLength` and `ErrInvalidName` to `internal/instance/instance.go`, and update its package doc. Check: task 1.1 passes.
- [x] 2.2 Declare `instance-name` in `internal/cli/settings.go` and `internal/cli/serve.go`, register and check it in `cmd/opendustpan/main.go`, and log `version_row_id`. Regenerate `docs/reference/configuration.md` with `make generate`. Check: task 1.2 passes and `go test ./internal/cli/` passes.
- [x] 2.3 Add `WithInstanceName` and the report of a replaced row to `pkg/dustpan/instances.go`, and the field and its check to `pkg/dustpan/dustpan.go`. Check: tasks 1.3 and 1.4 pass.
- [x] 2.4 Set `DUSTPAN_INSTANCE_NAME` from the pod name in `deploy/helm/opendustpan/templates/_helpers.tpl`, and regenerate the golden files in `deploy/helm/charttest/testdata/` with `go test ./deploy/helm/charttest -update`. Check: `go test ./deploy/helm/charttest` passes with Helm 3.

## 3. User path

- [x] 3.1 Add the e2e step `TestBinaryInstanceNameKeepsOneRow` in `e2e/instance_name_test.go`, with `Env.SetInstanceName` in `e2e/upgrade.go` and the flag in `e2e/binary.go`: start with a name, SIGKILL, start again, and `GET /api/server/instances` lists one row. Check: `E2E_SERVER=binary go test -tags e2e -run TestBinaryInstanceNameKeepsOneRow ./e2e/` passes.
- [x] 3.2 Add the section "Give each instance a stable name" to `docs/guides/several-instances.md`. Check: `make docs-lint` passes.
- [x] 3.3 Add the term "Instance name" with its _Avoid_ line to `GLOSSARY.md`. Check: `make docs-lint` passes.
- [x] 3.4 Usability check: the operator sets the flag from the docs page alone, and the error names the flag and the variable. Check: the pull request body records the walk.
