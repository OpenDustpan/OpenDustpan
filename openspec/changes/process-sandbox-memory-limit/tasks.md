## 1. Failing tests first

- [ ] 1.1 SECURITY. Add `TestIsolationMemoryLimit` in pkg/runner: `process` gives `unsupported`; `kubernetes`, `gvisor` and `firecracker` give `sandbox`; an empty and an unknown isolation give `unsupported`. Removal test: make `sandbox` the default, and the rows for `process`, the empty isolation and the unknown isolation fail. Check: the test fails on main.
- [ ] 1.2 Add a test of the runner list route in internal/api/runnerpools: a runner with the isolation `process` has `"memoryLimit": "unsupported"`, and one with `gvisor` has `"memoryLimit": "sandbox"`. Check: the test fails on main.

## 2. The field

- [ ] 2.1 Add `MemoryLimit`, its constants (`MemoryLimitUnsupported` and `MemoryLimitSandbox`) and `Isolation.MemoryLimit` in pkg/runner. Check: 1.1 passes.
- [ ] 2.2 Add `memoryLimit` to `runnerJSON` and to the API description, so that the runner API capability description advertises `unsupported` for `process`, and generate the clients again (`make generate clients-generate`). Check: 1.2 and `make clients-check` pass.

## 3. Docs and checks

- [ ] 3.1 In docs/reference/runner-api.md, add `memoryLimit` to the fields of a runner entry, with its two values `unsupported` and `sandbox`. Say that `unsupported` is the value for `process` and an unknown isolation, and that it means the sandbox has no memory limit of its own. In docs/guides/runner-pools.md, show runner operators how to apply systemd `MemoryMax=` and `TasksMax=` to the runner service. State that the service budget is shared by the runner and its steps together, that a step can use the whole budget, and that the runner refuses startup when the operator requests a sandbox memory cap with `process`. State that a pool that requires enforced per-workload limits must select `kubernetes`, `gvisor` or `firecracker`, not `process`. Check: `make docs-lint` passes.
- [ ] 3.2 Run `make check`. Check: zero findings. Paste the output in the PR body.

## 4. OpenDustpan/dustpan-runner

- [ ] 4.1 In OpenDustpan/dustpan-runner (PR #7), confirm the runner refuses startup when the operator requests a sandbox memory cap with `process`, names `MemoryMax=` and `TasksMax=`, logs the warning at each start, and the service unit sets `MemoryMax=` and `TasksMax=`. Check: the runner tests for `run` and the coordinator pass, and the PR links this change.
