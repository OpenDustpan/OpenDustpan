# The last connection records of a phase

Issue: #4096.

## Why

A **developer** reads the connection records of an apply, to see each host that the job called. The job proxy sends the records in batches. When the phase ends, its claim ends with it, and the server refuses the batch that is still on its way. So the last requests of a step can be missing, and nothing on the job says so. A step can cause this on purpose, because it can choose the time of its last request.

## What Changes

The decision of 22 December 2026 is: "The server takes records for at most 30 seconds after the end of the phase, only from the same proxy session, only records (nothing else that the session could do), only with a request time before the end of the phase, and with the same size limits. A second batch after the last one is refused." And: "The job shows "connection records are not complete" with the count when it is known."

1. The server takes record batches of the same proxy session for at most 30 seconds after the end of the phase, with the same limits.
2. The job proxy ends its records with an end mark. The mark says how many records it could not send. The server refuses each new batch after the mark.
3. The job says for each phase with a job proxy if its connection records are complete, and how many are missing when the proxy told it.
4. The guide says that the records come from the proxy, and that they can miss requests when the runner or its machine dies.

### Not in this change

- A step that fills the log of the phase still stops each new request. That is a sentence of ADR 330, and its change is a separate question.

## Usability

The person reads the job. A line says "Connection records are not complete" with the number of the missing records, or without a number when the proxy did not report. No other step is necessary.

## ADR check

- **ADR 330** (owner): the job proxy records each request, and a full buffer stops a new request. This change keeps both, and adds the end of the record.
- **ADR 250** (owner), defense in depth: the handler, the recorder and the store each refuse a late batch that is not allowed.
- **ADR 439 decision 13** (owner): "The server revokes the job token and the credentials of the step at once when it confirms that the pod ended." A proxy session is not a job token and holds no credential of the step. After the claim it opens only the records route, so it gives no access.

The "Changed by" chains are in `docs/adr/INDEX.md`.

## Open questions

none

Questions considered:

- Can the late batch hold a request that started after the end of the phase? No. Each record has the time of its request, and the server refuses a batch with a request that started later. The end of a request can come later, because the call that ends the phase goes through the job proxy too.
- What does a takeover change? The claim that was replaced ended the log only when the phase ends. A session of a replaced claim gets `claim-lost`, also after the end of the phase.
- Is the end mark a batch? No. The records can fill more than one batch at the end of the phase, and a mark with no record is small and safe to send again. The rule "a second batch after the last one is refused" holds for the mark.
- Does a second audit entry change the first one? No. The entry of the end of the phase stays, and each late batch and a late mark get their own entry, with the reason `proxy-records-late`.
