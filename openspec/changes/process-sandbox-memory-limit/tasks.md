## 1. Failing tests first

- [ ] 1.1 SECURITY. Add `TestIsolationMemoryLimit` in pkg/runner: `process` gives `none`; `kubernetes`, `gvisor` and `firecracker` give `sandbox`; an empty and an unknown isolation give `none`. Removal test: make `sandbox` the default, and the rows for the empty and the unknown isolation fail. Check: the test fails on main.
- [ ] 1.2 Add a test of the runner list route in internal/api/runnerpools: a runner with the isolation `process` has `"memoryLimit": "none"`, and one with `gvisor` has `"memoryLimit": "sandbox"`. Check: the test fails on main.

## 2. The field

- [ ] 2.1 Add `MemoryLimit`, its constants and `Isolation.MemoryLimit` in pkg/runner. Check: 1.1 passes.
- [ ] 2.2 Add `memoryLimit` to `runnerJSON` and to the API description, and generate the clients again (`make generate clients-generate`). Check: 1.2 and `make clients-check` pass.

## 3. Docs and checks

- [ ] 3.1 In docs/reference/runner-api.md, add `memoryLimit` to the fields of a runner entry, with its two values. In docs/guides/runner-pools.md, say what a step on a runner with the isolation `process` can do to the memory of its machine, and name `MemoryMax=` and `TasksMax=`. Check: `make docs-lint` passes.
- [ ] 3.2 Run `make check`. Check: zero findings. Paste the output in the PR body.
