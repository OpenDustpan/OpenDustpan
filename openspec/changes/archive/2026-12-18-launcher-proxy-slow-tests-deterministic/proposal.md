Issue: #5234.

## Why

**Persona: runner operator.** A runner operator depends on the job proxy to end a host that answers too slowly with a 504 and to end an idle inspected connection. The tests that prove this, `TestSlowHost` and `TestIdleAfterHandshake` in `pkg/launcher/proxy/slow_test.go`, fail in merge queue runs and block merges for changes that do not touch the launcher.

## Problem

Both tests ran on real loopback sockets with limits of 100 ms (header and handshake) and 200 ms (idle) on the wall clock. These limits apply to every phase of the connection, not only to the phase under test. A stall of the test process of about 100 ms or more (a loaded CI runner, a garbage collection pause under the race detector) during the CONNECT, the TLS handshake of the client leg or of the host leg, or before the client writes its request passes one of these limits first. The proxy then closes the connection, and the client sees `handshake: EOF`, `EOF`, `http: server closed idle connection` or a 502.

## Evidence

The two tests with `-race -count=500`, `GOMAXPROCS=2`, 12 busy loops on 4 cores, and a freeze of the test process for 150 ms every 100 to 400 ms (SIGSTOP and SIGCONT):

- before: `TestSlowHost` 134 of 500 fail, `TestIdleAfterHandshake` 18 of 500 fail, with the errors of the issue;
- after: 0 of 500 fail for each test, also with a freeze of 400 ms.

## Fix boundary

Test code only, in `pkg/launcher/proxy`. No product code changes. The two tests run in a `testing/synctest` bubble on in-memory pipes (`net.Pipe`): the client, the proxy and the fake host connect with no socket, and every limit of the proxy runs on the fake clock of the bubble. The fake clock moves only when every goroutine of the bubble waits, so a slow CPU cannot pass a limit. The tests keep their limits and their checks: a 504 with the reason `timeout`, and a connection that ends when it is idle.

The pipe environment replaces the connect function of the outbound guard through a test export. The resolve and the address checks of the guard still run. The Control check of the socket does not run, because no socket opens. The tests of the guard (`guard_test.go`, `rebind_test.go`) keep the socket checks.

## Check

- The two tests pass with `-race -count=500` under the load and the freezes above.
- With the configured limits ignored (each limit at its default), both tests fail: `status 200, want 504` and `the connection stayed open`.
- `go test -race ./pkg/launcher/...`, golangci-lint on the package, `make semgrep` and `make test-changed` pass.

## ADR check

No ADR is touched. The change adds no dependency (`testing/synctest` is in the standard library) and no product behavior.

## Open questions

Open questions: none.

The questions considered: whether the proxy is wrong (no: a peer that moves no byte for the limit loses the connection by design, and the limits apply to each phase), whether larger limits are enough (no: a larger limit only makes a longer stall necessary, and the failure stays possible), and whether the other tests of `slow_test.go` need the same change (no: each of them checks the first phase of a connection, so a stall can only make the expected close come later).
