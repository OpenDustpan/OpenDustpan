---
version: 1
---

Issue: #4835.

## Why

Persona: an operator whose audit store is down. Each refused request writes one audit entry through the refusal recorder. When the append fails, the recorder gives the write back to the limiter, so that a failed append never hides the refusals of its window. The next refusal of the key tries the append again. While the store stays down, each refusal makes one append call and one log line, at the rate of the requests.

The path:

1. The audit store fails. Requests are refused.
2. The recorder tries three appends, writes one log line that says the appends are paused, and then makes no append for a short pause. The answer to each caller is the same refusal as before.
3. Each refusal is still counted. When an append works again, the first entry carries the count of the refusals that wrote no entry.
4. The operator reads the log line, checks the audit store, and reads `GET /api/audit/entries` on `@server` for the counts after the store recovers.

Errors and the one command that helps: the caller sees the refusal and never the store failure. The operator checks the audit store, then reads `GET /api/audit/entries`.

### Evidence

- The recorder gives the write back and tries again with each refusal. Proof: `rg -n 'limiter.Release' internal/api/refusal/refusal.go` on main shows two calls, one for the entry and one for the overflow entry, and no pause.
- The issue comment of the owner decides the shape: pause all appends of the recorder after N consecutive failures, count every refusal, write one log line for each pause, grow the pause twofold up to a cap well below the one-minute window of the limiter.
- No ADR records a back-off. ADR 382 decision 2 says that the limiter drops no refusal from the count, and the back-off keeps it.

## ADR check

- ADR 382, "A repeatable domain refusal goes through the shared denial limiter". Owner-tagged. Changed-by chain: none. Current rule in `docs/adr/INDEX.md`: accepted, extends ADR 250 decision 3.
  - Decision 2: "The limiter drops no refusal from the count. The audit log shows the first refusal and the count of the others, so ADR 250 decision 3 holds." The back-off keeps this: a paused refusal gives its write back, and the count of an ended window waits in the recorder until an append works.
- ADR 250, decision 3, "Limit the effect", and decision 5, "Fail closed": the back-off limits the effect of a failing store, and the answer to the caller stays a refusal.

## Fix boundary

- `internal/api/refusal` only: the new file `backoff.go` and the append path of `refusal.go`. Each append of the recorder goes through one function, so no path reaches the store during a pause.
- The constants, in `backoff.go`: `failuresBeforePause` = 3, `basePause` = 1 s, `maxPause` = 15 s. Three failures in a row show a store that is down and not one bad entry. The pauses are 1 s, 2 s, 4 s, 8 s and then 15 s. The cap is a quarter of the one-minute window of the limiter, so no refusal waits longer than the limiter already allows.
- At the end of a pause one append goes through as a probe. A probe that works ends the back-off. A probe that fails starts the next, longer pause.
- The counts of windows that end during a pause are held in the recorder, up to the size of the table of the limiter. A count beyond that joins one overflow count. A held count is written when an append works.
- The log line of a pause holds the pause and the count of failures. It holds no text of an error.

## Check

- `go test -race ./internal/api/refusal`

Open questions: none. Considered: N and the base (answered: 3 and 1 s, see the fix boundary); per key or per recorder (answered by the owner: per recorder); the count of a window that ends in a pause (answered: held, see the fix boundary); several callers at the end of a pause (answered: one probe, the others wait for the next pause).
