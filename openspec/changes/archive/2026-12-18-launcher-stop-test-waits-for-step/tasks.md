## 1. Stop test waits for the step

- [x] 1.1 Make `TestTheLauncherStopsAStep/stop_signal` close the stop channel only after the step reports that its process runs. Check: `go test -race -count=500 -cpu 1,2,8 -run TestTheLauncherStopsAStep ./pkg/launcher/run/` passes; with the stop closed before the start the old test fails with `want the exit code of SIGINT`.
