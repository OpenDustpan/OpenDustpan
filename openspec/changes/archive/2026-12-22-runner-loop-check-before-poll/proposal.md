# A check before each poll of the runner loop

## Why

A coordinator on a host checks before each poll that the host can start its sandbox. The runner loop in `pkg/runner/client` has no place for that check, so a host that cannot run a job still gets one.

Part of #970.

## What Changes

- `Config.BeforePoll` is a function that the loop calls before it signs each poll.
- After an error the loop does not poll. It writes a log record, waits and calls the function again.
- A drain ends the context of a running call.

## Capabilities

### Modified Capabilities

- `runner-loop-concurrency`: when the loop polls.

## Impact

- `pkg/runner/client`: `Config.BeforePoll` is new. No route and no server code changes.

## ADR check

- ADR 137, decision 3: "Before it joins, and before each poll, the coordinator checks that the host can start its sandbox." This change gives the loop the place for the check before each poll. The check itself and the reason in the heartbeat are not part of this change: the heartbeat has no field for the reason.
- ADR 130, decision 6: the loop still has one open poll.
- No conflict found.

## Open questions

none
