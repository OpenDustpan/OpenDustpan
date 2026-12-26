## Context

A batch of records needs a live claim at three places: the lookup of the proxy session, the handler, and the transaction of the store. The end of the phase ends the claim, so each one refuses.

## Decisions

1. **An end mark closes the log.** The body of a request has records, or the field `last` with the number of the missing records, and never both. The number of a mark in the path is the number of the stored batches, so a mark that comes before a batch is refused.
2. **The log keeps the mark.** `job.ProxyLog.Mark` holds the number of the batches and the missing count. After that, the same mark again gets the same answer, another mark is a conflict, and each new batch is refused.
3. **A narrow lookup.** The port method `LateProxySession` returns a proxy session whose claim ended. Only the records route calls it, and only after the normal lookup answered `claim-lost`. A launcher session is not found there.
4. **The store decides the time.** It compares the clock of the database with `EndedAt` of the log in the same transaction. The limit is one constant, `job.LateProxyRecords`, 30 seconds.
5. **Complete is a fact that the proxy reports.** The records are complete only when each job proxy of the phase sent its mark and named no missing record. Without a mark they are not complete, and the count is not known. The same holds when a claim ran a step and has no log. A claim with no proxy rule starts no job proxy, so the server opens no log for it. While the phase runs, or while the last job proxy can still send its mark, the answer is `pending`: another claim can take the phase over after a mark.
6. **The log names the claim that ended the phase.** `job.ProxyLog.EndedPhase` is set in the transaction that ends the phase. Only that log takes late records. So a claim that another claim replaced gets `claim-lost`, also when the later claim opened no log.
7. **One late request does not lose a batch.** The server stores nothing of a batch with a request after the end. The job proxy then sends the first half of the records with the same number, and so on. Only the records from that request on are lost, and the mark counts them.
8. **One claim has one log.** After its mark, a claim opens no other log.

## Contract

`POST /runner/v1/proxy/session/records/{seq}` gets the optional field `last: {"missing": 0}`, with an empty list of records. The answers 204, 400 `invalid`, 409 `claim-lost` and 409 `conflict` do not change. A late batch with a request that started after the end of the phase gets the new answer 400 `request-after-end`.

`GET .../jobs/{job_id}/proxy-records` gets the object `completeness: {"state": "complete" | "not-complete" | "pending", "missing": <number or null>}`. The job shows the same object as `proxyRecords` in each phase with a job proxy.

## Security

| Layer | Rule | Hostile test |
| --- | --- | --- |
| lookup of the session | Only a proxy session, and only with a runner that is not retired. | A launcher session, a retired runner, an unknown session. |
| handler | Only the records route, with a valid proof of the key of the session. | Each other proxy route with the ended session, a mark with records, a wrong key. |
| recorder | The session of the log, the operation, and each limit of a batch. | Another session, another operation, a wrong number of batches. |
| store | The log of the claim ended at most 30 seconds ago and has no mark, and each request started before the end. | One millisecond after the limit, a batch after the mark, a later request, a claim that was replaced, another namespace. |

The caps of the log do not change. A failure to read the job is an error and never an acceptance. Each late batch writes one audit entry, and each refusal a denied one.

## Risks

- A runner that a person controls can report a wrong count. The records come from the runner, so this is true for each record. The guide says it.
