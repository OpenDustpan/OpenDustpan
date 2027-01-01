# Apply claims

This guide shows how two runner jobs register disjoint apply claims on one
workspace before the apply, and how to list the claims. An apply claim is
the reservation of the resource instances that one saved plan changes and
reads. The server accepts a second claim only when its address set shares
no address with each accepted claim.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

The examples use the host `dustpan.example.com` and these variables:

| Variable | Value |
| --- | --- |
| `$TOKEN` | The credential of the caller. A runner job sends its job token. The local wrapper sends an access token. |
| `$RELEASE` | The release of the caller, for example `0.4.0`. The server refuses a release that is newer than its own with the status 426. |
| `$WS` | The stable ID of the workspace: `data.id` in the answer of `GET /api/v2/organizations/{namespace}/workspaces/{name}`. |
| `$BASE` | The state version that the plan used: `data.id` in the answer of `GET /api/v2/workspaces/$WS/current-state-version`. |
| `$JOB` | The ID of the job that registers the claim. |

## Register a claim

A runner job registers its non-replace claim with its job token, and names
its own job in `jobID`. The server refuses a request with no job ID, with the
job ID of another job, or with the token of a job whose operation ended. A
token of another workspace answers 404, as a workspace that does not exist.
The server checks the credential before it reads the workspace, so a request
with no valid credential answers 401 whether the workspace exists or not.

Only a job with an apply phase registers a claim: a job of the operation
`apply` or `destroy`, or a `refresh` that is not a drift check. A job that only
plans, which includes a drift check, gets 403 with the text `the job has no apply phase`, and the audit log
gets a denied entry. Such a claim would block the applies of other jobs and
protect no apply.

| Route | Action | Object |
| --- | --- | --- |
| `POST /runner/v1/workspaces/{id}/claims` | `unit:claim-register` | The unit |
| `GET /runner/v1/workspaces/{id}/claims` | `unit:read` | The unit |
| `POST /runner/v1/workspaces/{id}/claims/{claimID}/renew` | `unit:claim-register` | The unit |

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Dustpan-Release: $RELEASE" \
  https://dustpan.example.com/runner/v1/workspaces/$WS/claims \
  -d '{"base":"'"$BASE"'","addresses":["aws_instance.a"],"jobID":"'"$JOB"'"}'
```

The answer holds the claim with state accepted, start time and principal:

```json
{
  "id": "clm-a1b2c3d4e5f6g7h8i9j0",
  "workspaceID": "ws-a1b2c3d4e5f6g7h8i9j0",
  "base": "sv-a1b2c3d4e5f6g7h8i9j0",
  "addresses": ["aws_instance.a"],
  "principal": "ada",
  "jobID": "job-a1b2c3d4e5f6g7h8i9j0",
  "state": "accepted",
  "startedAt": "2026-11-14T12:00:00Z"
}
```

The example shows the answer to a person. An answer to a job token never names a
person: `principal` is the ID of the job of the claim, or `another-principal` for a
claim with no job.

A claim of the local wrapper has no `jobID`. It has `leaseEndsAt` instead,
the time at which the claim ends if nobody renews it (see "Renew a claim").

A second job registers its disjoint claim through the same route. The
local wrapper registers with an access token and no job ID, and acts as
the person who signed in. It sends the access token in the header
`Authorization: token $TOKEN`, not `Authorization: Bearer $TOKEN`: the
server reads a bearer secret as a job token. The same job with the same base and the same
set gets the same claim ID with no second record.

A claim of a job is for the newest stored plan of the job. When the job plans
again, its old claim does not pass the apply: the server answers 409 with the
code `claim-required`. The job then registers a claim for its new plan. The
server ends the old claim in the same transaction and writes an audit entry with
the reason `claim ended: the job planned again`. When the server claims the whole
workspace for the plan that the old claim is for, the reason is
`claim ended: the server claimed the whole workspace for the job`.

If the job plans again while the server registers the claim, the server answers
503 and changes nothing. Send the same request again after the new plan is
stored.

## Strict claims

The server reads the stored plan of the job when it registers the claim. A
claim whose plan reads a data source is a strict claim: another apply can change
the thing that the data source reads, and the addresses do not show it. A strict
claim takes turns with every other claim of the workspace. The server accepts it
only when these conditions are true:

- No other claim of the workspace is accepted. While the strict claim is
  accepted, the server refuses every other claim.
- Its base is the current state version. The server refuses an older base with
  422 and the code `claim-stale-base`.

A claim whose plan the server cannot read is also a strict claim, with the case
`data-source-unproven`. The server writes the reason to its log. When the
database of the jobs does not answer, the server answers 503 and stores no claim.
Send the same request again. The local wrapper has no stored plan on the server, so
its claim has no case of its own, but it waits for a strict claim. A blocked job
does not start again by itself.

The job of a strict claim uploads its whole state. While the claim is live, the
server refuses every other state write. See
[Strict claims take turns](strict-case-takes-turns.md).

## The claim of an apply job

This server version refuses the start of each job that applies. The rules in this
section apply when that refusal ends.

When a runner takes the apply phase of a job, the server claims the whole
workspace for the job. The runner sends no request for it. The server makes the
claim in the same transaction that gives the phase to the runner, from the
stored plan of the job. The claim has the case `whole-workspace`, an empty
address set and the principal `@server`. An empty set with this case means every
address.

| Before the claim, the server finds | What it does |
| --- | --- |
| Another live claim on the workspace, also a claim of the local wrapper on other addresses | The job ends as `blocked`. The reason names the claim and its holder. |
| The lock of the workspace | The job ends as `blocked`. The reason names the holder of the lock. |
| A state version that is not the one that the plan read | The job goes back to `queued` and plans again. |
| None of these | The job runs with the claim. |

A claim of the local wrapper whose lease ended does not block the job. The server
ends it, with an audit entry, and goes on.

In the first three cases the runner gets no phase, so it calls no provider.

The base of the claim is the state version that the plan read. If the workspace
had no state, the claim has an empty `base` and the field `noState` with the
value `true`. If a first state version comes before the runner takes the phase,
the job plans again.

If another runner takes the phase again after the first runner stopped, the claim
stays or the server makes a new one for the same plan. If the runner registers a
claim for the same plan, it gets the claim of the whole workspace back. If a freeze
or a manual lock sends the job back to `queued`, the claim ends, so the job blocks no
other job while it waits.

The server stores each state that the job uploads under this claim as the job sent
it, with its outputs, data sources, replacements, deletes and changes of a provider.
The first state sets the lineage and the serial. Later writes can skip serials.
For example, serial 43 can follow serial 40. The server keeps both the bytes and
the serial when the client encrypted the state. A job cannot force a write.
The server refuses an upload in these cases:

- The claim ended.
- The lineage of the state is not the lineage of the workspace, or its serial is not
  higher than the current one.
- The current state version is not the base of the claim, and the same attempt of the
  job did not make it. This can occur after a person used the force-unlock during the
  apply.

The other checks of a state upload stay, for example the size limit.

After a restore of a portable backup, the server does not know whether the client
encrypted a state. The first claim of an apply reads the stored state to find out, and
the server keeps the answer.

If the storage does not answer, the job stays dispatched, and its `reason` says why it
waits. The server tries again after 30 seconds, then after 1, 2, 4 and 8 minutes. The
other jobs of the pool run during that time. When the storage hangs, each try can delay
the request of the runner for up to 10 seconds. After 6 failed tries, which take about 15
minutes, the job fails before a provider call: check the storage, the database and the
key service, and start a new job.

If the state is lost, damaged or sealed with another key, the job fails at the first try.
Restore the state or its key, and start a new job. If you cannot restore it, store a
changed state one time with OpenTofu on a computer, for example with an apply that adds
an output, and then start a new job. An apply with no change stores nothing. If the
runner ends its poll during the read, the phase waits for the next poll. If the server
finds that the client encrypted the state, the claim goes on, and the state follows the
rule above: the server stores its exact bytes and serial.

Applies on one workspace run one after the other for now, also when their plans
change different resources. This also holds between a job and the local wrapper: a
live claim of the wrapper on any address blocks the job, and the claim of the job
refuses each claim of the wrapper.

## Renew a claim

A claim of the local wrapper lives for a lease of 90 seconds from its start.
The wrapper renews the claim every 30 seconds, with its access token and the
claim ID from the register answer:

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Dustpan-Release: $RELEASE" \
  https://dustpan.example.com/runner/v1/workspaces/$WS/claims/$CLAIM/renew
```

The answer holds the claim with `leaseEndsAt` moved to 90 seconds after the
renewal, and `renewedAt`, the time of the last renewal. A renewal writes no
audit entry. The server checks the credential first, then the workspace
(404 for a missing workspace, 410 for a deleted workspace), then the action
`unit:claim-register` (404, the answer for a workspace that does not exist),
then the claim. It answers 404 for a claim that
does not exist on the workspace or that another person registered, and 409
with the code `claim-ended` for a claim that ended or whose lease passed. A
job token renews nothing and gets the answer for a claim that does not
exist. After a 409, register a new claim.

## List claims

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -s -H @- \
  -H "Dustpan-Release: $RELEASE" \
  https://dustpan.example.com/runner/v1/workspaces/$WS/claims
```

The answer holds each claim with its state, base, address set, principal,
job ID, start time, end time, lease end and renewal time, oldest first. The
state is `accepted`, `ended` or `refused`. A refused claim also holds the
fields `blockerID`, the ID of the accepted claim that blocks it, and
`overlapAddress`, the first address that both claims name. When the two claims
take turns, it holds `refusalCase` in place of the address. A claim of a job
holds `planID`, the stored plan that the claim is for. A strict claim holds
`strictCase`, the reason why it takes turns. A claim of a plan that found no state
holds `noState`. A caller who lacks
`job:read` on the workspace gets 404 from this list while the workspace has a
refused claim. See [Refused claims](refused-claims.md).

```json
{
  "claims": [
    {
      "id": "clm-a1b2c3d4e5f6g7h8i9j0",
      "workspaceID": "ws-a1b2c3d4e5f6g7h8i9j0",
      "base": "sv-a1b2c3d4e5f6g7h8i9j0",
      "addresses": ["aws_instance.a"],
      "principal": "ada",
      "jobID": "job-a1b2c3d4e5f6g7h8i9j0",
      "planID": "pln-a1b2c3d4e5f6g7h8i9j0",
      "state": "accepted",
      "startedAt": "2026-11-14T12:00:00Z"
    }
  ]
}
```

## Refusals

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Claim base is touched by a later version on an address of the claim. | Server answers 422 with the code `claim-stale-base` and the touching version. A version touches an address when its claim-bound upload changed the address. Only a version after the base counts. That is a version other than the base that was not finalized before the base. The server orders the versions of a workspace by their finalize time, not by their serial. A forced upload and the restore of an older version commit a lower serial. A restore counts the current state version of each workspace as a touch of every address. So a claim on a base before the restore gets this answer. Plan again from the current state version, then register a new claim. | `tofu plan` |
| Claim overlaps an accepted claim. | Server answers 409 with the code `claim-overlap` and the blocking claim ID in the message. For a runner job, the server stores a refused claim with the fields `blockerID` and `overlapAddress`, and moves the job to `blocked`. A blocked job does not register again: start a new job after the blocking claim ends. For a claim of the local wrapper, the server stores no claim. Wait for the blocking claim to end, plan again, then register a new claim. See [Refused claims](refused-claims.md). | `GET /runner/v1/workspaces/{id}/claims` |
| Claim takes turns with an accepted claim. | One of the two claims is a strict claim. Server answers 409 with the code `claim-overlap`, the blocking claim ID and the case in the message. The refused claim of a job has the field `refusalCase`. Wait for the blocking claim to end, then start a new job. See [Refused claims](refused-claims.md). | `GET /runner/v1/workspaces/{id}/claims` |
| Registration repeats a field or changes its capitalization. | Server answers 400, stores no claim and writes a denied audit entry with the reason `invalid-body`. Send each field one time, with these exact names: `base`, `addresses`, `jobID`, `trigger` and `replace` (a boolean, `true` for a plan with a replace action). The server also refuses a field that it does not know. | `GET /runner/v1/workspaces/{id}/claims` |
| Claim holds a replace action. | Server answers 409 with the code `claim.closure-unproven` and stores no claim. Registration cannot yet read the stored plans to prove that the replacement is independent. Waiting for other claims to end does not clear this refusal. Do not clear the replacement flag or proceed without an accepted claim. | `GET /runner/v1/workspaces/{id}/claims` |
| Principal lacks unit:claim-register on the workspace, or unit:read for the list. | Server answers 404, as for a workspace that does not exist: a 403 would tell a caller that the workspace exists. Check the workspace ID, ask a namespace administrator for the grant, then register again. | `GET /api/server/principals/{}/grants` |
| The job of the token has no apply phase. | Server answers 403 with the text `the job has no apply phase`, stores no claim and writes a denied audit entry. Start a job of the operation `apply`, then register the claim with the token of that job. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| A restore ended the job of the claim, or the restored backup does not hold that job. | Server answers 409 with the code `claim-lost`, stores no claim and writes a denied audit entry with the reason `restored` or `job-gone`. Do not register again with this job. Examine the resources of the workspace, then start a new job. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| Claim holds an empty resource set. | Server answers 422 and changes nothing. Plan with at least one non-replace resource change, then register again. | `tofu plan` |
| Claim holds more than 10,000 addresses, an address longer than 256 characters, or an address with a control, format or bidirectional character. | Server answers 422, stores no claim and writes a denied audit entry with the reason `invalid-claim`. Send a smaller address set of plain addresses, then register again. | `tofu plan` |
| Claim names a missing, deleted or locked workspace or an unknown base. | Server answers 404 for a missing workspace, 410 for a deleted workspace and 422 for a locked workspace or an unknown base version. A caller without the right on the workspace gets 404 for a deleted workspace too. Use the current workspace and base, then register again. | `GET /runner/v1/workspaces/{id}/claims` |

A job token that the server refuses on a claims route also writes an audit
entry. The server answers 401 and writes a denied entry with the action
`runner.claim.token-refused` in the installation scope. The entry holds the
reason `job-token-ended` (the token is unknown, expired, ended, or taken over by
another claim) or `job-token-invalid` (the value is not a job token) and the
client address. It holds no token text. For each client network and reason, the
server writes one entry in a time window and counts the others, so a flood of
forged tokens cannot fill the audit log.

Each accepted claim and each refused claim writes one audit entry, in the same
transaction that stores the claim. The server keeps the claims in its database, so a restart
does not lose them. A claim of a runner job ends, with an end time, in the
same transaction that moves its job to a terminal state, whichever path ends
the job, and each end writes an audit entry by the server with the job ID. A
claim of a runner job also ends when the current phase of its job holds no
live claim of its runner, and the job did not end: for example, the runner
process stopped, the runner lease expired, or the runner gave the job back.
The expiry run reads each job that holds an accepted claim, at most 200 jobs
of a namespace in one run, and ends the claims of such a job with the reason
`claim ended: the durable claim of the job ended` in the audit entry. A claim
of a job that the server cannot read in a run stays, and the next run reads
the job again. A claim of the local wrapper has no job, so no job end ends it: it ends when its
lease passes. The server runs the expiry every 30 seconds, ends at most 500
claims in one run, and writes an audit entry by the server for each claim that
it ends, so a claim that nobody renewed ends between 90 and 120 seconds after
its last renewal. A claim that ended no longer blocks an overlapping claim. A
backup does not hold claims, and a restore leaves them empty.
