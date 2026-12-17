## Context

The launcher runs one direct dial to the server before the first step of a proxied claim. The probe in `internal/runnerroute/probe.go` reports isolation only for a positive sign of a drop: the probe limit ends the dial, or the kernel answers that the network is unreachable. At 141ec7af8 the probe accepted every dial failure once its timer fired. The first fix required a deadline error from the dial, but it accepted only `context.DeadlineExceeded`.

A real `net.Dialer` sets the socket write deadline and the context timer to the same instant. When the socket deadline fires first, the dial returns `*net.OpError` that wraps `os.ErrDeadlineExceeded`, and the dial context can still be open. A real drop then gave `ErrNotProved` and exit code 72 for 4 to 7 of 3000 dials.

## Decisions

1. **The probe limit decides, not the timer that fires first.** The dial context is `context.WithTimeoutCause(ctx, limit, errProbeLimit)`. A deadline error is `context.DeadlineExceeded` or `os.ErrDeadlineExceeded`. The probe accepts it only when the clock of the probe is at or after the dial deadline, and, after the dial context ends, `context.Cause` is `errProbeLimit`. A parent that ends first gives another cause, so the probe fails closed.
2. **The clock is a parameter.** `probeVia` takes `now func() time.Time`. `Probe` passes `time.Now`. Tests pass a clock that stands at the dial deadline or before it, so no test reads the wall clock to decide a result.
3. **Fail closed is unchanged.** A DNS error, a refusal, an unreachable host, a canceled dial, an unknown error, a deadline error before the dial deadline and a parent that ends give an error that wraps `ErrNotProved`.

## Structure

No structure removes the check: the error shape comes from the standard library dialer, and the probe cannot make the two timers fire in one order. The cause of the dial context is the structure that removes the race of the parent: only the probe limit sets `errProbeLimit`. The remaining checks are guards with removal tests (see `tasks.md`).

## Layers

| Layer | Hostile input | Test |
| --- | --- | --- |
| IP literal check in `probeVia` | a name, an empty address, port zero | `TestProbeAddressRefused` |
| Parent context check in `droppedBy` | a canceled or expired parent with an unreachable network | `TestProbeFailsClosed/{canceled,expired}_parent_with_an_unreachable_network` |
| DNS check in `droppedBy` | a DNS error that wraps a deadline error | `TestProbeLateFailure/DNS_timeout` |
| Deadline shapes in `droppedBy` | a socket deadline error before the context timer | `TestProbeDropSigns/socket_deadline_before_the_context_timer` |
| Clock check in `limitEnded` | a deadline error before the dial deadline | `TestProbeDeadlineNotConfirmed/{socket,context}_deadline_before_the_probe_limit`, `TestProbeFailsClosed/timeout_before_the_probe_limit` |
| Cause check in `limitEnded` | a parent that ends during the wait | `TestProbeDeadlineNotConfirmed/parent_ends_*` |
| Launcher refusal | a probe error or an address that the probe cannot dial | `TestProbeIsolationFailsClosed`, `TestRunModeStopsOnAFailedProbe` |

## Denial entry

The launcher runs inside the sandbox and has no audit store. Its denial entry is the `notProved` log line with the reason `network-not-isolated` and the exit code 72 in `cmd/dustpan-launcher/probe.go`. `TestProbeIsolationFailsClosed` reads that log line.

## Risks

- A clock that differs from the clock of the context timer could accept a deadline error early. `Probe` uses `time.Now`, which compares with the monotonic reading of the dial deadline.
- The wait for the dial context after a confirmed deadline is bounded by the limit of the probe.
