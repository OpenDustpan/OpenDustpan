Issue: #5296.

Short form: bug (test only).

## Problem

**Persona: maintainer.** `TestHelperRunnerIgnoresAReplacedCopy` and
`TestSweepHelperGuardsOnTheRealKernel` in `pkg/launcher/run` can fail with
`report = "NoNewPrivs=0 dumpable=0 env=0 sid_is_pid=true"`. CI then fails on a
change that does not touch the launcher.

## Evidence

- The failing report comes from the real helper: dumpable is 0, the
  environment is empty and the helper has its own session. Only the flag
  `NoNewPrivs` is 0.
- `PR_SET_NO_NEW_PRIVS` is an attribute of one thread. `/proc/self/status`
  shows the main thread of the process only.
- The report program of the test binary (`sweepHelperProgram` in
  `pkg/launcher/run/sweephelper_linux_test.go`) set the flag through
  `procwalk.RealHelperSystem` on the thread that ran its goroutine, and read
  `/proc/self/status`. When the Go runtime ran the goroutine on a thread
  other than the main thread, the report showed 0.
- Before the fix, `go test -race -count=300 -cpu N` of the two tests, with 8
  busy loops on 4 CPUs, failed 3 of 600 (N=1), 3 of 600 (N=4) and 4 of 600
  (N=16). Without load: 1 of 600 (N=1).
- The launcher binary is not affected: `launch` in
  `cmd/dustpan-launcher/main.go` calls `harden` before it starts any mode, and
  `harden` sets the flag on each thread with `syscall.AllThreadsSyscall`. New
  threads inherit it. The test binary does not run `harden`, and it cannot:
  `AllThreadsSyscall` fails with ENOTSUP in a binary with cgo, which a `-race`
  build is.

## Fix boundary

- `sweepHelperProgram` locks its goroutine to its thread before the
  hardening, and reads `/proc/thread-self/status`. The report shows the flag
  of the thread that set it.
- The check of the tests does not change: the report must still be
  `NoNewPrivs=1 dumpable=0 env=0 sid_is_pid=true`.
- No change of production code. The test is not skipped and has no retry.

## Check

`go test -race -count=300 -cpu 1,4,16 -run 'TestHelperRunnerIgnoresAReplacedCopy|TestSweepHelperGuardsOnTheRealKernel' ./pkg/launcher/run/`
passes, with and without CPU load.

## ADR check

No ADR is touched: the change edits a test program only.
`rg -n -i "no_new_privs|NoNewPrivs" docs/adr` finds no decision on the report
program of the tests.

## Open questions

none

Considered: `AllThreadsSyscall` in `procwalk.RealHelperSystem` (refused:
it fails with ENOTSUP in a cgo or `-race` build, and the launcher binary
already sets the flag on each thread before the helper runs); a check of each
thread in `/proc/self/task` (refused: the test binary does not run `harden`,
so only the thread of the helper carries the flag).
