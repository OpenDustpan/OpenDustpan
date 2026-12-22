# Runner key rotation in the runner loop

## Why

The key of a runner is valid for 30 days. The server asks for a new key after 25 days, with `rotateKey` in the heartbeat answer. The runner loop in `pkg/runner/client` ignores that field. So each runner that uses the loop stops after 30 days, and an operator must join it again with a new join token.

Part of #970.

## What Changes

- The loop makes a new key and sends the rotation when the server asks for it.
- The program gives the loop a key store. The loop stores the new key before the server can know it, and gives up the old key only after a heartbeat with the new key succeeds.
- After a restart, the program gives both keys to the loop. The loop finds out which one the server has.
- The program sends its own runner requests through the loop, so a rotation cannot break them.

## Capabilities

### New Capabilities

- `runner-key-rotation`: how the runner loop replaces its key without the loss of the runner.

## Impact

- `pkg/runner/client`: `KeyStore`, `Config.NextKey`, `Config.Keys` and `Loop.Send` are new. No route and no server code changes.

## ADR check

- ADR 133, decision 6 (owner): "The runner keeps the old key until a request with the new key succeeds." The loop is stricter: the request must be a heartbeat, and a 204 to the rotation does not count.
- ADR 133, decision 6 (owner): "So a runner that lost the answer of its rotation sends it again with the old key and the same new key, and gets the same answer." The loop repeats an open rotation and makes no second key.
- ADR 133, decision 6 (owner): "A key older than 30 days authenticates nothing". No change.
- No conflict found.

## Open questions

none
