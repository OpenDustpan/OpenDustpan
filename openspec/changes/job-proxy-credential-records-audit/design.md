## Context

The job proxy makes a record for each request and gives it to `proxy.Records`. In the coordinator the sink is the blocked log of the job, which writes a line only for a refused request. This change adds a sink that sends each record to the server.

## Decisions

1. **The proxy log is a part of the phase, not a step.** `job.Phase` gets `ProxyLogs []ProxyLog`, one for each claim that opened a proxy session. A step record is not used: the rule for a lost claim (`job.AfterLostClaim`) reads the step records to decide if a phase can run again, and a proxy log must not change that.
2. **The bytes use the store of the job logs.** A proxy log has a `job.LogRef`. Its chunks go through the same reserve, seal and confirm as a chunk of a step log, with a row in `job_logs`. So the retention, the artifact sweep, the backup and the item keys work with no second path. The `step` of the row is empty, which no step name can be. Two things differ from a step log. A proxy log has no hash of the whole log, because its phase can end with no live claim. The seal of each chunk still binds the chunk to its place, and the job counts the chunks. A person cannot replace text in a proxy log, because the server writes it from checked fields.
3. **The server writes the stored bytes.** The body of a batch is a JSON list of records. The handler decodes it strictly, checks each field, and stores its own encoding, one JSON object on each line. The bytes of the job proxy are never stored.
4. **Two parts for one allowed request.** A record has an `id` that counts up in one job proxy, and a `part`: `start`, `end` or `refused`. The start is in the buffer before the job proxy connects to the host. A refused request has only the part `refused`. The read route joins `start` and `end`.
5. **One queue for each sink.** The job log and the server each have their own queue of 10,000 records. A server that does not answer does not hold back the lines of the job log. A record keeps its place in a queue until the sink took it, and a request starts only with room in both queues. A connection to the server has 128 places of its own, so a step that fills a queue cannot stop the calls of its launcher.
6. **A barrier before the server.** The job proxy sends all waiting records before it answers a CONNECT to the host of the server. If the server does not take them in 5 seconds, the CONNECT gets 503 with the reason `records-unavailable`. The launcher ends a phase on a new connection, so the end always passes this barrier. A connection to the server does not wait after the server gave a final answer to the records (decision 9).
7. **One audit entry in the transaction that ends the phase.** A phase ends one time, so the entry exists one time. It has the counts of all proxy logs of the phase. No sweep and no later write is needed.

8. **The proxy mode of the launcher gets the proxy session.** Its handoff document has the field `session` with the server, the ID and the Ed25519 seed of the key. The mode sends the records with it. The server of the session must be the server of the assignment. A document with no session starts no job proxy.
9. **After a final refusal, only the server stays reachable.** The answers `invalid`, `conflict`, `not-found`, `wrong-session-kind`, `retired` and `grant-lost` of the runner protocol are final, and so is `claim-lost`, which comes when the phase ended. After each other answer the job proxy sends the batch again. After a final answer each request of a step gets 503, and the job log has one line with the code. A CONNECT to the server still passes, with no record on the server. Without that, a step could fill the log of the phase and keep the launcher from its report, and a phase that failed would look lost. The launcher and a step use the same job proxy, so a step can also connect to the server then. The server checks each such request as always.

## Contract

- `job.ProxyLog{Token int64, Owner, Session, RulesDigest string, OpenedAt, EndedAt time.Time, Counts jobproxy.RecordCounts, Log *LogRef}`. `Counts.Allowed` counts the parts `start`, and `Counts.Refused` the parts `refused`. `EndedAt` is the time that the phase ended. The audit entry of the phase counts a log only when it sets this time.
- `job.ProxyRecorder`, a NEW port that `*job.DurableRecorder` implements:
  - `OpenProxyLog(ctx, c PhaseClaim, o ProxyLogOpen{Session, RulesDigest}) error`. A second call with the same values changes nothing. Another session under the same token is `job.ErrConflict`.
  - `AppendProxyRecords(ctx, c PhaseClaim, a ProxyAppend{Session, Seq, Batch, MaxChunks, MaxBytes}) error`. The same `Seq` with the same content changes nothing. Other content is `job.ErrConflict`. A `Seq` that is not the next one is `job.ErrInvalid`. A batch above a limit is a `job.LogCapError`.
  - Both return `job.ErrClaimLost` when the claim is not live.
- `jobproxy.RecordBatch` has an unexported field. `jobproxy.NewRecordBatch(records []Record) (RecordBatch, error)` checks each record and returns `jobproxy.ErrRecord` with the index and the field, never the value. The types are in `pkg/jobproxy`, because the job proxy, the runner API and the job store all use them.
- `jobproxy.Record.Clean()` empties a method, a host or a path that a record must not hold. The job proxy calls it before it sends a record. So a hostile request of a step cannot make the server refuse a batch.
- `POST /runner/v1/proxy/session/records/{seq}` with `{"records": [...]}`, 1 to 1000 records and at most 1 MiB. A proxy log has at most 50,000 batches and 256 MiB, so a batch each second is possible for more than 13 hours. The answer is 204. A launcher session gets 403 `wrong-session-kind`. A refused batch gets an audit entry with the action `runner.proxy-records.refused` and a fixed reason.
- `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/proxy-records?phase=plan&after=<seq>&pageSize=<1 to 1000>`. The default page has 100 records. `after` and `seq` work as in the read of a job log. The answer is `{"proxied": bool, "rulesDigest": "...", "allowed": n, "refused": n, "records": [...], "last": n, "more": bool}`. Each record has `seq`, which counts the requests of the phase over its claims, `time`, `mode`, `method`, `host`, `path`, `rule`, `allowed`, `reason`, `status`, `bytes` and `ended`.
- Audit entry: action `runner:claim`, kind `change`, the reason `proxy-phase-ended`, the object of the unit, the job, and the changes `phase`, `allowed`, `refused`, `rulesDigest`, `sessions` and `lastSession`. The digest is the one of the last session.

## Structure

`jobproxy.RecordBatch` has an unexported field and one constructor, so a store or a handler cannot get a record that no check saw. The recorder accepts only a `RecordBatch`.

## Risks

- A record shows a path to a person who must not see it. The route needs the action of the job log.
- A step sends many requests to fill the store. The number of batches and the bytes of a proxy log have a limit.
- The write of each batch changes the row of the job, as a chunk of a step log does. The job proxy sends at most one batch each second, or when 1000 records wait.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| job proxy | A request reserves two places in the buffer before any work. | Stop the sink and fill the buffer. The next request gets 503 and reaches no host. |
| protocol | Only a proxy session can use the route. The claim comes from the session, never from the body. | A launcher session, a runner key and a proxy session of another claim. Each one is refused. |
| handler | Strict decode, size limit, record limit. | Unknown field, duplicate key, 1001 records, a body over the limit, bytes that are not UTF-8. |
| `NewRecordBatch` | An allowlist for each field. | A line break in the host, a query in the path, an unknown reason, an unknown part, a negative count, the zero time, a year above 9999. |
| recorder | Checks the session and the token of the proxy log. | A batch with the session of an earlier claim. |
| store | The fence, the live claim and the chunk number, in one transaction. | A batch after the end of the claim, a batch in another namespace, a chunk number again with other content. |
| storage | Seals each chunk with the item key of the log. | Read the blob: it holds no host and no path. |
| read route | `job:read` and `job:read-logs` on the unit at each call. The job must be of the namespace of the path. | A caller with only `job:read` gets 403. A caller with neither gets 404. A job of another namespace gets 404. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Time to send a record | 1 | s at most, when the server answers | each record |
| Barrier before a connection to the server | 5 | s at most | each CONNECT to the server |

## Threat model

| Boundary | STRIDE | Threat | Control | Test |
| --- | --- | --- | --- | --- |
| Step to job proxy | R | A step hides a request by a fast end of the phase. | The start record comes before the send, and the barrier comes before the end of the phase. | End the phase at once after a request. The record is stored. |
| Step to job proxy | D | A step fills the buffer so that its next requests have no record. | The job proxy refuses a request with no place for its record. | Fill the buffer. |
| Job proxy to server | T | A changed job proxy sends records for another job. | The server takes the claim from the session. | A session of another claim. |
| Job proxy to server | I | A record carries a secret in a field. | The allowlist of each field. No free text. | A header value in the reason. |
| Reader to server | I | A person reads the paths of a job with no right to its logs. | `job:read-logs` on the unit. | A caller with only `job:read`. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Open the proxy log | The store does not answer. | The open of the proxy session fails, and the claim ends as for a proxy that did not start. | No step ran. |
| Send a batch | The server does not answer. | The job proxy sends the same batch again with the same number. | The buffer keeps the records. |
| Send a batch | The server refuses the batch (400 or the limit of the log). | No retry of that batch. | The job proxy refuses each new request of a step. The job log has a line with `records-unavailable` and the code. The launcher can still report the end. |
| Send a batch | The phase ended (`claim-lost`). | None. | No line in the job log. The end of the last connection to the server has no record on the server. |
| A request | The buffer is full, or the session credential of the step is wrong. | The step can try again. | The request gets 503 or 407 and reaches no host. It has no record. |
| End of the phase | The job proxy stopped before it sent its records. | None. | The stored records and the audit entry have what the server got. The phase failed with `proxy-lost`. |
