Issue: #5243.

## Why

**Persona: runner operator.** A runner operator depends on the launcher to stop a running step with SIGINT when the platform stops the launcher, and to report the exit code of that signal. `TestTheLauncherStopsAStep/stop_signal` in `pkg/launcher/run` proves this, and it failed once in CI with "want the exit code of SIGINT".

## Problem

The test closed the stop channel 200 ms after it started the launcher, on the wall clock. The launcher checks the stop channel before it starts the process of a step, and it ends a step with the exit code -1 when the channel is closed at that check. A launcher that needs more than 200 ms to reach the process start (a loaded CI runner, the race detector) saw the closed channel at the check, did not start the process, and reported -1 instead of the exit code of SIGINT. The launcher is correct: a step after a stop never starts a process. The test chose the wrong moment for the stop.

## Evidence

`go test -race -count=200 -cpu 1,2,8` of the test passes before the change, also with 8 busy loops, because the start is fast on an idle machine. With the 200 ms timer replaced by an immediate close, which is what a slow start does, the test fails in each run with `end = {ExitCode:-1 ...}, want the exit code of SIGINT`.

## Fix boundary

Test code only, in `pkg/launcher/run`. The step now writes to a FIFO when its process runs, and the test closes the stop channel only after it reads that write. No timer decides the moment of the stop. The test keeps its checks: the finish message, the exit code of SIGINT and the 10 second bound. The timeout case is not changed.

## Check

- `go test -race -count=500 -cpu 1,2,8 -run TestTheLauncherStopsAStep ./pkg/launcher/run/` passes.
- golangci-lint on the package reports nothing.

## ADR check

No ADR is touched. The change adds no dependency and no product behavior.

## Open questions

Open questions: none.

The questions considered: whether the launcher must report SIGINT for a stop before the process start (no: it starts no process, and the exit code -1 with the stop message is the defined result), and whether `testing/synctest` applies (no: the step is a real process).
