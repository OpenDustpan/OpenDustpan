## 1. Build

- [x] Add the pattern check and `ErrNotReducingRoute` to `HandleReducing`. Check: `go test -race ./internal/api/idempotent ./internal/api/server` passes.
- [x] Add the hostile test and the listed-route test. Check: the hostile test fails when the check is removed.
- [x] Update the comments of both stores. Check: `golangci-lint run ./internal/store/...` reports nothing.
