---
version: 1
---

Issue: #5312.

## Why

Persona: an operator of a runner pool. A runner polls for work, and the server gives a phase back when it cannot read the job, the namespace fence or the gates. The runner sees an error. The operator sees no record of the refusal.

The path:

1. A runner polls `POST /runner/v1/claim`. A store read of the claim fails.
2. The server gives the phase back, logs the error and answers the poll with the error. It writes no audit entry.
3. The operator reads `GET /api/audit/entries` on the scope `@server` and finds one denied `runner:claim` entry for each job, cause and minute, with a count.

Errors and the one command that helps: a poll that fails with a read error keeps its answer. The operator reads `GET /api/audit/entries` on `@server` for the codes `job-unread`, `fence-unread` and `gates-unread`.

### Evidence

- The give-backs on a read error write no entry. Proof: `rg -n 'c.giveBack\(' pkg/job/claimer.go` on main shows the give-backs in `claimOnce`, `applyClaim`, `endPhase` and `giveBackOrEnd`, and none writes an audit entry.
- CLAUDE.md, "Security code: defense in depth", step 5: on an error, deny, and write the denial to the audit log. "No magic": each automatic action writes a record.
- The flood concern: a runner polls many times in a minute, and the same read fails each time. One entry for each poll would fill the audit log. ADR 382 decisions 1-3 answer it: the first refusal of a key in a window writes an entry, and the next entry carries the count.

## ADR check

- ADR 382, "A repeatable domain refusal goes through the shared denial limiter". Owner-tagged decisions 1, 2 and 3. Changed-by chain: none. Current rule in `docs/adr/INDEX.md`: accepted, extends ADR 250 decision 3.
  - Decision 1: "A domain refusal that the same caller can repeat [...] goes through the shared denial limiter. The first refusal of a key in a window writes the audit entry."
  - Decision 2: "The limiter drops no refusal from the count."
  - Decision 3: "A new domain refusal that a caller can repeat records its audit entry through the shared denial limiter."
  - This change follows the three decisions. The key is the cause and the job. The window is the limiter default, one minute.
- ADR 250, decision 5 (fail closed, record the denial): the give-back stays a refusal, and the entry is the record.

## Fix boundary

- The give-backs on a read error in `pkg/job/claimer.go`: the job read, the namespace fence read and the gate read. The give-backs on a write error or on a conflict are not read errors and stay as they are.
- A new option `job.WithGiveBackAudit` gives the claimer an `AppendServer` auditor and a counter. The counter is the shared denial limiter, behind two functions, in the new package `internal/claimdenial`: package job is linked by the launcher contract, which must not link the limiter. The built-in stores give both in `pkg/dustpan/builtin_stores.go`.
- The entries go to the installation scope. The read that failed (the job, the namespace) is the read that an entry in the scope of the namespace needs, so a scoped append could fail for the same cause.
- The entry has no secret and no error text. It holds the code, the job ID and the count.

## Check

- `go test -race ./pkg/job -run GiveBack`
- `go test -race ./pkg/dustpan -run Claim`

Open questions: none. Considered: the scope of the entry (answered: installation scope, see the fix boundary); the window (answered: ADR 382, one minute); the key (answered: job and cause, so a flood of one cause cannot hide another); a failed append (answered: the count goes back to the limiter and the next entry carries it).
