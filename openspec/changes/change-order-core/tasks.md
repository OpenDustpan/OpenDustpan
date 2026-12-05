SECURITY: this change is security code (ADR 250). It decides the namespace of each unit, the authors and the refusals of an agent. Each layer has its own hostile table, and each guard has a removal test. Review: a cheap-model review of the change, a Claude review for security (rev2), and the Opus review of the stack.

## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Write the domain value hostile tables with each case of the design, with a stored creator with the kind `agent` and one with an agent reference in `TestRestoreHostile`, and add the NEW file `pkg/changeorder/leak_test.go`. Check: NEW tests `TestNewOrderHostile` and `TestRestoreHostile` in `pkg/changeorder` fail on main (the package does not exist).
- [ ] 1.2 SECURITY. Write the table of transitions row by row from ADR 190 decision 8, apart from the code. Check: NEW tests `TestNextTable` and `TestNextHostile` in `pkg/changeorder` fail on main.
- [ ] 1.3 SECURITY. Write the agent table: each method, `changeorder.MethodExpire` included, with a person, with the kind `agent`, with an agent reference, and an unknown method. Check: NEW test `TestCheckAgent` in `pkg/changeorder` fails on main.
- [ ] 1.4 SECURITY. Write the close and expiry hostile tables with each case of the design. Check: NEW tests `TestCloseHostile` and `TestExpireHostile` in `pkg/changeorder` fail on main.

## 2. Build

- [ ] 2.1 SECURITY. Add the NEW files `pkg/changeorder/changeorder.go` and `pkg/changeorder/errors.go` with the NEW types, constructors, getters, limits and sentinels of the design. Check: `TestNewOrderHostile` and `TestRestoreHostile` pass, and removing each guard of `changeorder.NewOrder` makes one case fail (the removal list is in the pull request body).
- [ ] 2.2 SECURITY. Add the NEW file `pkg/changeorder/next.go` with the NEW `changeorder.Next`. Check: `TestNextTable` and `TestNextHostile` pass, and removing the terminal check or the `applying` row makes one case fail.
- [ ] 2.3 SECURITY. Add the NEW file `pkg/changeorder/agent.go` with the NEW `changeorder.Method` and `changeorder.CheckAgent`, and the NEW methods `changeorder.Order.Close` and `changeorder.Order.Expire`. Check: `TestCheckAgent`, `TestCloseHostile` and `TestExpireHostile` pass, and removing the default branch that refuses makes the unknown method case fail.
- [ ] 2.4 In `.golangci.yml`, add `pkg/changeorder` to the depguard `domain` list, and add the NEW depguard rule `changeorder-no-job` that refuses an import of the job package, (read only) `pkg/job`, in `pkg/changeorder`. Check: `golangci-lint run ./pkg/changeorder/...` reports nothing, and a test import of (read only) `pkg/job` in a scratch copy gives a depguard finding (recorded in the pull request body).

## 3. Definition of done

- [ ] 3.1 No route: the test calls the domain values in `pkg/changeorder` only. Check: `go test -race ./pkg/changeorder/...` passes.
- [ ] 3.2 Agent pre-run (human run-through in person-steps (change-order-core 3.2)): Usability check: a reader of `go doc ./pkg/changeorder` finds each sentinel, each limit and the table of transitions. Check: the pull request body holds the `go doc` output.
- [ ] 3.3 Full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
