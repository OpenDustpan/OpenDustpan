# Refused apply claims and blocked jobs

This guide shows what the server does when a runner job registers an apply
claim that overlaps an accepted claim on the same workspace. The server
refuses the claim, names the blocking claim and the overlapping address,
stores the refusal as a claim in state `refused`, and moves the job to the
state `blocked`. The job makes no apply and calls no provider.

The examples use the host `dustpan.example.com` and these variables:

| Variable | Value |
| --- | --- |
| `$TOKEN` | The access token of the developer, for the job read and the claim list. |
| `$JOB_TOKEN` | The job token of the phase of job C, for the claim register. |
| `$NAMESPACE` | The name of the namespace. |
| `$WS` | The stable ID of the workspace. |
| `$BASE` | The state version that the plan of job C used. |
| `$JOB` | The ID of job C. |
| `$RELEASE` | The release of the caller, for example `0.4.0`. |

## The refusal

Job A holds an accepted claim on `aws_instance.a` and applies. Job C runs a
plan on the same workspace and registers its claim with the job token of its
phase:

```sh
curl -s -X POST -H "Authorization: Bearer $JOB_TOKEN" \
  -H "Dustpan-Release: $RELEASE" \
  https://dustpan.example.com/runner/v1/workspaces/$WS/claims \
  -d '{"base":"'"$BASE"'","addresses":["aws_instance.a"],"jobID":"'"$JOB"'"}'
```

The server answers 409 with the code `claim-overlap`:

```json
{
  "code": "claim-overlap",
  "message": "claim overlaps an accepted claim: blocked by clm-a1b2c3d4e5f6g7h8i9j0 at aws_instance.a"
}
```

The message names the blocking claim ID and the address that both claims
hold. The server stores one claim with state `refused`, `blockerID` set to the
blocking claim ID and `overlapAddress` set to the address. The claim list gives
these two values. The job read gives the blocking claim ID and the address in its
`reason`.

A blocked job's token is not live. A second register with the job token of job
C gets 401 and writes no second claim. The 409 answer comes back only for a
retry after a 503 answer that came before the refusal committed. The person
reads the refusal from the job read or the claim list, not from a second
register. A register with an access token and no job
ID never stores a claim: it gets the 409 and no record, because the refusal
is the record of a job. See [Apply claims](claims.md) for the register route
and its other refusals.

## The blocked job

The server moves job C to the state `blocked` in the same call. Read the job:

```sh
curl -s -H "Authorization: token $TOKEN" \
  https://dustpan.example.com/api/dustpan/v1/namespaces/$NAMESPACE/jobs/$JOB
```

The answer holds the state and the reason:

```json
{
  "id": "job-c1d2e3f4g5h6i7j8k9l0",
  "state": "blocked",
  "reason": "claim clm-a1b2c3d4e5f6g7h8i9j0 overlaps aws_instance.a"
}
```

A blocked job is terminal. It applies nothing, starts no provider, and does
not retry. The block stays after the blocking claim ends: the server does not
move a blocked job back to the queue. To apply the change, start a new job
after the blocking claim ended.

List the claims of the workspace to see both records:

```sh
curl -s -H "Authorization: token $TOKEN" \
  -H "Dustpan-Release: $RELEASE" \
  https://dustpan.example.com/runner/v1/workspaces/$WS/claims
```

The answer holds the accepted claim of job A and the refused claim of job C:

```json
{
  "claims": [
    {
      "id": "clm-a1b2c3d4e5f6g7h8i9j0",
      "addresses": ["aws_instance.a"],
      "jobID": "job-a1b2c3d4e5f6g7h8i9j0",
      "state": "accepted",
      "startedAt": "2026-11-14T12:00:00Z"
    },
    {
      "id": "clm-c1d2e3f4g5h6i7j8k9l0",
      "addresses": ["aws_instance.a"],
      "jobID": "job-c1d2e3f4g5h6i7j8k9l0",
      "state": "refused",
      "blockerID": "clm-a1b2c3d4e5f6g7h8i9j0",
      "overlapAddress": "aws_instance.a",
      "startedAt": "2026-11-14T12:01:00Z"
    }
  ]
}
```

The list of a workspace with a refused claim needs `job:read` on the unit as
well as `unit:read`. A caller with `unit:read` and without `job:read` gets the
404 answer of a workspace that does not exist, with no claim content.

## The audit entry

The refused claim writes one audit entry in the transaction that stores it.
The entry names the workspace, job C and the blocking claim, and its reason is
`claim clm-c1d2e3f4g5h6i7j8k9l0 refused: overlaps claim clm-a1b2c3d4e5f6g7h8i9j0`.
The overlapping address is in the change `overlapAddress` of the entry, not
in the reason, because an address can be longer than a reason.
The entry holds IDs and names, never a token.

## The next step

The blocking claim ends when job A ends, or when its lease passes if it is a
claim of the local wrapper. Wait for the end, then plan again from the current
state version and start a new plan job. The job read of job C stays `blocked`,
so it cannot apply the new plan.

The routes and their actions:

| Route | Action | Object |
| --- | --- | --- |
| `POST /runner/v1/workspaces/{id}/claims` | `unit:claim-register` | The unit |
| `GET /runner/v1/workspaces/{id}/claims` | `unit:read`, and `job:read` when the list holds a refused claim | The unit |
| `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` | `job:read` | The unit of the job |

## Refusals

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The claim overlaps an accepted claim. | Server answers 409 with the code `claim-overlap` and the blocking claim ID at the overlapping address. It stores a refused claim and the job ends blocked. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |
| The job is blocked and the person applies the old plan. | The plan belongs to a blocked job. Start a new plan job from the current state version, then register the new claim. | `POST /api/dustpan/v1/namespaces/{namespace}/jobs` |
| The caller lacks `job:read` on the unit. | The job read answers 404, as for an unknown job, and the claim list answers 404 with no claim content. Ask a namespace administrator for the grant, then read again. | `GET /api/dustpan/v1/me/grants` |
| The caller lacks `unit:claim-register` on the unit. | The register answers 404, as for a workspace that does not exist. Check the workspace ID, ask a namespace administrator for the grant, then register again. | `GET /api/dustpan/v1/me/grants` |
| The base of the claim is stale. | Server answers 422 with the code `claim-stale-base` and names the version that touched the address. Plan again from the current state version, then register a new claim. | `tofu plan` |
