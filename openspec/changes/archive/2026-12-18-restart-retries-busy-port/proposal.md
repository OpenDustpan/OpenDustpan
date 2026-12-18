Issue: #4341.

## Why

**Persona: Embedder.** An embedder who runs `make crash-test` saw `TestBinaryCrash/sqlite` fail once in CI with `server binary did not start in time`, 30 s after the restart that follows the SIGKILL. The PostgreSQL cases passed in the same job.

## Root cause

The log of the failed job (run 45700357249, attempt 1) shows the output of the restarted server:

```
opendustpan: listen: listen tcp 127.0.0.1:46485: bind: address already in use
```

The first start binds an ephemeral port (`:0`). A restart binds that same port again, so the proxy target and the CLI settings stay valid. While the killed server is down, no server holds the port, and another process on the machine can take it. A port in the ephemeral range can be the local port of an outgoing connection, and the parallel store cases and the CLIs make such connections. The restarted server then exits at once with the bind refusal, and `waitForBackend` polls the dead port for 30 s. It is not a stale lock, a WAL file or a startup sweep of the SQLite store: the server never reached its database.

## What Changes

- `launchBinaryBackend` starts the server through `spawnUntilListening`. It reads the output of the new process. If the process writes the bind refusal, it reaps that process, logs its output and starts again, until `binaryStartTimeout`. When the server logs its listening line, it goes on to the health wait as before. Any other outcome is not retried.
- `TestSpawnUntilListening` runs the loop on shell processes: a start that listens at once makes 1 attempt, a start that finds the port in use twice makes 3 attempts. It fails when the retry is removed.

No product code changes. The test does not retry: each start has its own bound, and a start that fails in another way fails as before.

## Evidence

Same procedure before and after: start a binary server (SQLite, no CLI), kill it with SIGKILL, hold its port with a listener in the test, start the server again, and close the listener 2 s later. (The "after" run closes the listener with a timer, in a temporary test that is not part of the change.)

- Before: `StartServer` fails after 137 s: `server binary did not start in time`, output `bind: address already in use`. This is the failure of the issue.
- After: the test passes in 8.2 s. The start refused its port 25 times and then listened.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none
