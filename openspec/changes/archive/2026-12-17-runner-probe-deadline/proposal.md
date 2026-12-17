## Why

A runner operator needs the launcher to stop when a direct connection fails without proof of a packet drop. At 141ec7af8, `droppedBy` in `internal/runnerroute/probe.go` accepts every failure once the timer fires. All five rows of `TestProbeLateFailure` report isolation on that revision.

## What changes

Apply decision 6 of `job-proxy-sandbox-isolation` to a dial result that races the timer. Require a deadline error from the dial and an expired probe timer with a live parent. Reject DNS errors even when they wrap deadline errors. Keep the kernel network-unreachable case. Accept the socket deadline error of a real dialer (`os.ErrDeadlineExceeded`) as well as `context.DeadlineExceeded`, and confirm the deadline with the clock of the probe and the cause of the dial context. Check the probe and launcher refusal tests under the race detector.

Design decision 6 of the parent change gives the two positive results. The launcher calls the probe directly in `cmd/dustpan-launcher/probe.go`, so the fix does not depend on the adapter, the SDK export or the guest kernel. The parent proposal excludes task 2.7 from its questions Q1 to Q3, and those questions stay open there.

## ADR check

ADR 330, decisions 1 and 2 (owner, extended by ADR 353), says “The coordinator drops each other packet of the sandbox, DNS included.” It also says “If the connection opens, the launcher runs no step, reports the phase failed with the reason `network-not-isolated`, and ends with the exit code 72.” The fix preserves this refusal and the proxy opt-in boundary.

## Open questions

none
