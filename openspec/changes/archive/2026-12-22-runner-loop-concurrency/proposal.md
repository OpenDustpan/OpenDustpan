# Several claims at a time in the runner loop

## Why

A pool has a concurrency from 1 to 64, and the server gives it to each runner that joins. The runner loop in `pkg/runner/client` runs one claim at a time, whatever that value is. So an operator who raises the concurrency gets no more work done.

Part of #970.

## What Changes

- `Config.Concurrency` sets how many claims the loop runs at a time.
- Each claim has its own context and its own renewals. The end of one claim leaves the others.
- `Loop.Drain` stops the loop in two steps: first no more work, then, with the end of the context, the end of the running work.
- A refused answer to a poll no longer stops the claims that run, except for a runner that the server does not accept.

## Capabilities

### New Capabilities

- `runner-loop-concurrency`: how many claims the runner loop runs, and how it stops.

## Impact

- `pkg/runner/client`: `Config.Concurrency` and `Loop.Drain` are new. The loop calls the handler on several goroutines. No route and no server code changes.

## ADR check

- ADR 130, decision 6 (owner): "A pool has a concurrency from 1 to 64", with the default 1. The loop has the same bounds and the same default.
- ADR 133: the server permits one open poll for each runner. The loop keeps one open poll.
- No conflict found.

## Open questions

none
