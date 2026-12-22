## 1. Failing tests first

- [ ] 1.1 SECURITY. Add `TestIsolationNetwork` in pkg/runner: `process` gives `host`; `kubernetes`, `gvisor` and `firecracker` give `separate`; an empty and an unknown isolation give `host`. Removal test: make `separate` the default, and the rows for the empty and the unknown isolation fail. Check: the test fails on main.
- [ ] 1.2 Add a test of the runner list route in internal/api/runnerpools: a runner with the isolation `process` has `"network": "host"`, and one with `gvisor` has `"network": "separate"`. Check: the test fails on main.

## 2. The field

- [ ] 2.1 Add `Network`, its constants and `Isolation.Network` in pkg/runner. Check: 1.1 passes.
- [ ] 2.2 Add `network` to `runnerJSON` and to the API description, and generate the clients again (`make generate clients-generate`). Check: 1.2 and `make clients-check` pass.

## 3. Docs and checks

- [ ] 3.1 In docs/reference/runner-api.md, add `network` to the fields of a runner entry, with its two values. Say that `separate` is not an egress limit. In docs/guides/runner-pools.md, say what a step on a runner with the isolation `process` can reach. Check: `make docs-lint` passes.
- [ ] 3.2 Run `make check`. Check: zero findings. Paste the output in the PR body.
