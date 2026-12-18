## 1. Build

- [x] Add `spawnUntilListening` and `awaitBindOutcome` to `e2e/binary.go`, and use them in `launchBinaryBackend`. Check: `go test -tags e2e ./e2e -run TestSpawnUntilListening` passes.
- [x] Add `TestSpawnUntilListening`. Check: it fails when the retry is removed.
- [x] Check the restart with a held port. Check: the server starts after the port is free, and the run output names each refused start.
