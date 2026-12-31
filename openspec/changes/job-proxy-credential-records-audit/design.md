## Context

The job proxy makes a record for each request and gives it to `proxy.Records`. In the coordinator the sink is the blocked log of the job, which writes a line only for a refused request. This change adds a sink that sends each record to the server.

## Decisions

1. **The proxy log is a part of the phase, not a step.** `job.Phase` gets `ProxyLogs []ProxyLog`, one for each claim that opened a proxy session. A step record is not used: the rule for a lost claim (`job.AfterLostClaim`) reads the step records to decide if a phase can run again, and a proxy log must not change that.
2. **The bytes use the store of the job logs.** A proxy log has a `job.LogRef`. Its chunks go through the same reserve, seal and confirm as a chunk of a step log, with a row in `job_logs`. So the retention, the artifact sweep, the backup and the item keys work with no second path. The `step` of the row is empty, which no step name can be. Two things differ from a step log. A proxy log has no hash of the whole log, because its phase can end with no live claim. The seal of each chunk still binds the chunk to its place, and the job counts the chunks. A person cannot replace text in a proxy log, because the server writes it from checked fields.
3. **The server writes the stored bytes.** The body of a batch is a JSON list of records. The handler decodes the fields that it knows, refuses a record that does not have each of them, checks each field, and stores its own encoding, one JSON object on each line. The bytes of the job proxy are never stored.
4. **One record for each request, in at most two writes.** A record has an `id` that counts up in one job proxy. The job proxy writes the record of an allowed request two times: the start, before it connects to the host, and the end. A refused request has one write. The field `part` of a write is `start`, `end` or `refused`. The API and the job log show one record for each request, never a write. A record that got no end shows this: its field `end` is `not-recorded`.
5. **One queue for each sink.** The job log and the server each have their own queue of 10,000 records. A server that does not answer does not hold back the lines of the job log. A record keeps its place in a queue until the sink took it, and a request starts only with room in both queues.
6. **No wait before the server.** The only stop is a full buffer of 10,000 records, as ADR 330 says. A CONNECT to the host of the server starts a send of the records at once. The CONNECT does not wait for it. When such a CONNECT also started the last batch, the send starts at most 250 ms after that batch, so that a step that opens many connections does not fill the log of the phase with small batches. So a server that is slow to take records does not hold back the state or the end of a phase. The launcher ends a phase on a new connection, so the end of a phase starts such a send too. The server can still miss a record that the job proxy made just before the end of the phase. The record is then lost, and the job proxy writes the number of lost records to the log of the coordinator. A step can cause this on purpose, because it can choose the time of its last request. So a person cannot read the proxy log as proof that a phase sent no other request. To close this gap, the server must take a last batch for a short time after the end of the phase, or must know that records are missing. That is a new decision, and this change does not make it.
7. **One audit entry in the transaction that ends the phase.** A phase ends one time, so the entry exists one time. It has the counts of all proxy logs of the phase. No sweep and no later write is needed.

8. **The proxy mode of the launcher gets the proxy session.** Its handoff document has the field `session` with the server, the ID and the Ed25519 seed of the key. The mode sends the records with it. The server of the session must be the server of the assignment. A document with no session starts no job proxy.
9. **A final refusal stops each new request.** The answers of the runner protocol that a later try cannot change are final (for example `invalid`, `conflict`, `not-found`, `retired`, `key-expired` and `version-unsupported`), and so is `claim-lost`, which comes when the phase ended. After each other answer the job proxy sends the batch again. After a final answer no record can reach the server, so each new request gets 503, also one to the server, and the job log has one line with the code. So a step that fills the log of the phase can stop the report of the end of its phase. ADR 330 asks for this stop. A change of that sentence is a new decision, and this change does not make it.
10. **Connections to the server have their own slots.** A connection to a host of the rules cannot take the slot of a connection to the server. A step can still connect to the server itself, and so use all of these slots while it runs. The launcher tries the end of a phase again after a refusal. When one side of a tunnel ended, the other side ends after 10 seconds with no byte. So the slots of tunnels that a step leaves behind become free after its processes end.

## Contract

- `job.ProxyLog{Token int64, Owner, Session, RulesDigest string, OpenedAt, EndedAt time.Time, Counts proxyrecord.RecordCounts, Log *LogRef}`. `Counts.Allowed` counts the parts `start`, and `Counts.Refused` the parts `refused`. `EndedAt` is the time that the phase ended. The audit entry of the phase counts a log only when it sets this time.
- `job.ProxyRecorder`, a NEW port that `*job.DurableRecorder` implements:
  - `OpenProxyLog(ctx, c PhaseClaim, o ProxyLogOpen{Session, RulesDigest}) error`. A second call with the same values changes nothing. Another session under the same token is `job.ErrConflict`.
  - `AppendProxyRecords(ctx, c PhaseClaim, a ProxyAppend{Session, Seq, Batch, MaxChunks, MaxBytes}) error`. The same `Seq` with the same content changes nothing. Other content is `job.ErrConflict`. A `Seq` that is not the next one is `job.ErrInvalid`. A batch above a limit is a `job.LogCapError`.
  - Both return `job.ErrClaimLost` when the claim is not live.
- `proxyrecord.RecordBatch` has an unexported field. `proxyrecord.NewRecordBatch(records []Record) (RecordBatch, error)` checks each record and returns `proxyrecord.ErrRecord` with the index and the field, never the value. The types are in `pkg/jobproxy/proxyrecord`, because the job proxy, the runner API and the job store all use them.
- `proxyrecord.Record.Clean()` empties a method, a host or a path that a record must not hold. The job proxy calls it before it sends a record. So a hostile request of a step cannot make the server refuse a batch.
- `POST /runner/v1/proxy/session/records/{seq}` with `{"records": [...]}`, 1 to 1000 records and at most 1 MiB. A proxy log has at most 50,000 batches and 256 MiB, so one batch each second is possible for more than 13 hours, and four small batches each second for more than 3 hours. Full batches have no wait between them, so a step that sends requests all the time can reach the limit of 256 MiB in minutes. The answer is 204. A launcher session gets 403 `wrong-session-kind`. A refused batch gets an audit entry with the action `runner.proxy-records.refused` and a fixed reason.
- `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/proxy-records?phase=plan&after=<seq>&limit=<1 to 1000>`. The default page has 100 records. `after` and `seq` work as in the read of a job log. The answer is `{"proxied": bool, "rulesDigest": "...", "allowed": n, "refused": n, "records": [...], "last": n, "more": bool}`. Each record has `seq`, which counts the requests of the phase over its claims, `time`, `mode`, `method`, `host`, `path`, `rule`, `allowed`, `reason`, `status`, `bytes` and `end`. `end` is `recorded`, `not-recorded` or `not-read`. Without `recorded`, `status` and `bytes` are absent. `not-read` says that the read stopped its search 50,000 lines after the page. A read has the time limit of a log stream. At this limit, and when the server stops, the answer is 503 `job.records-read-stopped`.
- Audit entry: action `runner:claim`, kind `change`, the reason `proxy-phase-ended`, the object of the unit, the job, and the changes `phase`, `allowed`, `refused`, `rulesDigest`, `sessions` and `lastSession`. The digest is the one of the last session.

## Structure

`proxyrecord.RecordBatch` has an unexported field and one constructor, so a store or a handler cannot get a record that no check saw. The recorder accepts only a `RecordBatch`.

## Risks

- A record shows a path to a person who must not see it. The route needs the action of the job log.
- A step sends many requests to fill the store. The number of batches and the bytes of a proxy log have a limit.
- The write of each batch changes the row of the job, as a chunk of a step log does. The job proxy sends at most one batch each second, or when 1000 records wait.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| job proxy | A request reserves two places in the buffer before any work. | Stop the sink and fill the buffer. The next request gets 503 and reaches no host. |
| protocol | Only a proxy session can use the route. The claim comes from the session, never from the body. | A launcher session, a runner key and a proxy session of another claim. Each one is refused. |
| handler | Decode into the known fields only, size limit, record limit. | An unknown field that holds a secret (dropped, never stored or logged), each field missing, a field name in another letter case, duplicate key, 1001 records, a body over the limit, bytes that are not UTF-8. |
| `NewRecordBatch` | An allowlist for each field. | A line break in the host, a query in the path, an unknown reason, an unknown part, a negative count, the zero time, a year above 9999. |
| recorder | Checks the session and the token of the proxy log. | A batch with the session of an earlier claim. |
| store | The fence, the live claim and the chunk number, in one transaction. | A batch after the end of the claim, a batch in another namespace, a chunk number again with other content. |
| storage | Seals each chunk with the item key of the log. | Read the blob: it holds no host and no path. |
| read route | `job:read` and `job:read-logs` on the unit at each call. The job must be of the namespace of the path. | A caller with only `job:read` gets 403. A caller with neither gets 404. A job of another namespace gets 404. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Time to send a record | 1 | s at most, when the server answers | each record |
| Wait for the records before a connection to the server | 0 | s | each CONNECT to the server |
| Longest flush at the end of the job proxy | 30 | s | each sink of the records. A batch that is on its way at that time can take 10 more seconds |

## Threat model

| Boundary | STRIDE | Threat | Control | Test |
| --- | --- | --- | --- | --- |
| Step to job proxy | R | A step hides a request by a fast end of the phase. | The start is in the buffer before the request leaves, and the end of the phase starts a send. The send can lose the race with the end of the phase, and a step can cause that on purpose: decision 6. The coordinator logs the number of lost records. | End the phase at once after a request. The connection starts the send at once. |
| Step to job proxy | D | A step fills the buffer so that its next requests have no record. | The job proxy refuses a request with no place for its record. | Fill the buffer. |
| Job proxy to server | T | A changed job proxy sends records for another job. | The server takes the claim from the session. | A session of another claim. |
| Job proxy to server | I | A record carries a secret in a field. | The allowlist of each field. No free text. | A header value in the reason. |
| Reader to server | I | A person reads the paths of a job with no right to its logs. | `job:read-logs` on the unit. | A caller with only `job:read`. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Open the proxy log | The store does not answer. | The open of the proxy session fails, and the claim ends as for a proxy that did not start. | No step ran. |
| Send a batch | The server does not answer. | The job proxy sends the same batch again with the same number. | The buffer keeps the records. |
| Send a batch | The server refuses the batch (400 or the limit of the log). | No retry of that batch. | The job proxy refuses each new request. The job log has a line with `records-unavailable` and the code. |
| Send a batch | The phase ended (`claim-lost`). | None. | No line in the job log. The end of the last connection to the server has no record on the server. |
| A request | The buffer is full, or the session credential of the step is wrong. | The step can try again. | The request gets 503 or 407 and reaches no host. It has no record. |
| End of the phase | The job proxy stopped before it sent its records. | None. | The stored records and the audit entry have what the server got. The phase failed with `proxy-lost`. |
| End of the phase | The server did not take the last records before the claim ended. | None. | The stored records and the audit entry have what the server got. The log of the coordinator has the number of lost records. |

## Credential path for #4094

The record work in #5584 linked #4096 in error. Keep its record design and
tests. Restore the delivery goal of 8e4836437 under ADR 330 decisions 5 and
7. Filter by operation, never follow redirects and break the response stream
on a match. The old method heuristic, redirect walk and fixed body limit
do not apply. This work changes neither queue shutdown (#6509) nor full
buffer policy (#6365).

### Agent decisions for the first slice

- Check the same parsed rule snapshot after isolation at handoff, assignment
  and pool credential retrieval. Recheck on each call because rules can
  change. This adds reads at handoff but avoids issuing a token for a known
  failure. A rule for another operation still belongs to the assignment.
  A concurrent change after the read can still invalidate a later step.
  Session exchange consumes its token before assignment. Refusal there
  returns no assignment and opens no proxy log. It cannot undo that exchange.
- Match exact names and types from ConsumerJobProxy only. Refuse ambiguous
  bindings instead of choosing by attachment order. Check declarations
  without evaluating values. Production has no authorized pinned profile
  input yet, so its set is empty. A declaration alone can never authorize
  delivery. The pool credential is separate and cannot satisfy a rule.
- Keep the existing 422 rules-not-renderable response and denial reason.
  Internally retain jobproxy.ErrCredential. One answer hides which name,
  type or attachment failed. The guide tells operators how to check the
  fields without logging names. This follows the fail-closed option in
  [Envoy credential injection](https://www.envoyproxy.io/docs/envoy/latest/configuration/http/http_filters/credential_injector_filter)
  and the [OWASP logging guidance](https://cheatsheetseries.owasp.org/cheatsheets/Logging_Cheat_Sheet.html#data-to-exclude).

### Profile reads through a proxy session

ADR 484 changes the source of the job in ADR 451. The authenticated
proxy session supplies the claim. The checker derives the job and
namespace from live records and checks each read under ADR 273.
The launcher and proxy share an atomic record of the first state
version ID by job attempt and source ID. A concurrent reader must use
the recorded version or refuse. The record holds no authority or values.
Keep the route disabled until the real consumer passes the isolation,
authorization and version checks in section 5 of the tasks.
