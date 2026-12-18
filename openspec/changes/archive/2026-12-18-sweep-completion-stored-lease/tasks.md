## 1. Build

- [x] Write the conformance case `testCompleteScanStoredLeaseEnded` and the `ClaimScanFor` hook. Check: `go test -run TestUnmanagedScanStoreConformance ./internal/store/sqlite/ ./internal/store/postgres/` passes.
- [x] Compare the stored lease in `completionClaim`. Check: `golangci-lint run ./internal/store/...` reports nothing.
- [x] Write `TestLogMissingSweepStoresNamesEachStore`. Check: `go test -run TestLogMissingSweepStores ./pkg/dustpan/` passes.
