## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and confirm that the change order core is on main. Record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add `TestNewDiscoverySpec` and `TestStartRefusesEmptyUnitForUnitJob` in NEW file `pkg/job/discovery_test.go`. Check: both fail on main and pass after the change.
- [ ] 1.2 Add `TestNewEdgesRefuses` (table: a unit outside the revision, a self edge, a repeated edge, a cycle of 2 and of 3 units) in NEW file `pkg/changeorder/edges_test.go`. Check: it fails on main and passes after the change.
- [ ] 1.3 Add `TestStartDiscoveryJob` through `POST /api/dustpan/v1/namespaces/{namespace}/jobs` with kind `discovery` in NEW file `internal/api/jobs/discovery_test.go`. Check: it fails on main and passes after the change. The job shows `kind` and the effective step timeout.

## 2. Build

- [ ] 2.1 Add the unexported field `kind`, `NewDiscoverySpec` and `IsDiscovery` in NEW file `pkg/job/discovery.go`, and the start check of the kind in the job service. Check: tests 1.1 pass, and `go test ./pkg/job/...` passes.
- [ ] 2.2 SECURITY. Write the grant row (holder the job principal, role `changeorder:author`, object the namespace, condition the job-ID claim) in the transaction of the job start, and end it in the transaction of the job end, in both SQL adapters. Check: removal test `TestDiscoveryGrantEndsWithJob` (a call with the token after the job end is denied) and `TestDiscoveryGrantOtherJobDenied` (the token of another job is denied); denial-entry test `TestDiscoveryGrantDenialAudited` reads the audit entry with the outcome denied.
- [ ] 2.3 Accept the kind `discovery` in the jobs API start route. Check: test 1.3 passes.
- [ ] 2.4 Add `Edge`, `Edges` and `NewEdges` in NEW file `pkg/changeorder/edges.go`, the table `change_order_edges` and the column `discovery_job_id` in the schema of both dialects, and the queries (`make generate`). Check: test 1.2 passes, and `sqlc diff` is clean.
- [ ] 2.5 SECURITY. Resolve the workspace name of each unit to the stable unit ID in the attach transaction, and store the ID only. Check: removal test `TestAttachRefusesUnknownWorkspace` calls the service with a name that has no workspace and gets `changeorder.ErrInvalid` naming the path, the name and the workspace create call; denial-entry test `TestAttachRefusalAudited` reads the refused attach entry.
- [ ] 2.6 SECURITY. Add the discovery step to the launcher in NEW file `pkg/launcher/discovery.go`: open the directory with `os.OpenRoot` on the source snapshot, run `terragrunt find --json --dag --dependencies`, then `tofu init` and `tofu workspace show` in each unit, as argument lists with no shell. Check: removal test `TestDiscoveryPathEscapeRefused` in NEW file `pkg/launcher/discovery_test.go` sends `../` and a symlink out of the snapshot straight to the step and gets `run.discovery-refused` with no read; denial-entry test `TestDiscoveryEscapeAudited` reads the job audit entry with the code.
- [ ] 2.7 SECURITY. Add the shim refusals before the attach: more than 100 units, and a unit of another namespace. Check: removal test `TestShimRefusesLimitAndForeignUnit` gives 101 units and a foreign unit with the attach stubbed to accept all, and gets `run.discovery-refused` with the count, the limit and the path; denial-entry test `TestShimRefusalAudited` reads the job audit entry.
- [ ] 2.8 SECURITY. Keep the attach checks of the change order service as a second layer, with a defense-in-depth comment. Check: removal test `TestAttachRefusesForeignUnitAndCycle` calls the service with 101 units, a foreign unit and a cycle, the shim skipped; denial-entry test `TestAttachRefusalAudited` passes.
- [ ] 2.9 SECURITY. Run the discovery step in the sandbox of every step. Check: removal test `TestDiscoveryStepWritesNoState` runs a hook that tries a state write and is denied; denial-entry test reads the denied state write entry.
- [ ] 2.10 Make the shim create the change order and attach revision 1 with the units and the edges, with the job token, through the change order API. Check: `TestShimWritesRevisionOne` reads the change order with `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` and finds 3 units, 2 edges and `discoveryJob`.
- [ ] 2.11 Add the line of the NEW code `run.discovery-refused` (the code and its arguments, as `TestNewCodesHaveTheirLine` prints it) in its place in the name order in `internal/errcode/testdata/catalog/run.txt`. Check: `go test ./internal/errcode/ -run TestNewCodesHaveTheirLine -count=1` passes.

## 3. Definition of done

- [ ] 3.1 Add the e2e step in NEW file `e2e/run_all_on_runner_discovery_test.go`: a real runner runs a discovery job over 3 Terragrunt units with real `terragrunt` and `tofu` binaries. Check: the change order has 3 units by stable ID, the edges of the tree, no state version, and the author is the requester.
- [ ] 3.2 Write `docs/guides/terragrunt-run-all.md` in the same pull request: start a discovery job, read the change order, and each error with the one command that helps. Check: a Go e2e test runs each command of the page against the e2e test server, and `make docs-lint` passes.
- [ ] 3.3 Agent pre-run (human run-through in person-steps (run-all-on-runner-discovery 3.3)): the developer completes discovery from the docs page alone, and each error names the one command that helps. Check: the transcript is in the pull request body.
- [ ] 3.4 Run the full check suite. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only)
