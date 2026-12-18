## 1. Report program

- [x] 1.1 No route: the change edits a test program only. In `sweepHelperProgram` (pkg/launcher/run/sweephelper_linux_test.go), lock the goroutine to its thread before the hardening and read `/proc/thread-self/status`. Check: `go test -race -count=300 -cpu 1,4,16 -run 'TestHelperRunnerIgnoresAReplacedCopy|TestSweepHelperGuardsOnTheRealKernel' ./pkg/launcher/run/` passes with and without CPU load. Mutation: a read of `/proc/self/status` fails under load; no thread lock fails when the goroutine parks between the call and the read.

## 2. Definition of done

- [x] 2.1 Run the checks. Check: `go test -race ./pkg/launcher/...`, `golangci-lint run ./pkg/launcher/run/...` and `make test-changed` pass.
