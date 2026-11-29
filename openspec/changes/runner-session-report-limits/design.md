## Context

The launcher cuts step output at 65536 bytes. The server adapter reads a chunk against the job model bound of 1 MiB. A client that skips the launcher can send 16 times more. A refused exit report leaves no record. This change closes both gaps in the server adapter.

## Files

- pkg/runner/protocol/protocol.go (existing): add the constant `MaxSessionLogChunk = 64 << 10` beside `MaxLogChunksPerStep`.
- internal/api/runnerapi/session.go (existing): `readLogChunk` reads and compares against `protocol.MaxSessionLogChunk`. `stepEnd` calls the refusal recorder for each refused report, through a NEW helper `recordEndRefusal` for a refusal after the proof check and a NEW helper `recordUnverifiedEndRefusal` for a refusal before it.
- internal/api/runnerapi/session_hostile_test.go and internal/api/runnerapi/session_test.go (existing): the tests that use the job model bound use the protocol constant, and add the 65537-byte row and the exit report rows.
- pkg/job/artifact.go (existing): not changed. The job model keeps 1 MiB.
- internal/errcode: not changed.
- docs/reference/runner-api.md (existing): the chunk bound and the table of refusals.

## Decisions

1. **Keep 400 `invalid` for an oversize chunk.** `runner.limit` is the pool limit (409) and keeps that one meaning. The wire code `invalid` with the reason `chunk-too-large` is what the docs table and the audit entry already say. A new catalog code needs a client that reads it, and none does. Benchmark: AWS and Google APIs answer an oversize body with the one generic invalid-argument code and put the field and the limit in the message.
2. **The cap is 64 KiB at the adapter, and 1 MiB stays in the model.** No tag shipped, so no launcher in the field sends more (`git tag` lists nothing). The adapter bound is the protocol rule. The model bound is a second layer that does not rely on the adapter. Each layer stops an oversize chunk alone.
3. **One audit entry for each refused exit report.** The entry goes through the refusal recorder that the log refusal uses, with the action `runner.step.end-refused` (NEW constant beside `runner.log.refused`), and two forms. A refusal after the proof check has the claim, the job, the step and the reason. A refusal before the proof check (`checkSession` gets an error from the session lookup, which returns no session) has the unverified session ID, a reason from the fixed enum below and a mark that the subject is not verified. It has no claim and no job, and never the token or the proof.  The session ID passes the bounds check of `checkSession` (not empty, at most `maxSessionID` bytes) and the entry holds only its hash. The entry is in the installation scope, names no runner ID, and is written on its own 5 s context that the request cancel does not end. It carries the SHA-256 hash of the session ID (the first 16 hex digits, as the log record of the credentials route), not the raw ID, and the unverified mark. A denial limiter bounds the entries: the key is the client IP, the action, the reason and the scope, the same as for a refused handoff token, so any caller who sends a flood of lost-claim reports writes a bounded number of entries and the limiter writes one count entry for the rest. A report over the limit is still refused with 409 `claim-lost`. This is the pattern of `recordUnverifiedHandoffRefusal`, not the log record of the credentials route, because a refusal that reaches the server writes an audit entry. If the audit write fails, the refusal stands (fail closed). An entry that the limiter drops is counted, as for the chunk.
4. **Every refusal of the session lookup writes one unverified entry.** The reason is a fixed enum: `unknown-session` for runner.ErrNotFound, `claim-lost` for runner.ErrClaimLost, `retired` for runner.ErrRetired, and `unavailable` for any other error (the answer to the client stays what it is now, such as 503). The four reasons use the same entry shape, the same denial limiter and the same own 5 s context. A refusal stands over the limit and when the append fails. The client address in the entry passes `refusal.Clean` (CR and LF removed, length bound), so a hostile address cannot forge a line in the entry. This closes the class: after the change, no refusal of the session lookup on this route leaves no entry, so a later review does not need to widen the list. The refusals of the proof header, the session ID bounds and the proof signature stay as they are: they happen on a value that no session vouches for.
5. **The first exit code stays.** The model already refuses another code with `job.ErrConflict`. The adapter keeps the 409 `conflict` answer and adds the entry only.

## Threat model

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Runner session route | D | A client sends a huge log chunk to fill memory and the blob store. | boundary check | The adapter reads at most `protocol.MaxSessionLogChunk + 1` bytes and refuses a longer chunk. | Send 65537 bytes and see 400 `invalid` with the reason `chunk-too-large`. |
| Runner session route | D | The same. | limit | The reader stops at the bound plus one byte, so memory stays bounded. | Send a body of 8 MiB and see that the handler reads at most 65537 bytes. |
| Runner session route | D | The same. | model check | the job model bound in the recorder stays at 1 MiB, and does not rely on the adapter. | Call the recorder with a reserve of 1 MiB plus 1 byte and see `job.ErrInvalid`. |
| Runner session route | R | A refused exit report leaves no record. | audit | `recordEndRefusal` writes one entry for each refusal. | Report a second exit with another code and find one entry with the claim, the step and the reason. |
| Runner session route | T | A second exit report changes the stored code. | model check | `EndStepRecord` returns `job.ErrConflict`. | Report exit 0 then exit 1 and see 409 `conflict` and the code 0 stored. |
| Runner session route | E | An exit report under a lost claim. | authorize at point of use | The session check answers 409 `claim-lost`. | Send a report under a taken-over claim and under an expired lease. See 409 and one unverified entry with no claim, no job and no token text. Do the same for an unknown session, a retired runner and a failed lookup, and see one entry with its own reason. Send a flood of reports and see a bounded number of entries and 409 for each report. Remove the audit call and see the test fail. |

## Failure modes

- The audit write fails or the limiter drops the entry: the refusal answer is the same, and the existing counter of dropped denials goes up.
- A client that sent 1 MiB chunks gets 400 after the change. No tag shipped, so no installed client does.
