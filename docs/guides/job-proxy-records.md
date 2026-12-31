# Read the requests of a job through the job proxy

This guide shows how to read which requests the steps of a job sent through the
job proxy, and which of them the proxy refused.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

**Status of this version.** The server stores and shows the records of a job
proxy, but no runner starts a job proxy yet. Until then, the answer for each job
has `"proxied": false`. See
[Know what the job proxy does while a job runs](job-proxy-runtime.md).

You need `job:read` and `job:read-logs` on the stack or workspace of the job. A
path of a request can show the names of your resources, so the records have the
same permission as the job log. The records also name the proxy rule of each
request. A person can see this name here without the permission to read the
rules.

The examples use these values:

- `$TOKEN` is a personal access token. A person makes it with the steps in
  [Access tokens](access-tokens.md).
- `$SERVER` is the address of your OpenDustpan server, for example
  `https://dustpan.example.com`.
- `<job_id>` is the ID of the job.

## Read the records of a phase

The `phase` is `plan`, `apply` or `deliver`.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/jobs/<job_id>/proxy-records?phase=plan"
```

The answer has one record for each request, in the order of the requests:

```json
{
  "proxied": true,
  "rulesDigest": "sha256:9f2c...",
  "allowed": 1,
  "refused": 1,
  "records": [
    {"seq": 1, "time": "2026-12-22T10:00:00Z", "mode": "inspect", "method": "GET",
     "host": "api.example.com", "path": "/v1/items", "rule": "items", "allowed": true,
     "reason": "", "end": "recorded", "status": 200, "bytes": 512},
    {"seq": 2, "time": "2026-12-22T10:00:01Z", "mode": "", "method": "CONNECT",
     "host": "other.example.com", "path": "", "rule": "", "allowed": false,
     "reason": "no-rule-host", "end": "recorded", "status": 403, "bytes": 0}
  ],
  "last": 2,
  "more": false,
  "completeness": {"state": "complete", "missing": 0}
}
```

- `proxied` is `false` when no job proxy ran for the phase, or when the phase did
  not start yet. That is not the same
  as a job proxy that got no request: then `proxied` is `true` and `records` is
  empty.
- `allowed` and `refused` count the requests of the whole phase, not of the page.
  While the phase runs, they can be behind the records for a moment.
- `reason` tells why the proxy refused or ended a request. See
  [Read the blocked line](job-proxy-runtime.md#read-the-blocked-line).
- `end` is `not-recorded` for an allowed request whose end the server did not
  get. The request can still run, or the phase ended first. The record then has
  no `status` and no `bytes`.
- `end` is `not-read` for an allowed request whose end is more than about 50,000
  lines after the page. The server stops the search there. It can have the end.

A record never holds a header, a body, a query value or a credential that the
proxy added. It holds the whole path. If a path has a secret, for example the URL
of a webhook, the record shows the secret to each person who can read the job log.
The redaction of a job log does not change the records. Replace such a secret with
a new one.

## See if records are missing

`completeness` says if the server has each record of the phase. The job shows the
same value as `proxyRecords` in each phase with a job proxy.

| `state` | What it means |
| --- | --- |
| `complete` | Each job proxy of the phase said that it sent all its records. |
| `not-complete` | The connection records are not complete, or a runner that ran a step opened no log for them. `missing` is the number of missing records, or `null` when it is not known. |
| `pending` | The phase runs, or it ended less than about 30 seconds ago. The job proxy can still send records. |

When a job proxy closes with one or more missing records, the coordinator of
the runner writes the error line `the records of the job proxy are not
complete` with the operation and the number. The runner operator reads this
line.

After the end of a phase, the server takes the last records for 30 seconds. It
takes them only from the job proxy that ended the phase, and only for requests
that started before the end. The audit log has one entry with the reason
`proxy-records-late` for each of these batches.

If the clock of a runner is ahead of the clock of the database, the time of a
last request can be after the end of the phase. The server then refuses its
record, and the job can show `not-complete` with 1 missing.

## Read the next page

A page has 100 records. The query value `limit` changes that, up to 1000. When
`more` is `true`, send the `last` value as `after`:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/jobs/<job_id>/proxy-records?phase=plan&after=2"
```

You can read the records while the phase runs. Read again with the same `after`
value to get the new ones. That read does not show the end of a request that you
have already. To get an end that came later, read the page of the request again.

Each read starts at the first record of the phase, so a later page of a long log
takes more time. A read that takes more than 10 minutes gets 503 with the code
`job.records-read-stopped`. The records far into a very long log can then be out
of reach. The audit entry of the phase still has the counts.

## What the records do not have

The records come from the proxy, and they can miss requests when the runner or its
machine dies. They also do not have:

- A request that got 503 because the buffer of the proxy was full, and a
  connection that did not send the session credential of its claim. They reach no
  host.
- A request whose record did not reach the server in 30 seconds after the end of
  the phase. The state is then `not-complete`.
- After the server refused the records for good, for example because the log of
  the phase is full, each request of a step to another host gets 503 and has no
  record. The job log has the line
  `blocked by the job proxy: - -: records-unavailable: <code>`.
- A connection to the OpenDustpan server that opened when the proxy could not
  keep its record. The proxy lets it through, so that the job can save its state
  and report its end. Only the exact host and port of the configured server for
  the active phase go on, with the checked destination pinned, TLS verification
  and the normal authorization of the server. Each other host and each other
  port gets 503, and after the end of the phase no connection goes on. The state
  is then `not-complete`, and `missing` counts the connection. A CONNECT proxy
  cannot check HTTP paths inside the TLS tunnel. A shared endpoint that can
  forward arbitrary traffic needs a dedicated destination before this exception
  is safe.

## How long the records stay

The records are a part of the job logs, and the server keeps them for the same
time. After that time the answer is 410 with the code `job.log-gone`.

The audit log keeps the counts for longer. When a phase with a job proxy ends,
the server writes one entry with the reason `proxy-phase-ended`. The entry has the
phase, the numbers of allowed and refused requests, and the digest of the rules.
When records are missing at that time, it also has their number in `missing`.
