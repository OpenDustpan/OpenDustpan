## 1. Failing tests first

- [x] 1.1 Add the tests of `internal/api/refusal/backoff_test.go`: `TestRepeatedFailuresPauseAppends`, `TestPauseKeepsCountingEveryRefusal`, `TestPauseGrowsTwofoldToTheCap`, `TestSuccessfulProbeEndsTheBackoff`, `TestPauseWritesOneLine`, `TestPauseHoldsTheCountsOfEndedWindows`. Check: `go test ./internal/api/refusal -run Pause` fails on main: `Recorder.WithClock` is not defined on main

## 2. Fix

- [x] 2.1 Add `internal/api/refusal/backoff.go` and route each append through `guarded`. Check: `go test -race ./internal/api/refusal` passes. Removal tests: removing the pause check, the doubling, the cap, the reset after a success, the hold of the counts or the single probe fails its test
