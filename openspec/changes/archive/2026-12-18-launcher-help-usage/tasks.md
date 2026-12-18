## 1. Build

- [x] 1.1 Add `HelpRequested` and `Usage` in `pkg/launcher/usage.go`, with `TestHelpRequested` and `TestUsageNamesEachFlagAndDefault` in `pkg/launcher/launcher_test.go`. Check: `go test -run 'Help|Usage' ./pkg/launcher/` passes, and each test fails when `HelpRequested` returns false.
- [x] 1.2 Call them from `main` in `cmd/dustpan-launcher/main.go`, with `TestHelpPrintsTheFlagsAndStopsWithZero` in `cmd/dustpan-launcher/binary_test.go` that runs the built binary with an empty environment. Check: `go test -run TestHelpPrints ./cmd/dustpan-launcher/` passes.
- [x] 1.3 Add the row of `--help` to the modes table in `docs/reference/launcher.md`. Check: `make docs-lint` reports nothing.
- [x] 1.4 `make check` with zero findings. Confirmed by: CI.
