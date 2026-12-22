## 0. Gates

- [x] 0.1 Gate. Do not start a task until `launcher-step-user` PR A (task 3.10) and PR B are on main. Check: `git grep -n 'func CheckLauncherCapabilities' origin/main -- pkg/runner` gives one line.

## 1. Failing tests first

- [x] 1.1 SECURITY. Add the rows with no step user to `TestCheckLauncherCapabilities` in pkg/runner/capability_test.go (moved from `launcher-step-user` task 2.16): no step user and all sets empty with `NoNewPrivs` 1 passes; a non-root launcher with a full bounding set and no step user passes (the type has no bounding field); no step user and one bit in permitted, effective or ambient is refused. Removal test: remove the check of the permitted set with no step user, and its row passes. Check: `launcher-step-user` landed the rows of `TestCheckLauncherCapabilities`, and they pass on main. The rows that apply the rule to a run, `TestARunWithNoStepUserRefusesACapability`, fail on main.
- [x] 1.2 SECURITY. Add the row `capset ENOTSUP` to `TestDropWithoutStepUser` in cmd/dustpan-launcher/capdrop_test.go (moved from `launcher-step-user` task 2.21): a `capset` that returns `ENOTSUP` gives `ExitSandbox`. Removal test: ignore the error of `capset`, and the row fails. Check: main has no drop to test.

## 2. The drop

- [x] 2.1 SECURITY. Moved from `launcher-step-user` task 3.13. In `run` mode with no step user, the launcher drops permitted, effective, inheritable and ambient with `capset` on one thread and an `execve` of its binary from that thread, reads the sets of each thread again, and `CheckLauncherCapabilities` requires all three empty. Make `golang.org/x/sys` a direct requirement in go.mod. Check: the rows of 1.1 and 1.2 pass, and `go mod tidy -diff` reports nothing.

## 3. Docs and checks

- [x] 3.1 In docs/guides/runner-step-user.md, say that a launcher with no step user now runs with no capabilities: a root launcher loses its defaults, `CAP_DAC_OVERRIDE` included, and a step that needs them fails. Check: `make docs-lint` passes.
- [x] 3.2 Run `make check`. Check: zero findings. Paste the output in the PR body. Confirmed by: CI.
