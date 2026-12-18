## 1. Deterministic slow-peer tests

- [x] 1.1 Add the pipe environment (`pkg/launcher/proxy/pipe_test.go`) and the test export `WithPipeDial` (`pkg/launcher/proxy/exports_internal_test.go`). Check: `go vet ./pkg/launcher/proxy/` passes.
- [x] 1.2 Run `TestSlowHost` and `TestIdleAfterHandshake` (`pkg/launcher/proxy/slow_test.go`) in a synctest bubble on the pipe environment. Check: 0 of 500 fail for each test with `-race`, `GOMAXPROCS=2`, CPU load and freezes of the test process; before the change, 134 and 18 of 500 failed.
- [x] 1.3 Show that the checks still fail when the limits do not apply. Check: with each limit at its default, `TestSlowHost` reports `status 200, want 504` and `TestIdleAfterHandshake` reports `the connection stayed open`.
