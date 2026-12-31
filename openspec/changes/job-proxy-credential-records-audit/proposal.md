---
version: 7
---

Issue: #4094. Roadmap: `docs/roadmap.md:393` (the job proxy).

## Why

**Persona: developer.** A developer runs a job of a unit with proxy rules. The job proxy refuses a request, or the job calls a host that nobody expected. The developer wants to see each request of the job after the job ended. The record path has shipped. The developer also needs the proxy to authenticate to a service without giving the job the credential.

The user path this change must make work:

1. **CLI.** Run a job of a unit with proxy rules and read the job log. It shows each refused request (shipped).
2. **API.** Read the records of a phase with the NEW route `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/proxy-records`.
3. **API.** Read the audit entry of the phase with `GET /api/audit/entries`. It holds the counts of allowed and refused requests and the digest of the proxy rules.
4. **Docs page.** Read NEW `docs/guides/job-proxy-records.md`.
5. **E2e.** Run a job through the real job proxy binary, read its records and its audit entry.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The caller does not hold `job:read-logs` on the unit | 403 with the name of the action | `GET /api/dustpan/v1/me/access` |
| The caller does not hold `job:read` on the unit | 404, as for a job that does not exist | none: the answer does not say that the job exists |
| The job ran with no job proxy | 200 with an empty list and `proxied: false` | none |
| The records are older than the retention period of job logs | 410 with the end of the retention period | none: the audit entry stays |

## What Changes

- NEW route of the runner protocol `POST /runner/v1/proxy/session/records/{seq}`. Only a proxy session can use it.
- The job proxy sends its records in batches. It writes the record of an allowed request before it sends the request to the host, and completes it when the request ends. A reader sees one record for each request.
- A connection to the OpenDustpan server starts a send of the waiting records. The connection does not wait for it.
- A phase gets a new kind of job log, the proxy log. It uses the chunks, the item key and the retention period of the job logs.
- One audit entry for each phase with a job proxy, in the transaction that ends the phase.
- NEW route `GET .../jobs/{job_id}/proxy-records`.

- Restore the credential path of #4094 from 8e4836437. First refuse an unbound reference before proxy handoff, assignment or upstream reveal. Later deliver credentials from attached profiles to the proxy alone and verify the whole path with a real job.

Out of scope:

- The redaction of a proxy log. A record holds no header, no body and no query value.
- The console.

Live delivery depends on the attachment, pin and session work in `open-profiles-in-runner-jobs`. `job-proxy-sandbox-isolation` and this change edit different parts of the coordinator.

## Usability

Where the path still costs the person time or surprises them:

- A request that is open when its phase ends has a record with no end. The answer shows it with `end: "not-recorded"`, and the docs page calls it "end not recorded".
- A record that the job proxy made just before the end of the phase can be missing, if the server did not take it in time.
- The records show the path of a request. A person who can read them can read each path that the job used. For this reason the route needs `job:read-logs`, as the job log does.

## Record implementation baseline (before the record changes)

- `pkg/launcher/proxy/record.go:76` has the record of a request. `pkg/launcher/proxy/record.go:104` has a buffer of 10,000 records, and the job proxy refuses a new request when it is full.
- `pkg/launcher/proxy/inject.go` strips the headers of the job and adds a credential. `internal/runnerproxysvc/proxy.go:334` and `:410` set `Credentials: nil`, so no rule with a credential passes.
- `pkg/jobproxy/match.go` matches a request against the operation of the phase. A rule with only the operation `apply` allows nothing in a plan. The requirement of the earlier version of this change for a write block in a plan is met.
- `internal/api/runnerapi/proxyroutes.go:55` has a route that only a proxy session can use, and `sessionKindOf` refuses the other kind.
- `pkg/job/recorder.go:490` stores one chunk of a job log: it seals the chunk with an item key, and the store counts it.
- `internal/api/jobs/routes.go:150` has the route of the job log with `job:read` and `job:read-logs`.

## ADR check

- ADR 330 decision 5 and ADR 353 require proxy-only exports. ADR 484 (owner) changes ADR 451 decision 1 and extends decisions 2 to 4. Use the live proxy claim for `outputs/opendustpan` inside one namespace. Recheck each open under ADR 203 decision 4 and ADR 273 decision 5 as amended by ADRs 451 and 484. Share only the source version pin with the launcher. Keep the route disabled until the consumer and tests in section 5 exist and pass.


- **ADR 330** (owner). Current rule: this ADR, with ADR 353 and ADR 430.
  - Decision 10: "The job proxy writes one record for each request: the job, the phase, the unit, the operation, the mode, the method, the host, the path when it is canonical, the proxy rule, the decision, a fixed reason, the status, the bytes and the time. A record never holds a header, a body, a query value, a credential or the error text of a library. The records of a phase are a new kind of job log, under the retention of job logs, and are sealed with an item key. The audit log gets one entry for each phase, with the counts of allowed and denied requests and the digest of the proxy rule set. If the job proxy cannot send its records, it refuses new requests when its buffer of 10,000 records is full. No request passes without a record." This change builds it. The start and the end of one request are two writes of its one record: the read route and the job log show one record.
  - Decision 12: "`GET .../jobs/{id}/proxy-records`. The runner protocol gets the proxy session paths under `/runner/v1`."
  - Decision 7.5: "It never follows a redirect." Decision 7.6: "On a match, it breaks the stream." The earlier version of this change said that the proxy checks each redirect host, redacts a match and refuses a body over 1 MiB. Those requirements are removed. Main does what the ADR says.
- The spec `openspec/specs/job-proxy-session/spec.md` says: "A proxy session SHALL authenticate nothing after its claim is no longer live". This change keeps that rule: no record is accepted after the end of the claim.
- **ADR 72, ADR 322.** No tag shipped, so the baseline of each dialect changes in place, and no compatibility code is added.

## Open questions

none

Questions considered and answered:

- What happens to a record that the job proxy makes after the phase ended? The session is no longer valid, so the server refuses it. The launcher ends the phase over a new connection, and that connection starts a send of the waiting records, so the case is small for a step that does not aim at it. A step can cause it on purpose with a request just before its end, because the connection does not wait for the send. The coordinator logs the number of lost records. ADR 330 gives one stop only, the full buffer.
- Can the launcher end the phase over a connection that was open before? No, the launcher sends the end of a phase on a new connection, and that connection starts the send.
- Who counts the requests for the audit entry? The server, from the records that it stored. A count that the job proxy sends could differ from the records.
- Can a step fill the log with records? The proxy log has its own limits (`protocol.MaxProxyRecordBatches`, `protocol.MaxProxyRecordBytes`). At the limit the server refuses the next batch for good, and the job proxy refuses each new request at once. ADR 330 asks for this.
- Which action reads the records? `job:read-logs`, because the ADR calls the records a kind of job log.
