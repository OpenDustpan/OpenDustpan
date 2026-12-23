# Refused claims

A refused claim is an apply claim that the server did not accept. The server
refuses a claim of a runner job when the claim overlaps an accepted claim on
the same workspace. The job moves to the state `blocked`. A blocked job ends
without a provider call, and it does not start again.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

This page explains the refusal. For the rules of the claims, read
[Apply claims](claims.md).

The examples use the host `dustpan.example.com` and these variables:

| Variable | Value |
| --- | --- |
| `$TOKEN` | An access token of the person who reads the refusal. It needs `unit:read` on the workspace to read the claim list, and `job:read` on the workspace to read the refused claim and the blocked job. |
| `$NS` | The name of the namespace. |
| `$RELEASE` | The release of the caller, for example `0.4.0`. The server refuses a release that is newer than its own with the status 426. |
| `$WS` | The stable ID of the workspace: `data.id` in the answer of `GET /api/v2/organizations/{namespace}/workspaces/{name}`. |
| `$JOB` | The ID of the blocked job. |

## What the refusal is

Two runner jobs apply to one workspace. The first job holds an accepted claim
on the addresses that it changes. The second job registers a claim that names
one of the same addresses. The server does these steps:

1. It stores the second claim with the state `refused`, in the same step as
   the refusal. The claim holds the ID of the accepted claim that blocks it, in
   the field `blockerID`. It holds the first address that both claims name, in
   the field `overlapAddress`.
2. It answers the register call with 409 and the code `claim-overlap`.
3. It moves the second job to the state `blocked`. The reason of the job names
   the blocking claim and the address.

A refused claim has no lease. It does not block a later claim. The server
writes two audit entries for a refusal. The first is the entry of the refused
claim: it holds both claim IDs, the job ID and the overlapping address. The
second is the entry of the job transition to `blocked`: its reason holds a
short form of the address, cut at 64 characters. A claim with an address of more
than 256 characters, or with a control or format character, is not a refusal:
the server answers 422 and stores no claim.

## What the runner sees

The register call answers 409. The body holds the code and a message:

```json
{
  "code": "claim-overlap",
  "message": "claim overlaps an accepted claim: blocked by clm-a1b2c3d4e5f6g7h8i9j0 at aws_instance.a"
}
```

The body names the blocking claim and the address only in the message text.
The fields `blockerID` and `overlapAddress` are on the refused claim. Read them
with the steps in the next section.

The runner ends that job as blocked, calls no provider for it, and keeps
polling for the next job. A retry of the
register call that came before the server stored the refusal, for example
after a 503 answer, gets the same 409 with the same blocking claim ID.

## Find the blocker

Read the blocked job. The state is `blocked`, and the reason names the
blocking claim and the address:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/$NS/jobs/$JOB
```

The answer holds the job document. The field `state` is `blocked`. The field
`reason` has this form:

```text
claim clm-a1b2c3d4e5f6g7h8i9j0 overlaps aws_instance.a
```

Read the claim list of the workspace to see the refused claim itself:

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -s -H @- \
  -H "Dustpan-Release: $RELEASE" \
  https://dustpan.example.com/runner/v1/workspaces/$WS/claims
```

The refused claim has the state `refused`, the field `jobID` of the blocked
job, and the fields `blockerID` and `overlapAddress`. The list also shows the
accepted claim with the ID that `blockerID` names. Its state is `accepted`
while it runs, and `ended` after it ends.

A caller who has `unit:read` on the workspace but lacks `job:read` gets 404
from the claim list while the workspace has a refused claim. The list answers
as for a workspace that does not exist. Ask a namespace administrator for the
`job:read` grant on the workspace.

## Retry with the job token

A blocked job does not register claims again. A second register call with the
job token of the blocked job gets 401. The job token is not live after the
refusal.

Do not retry the register call with that job token. Read the blocker with the
steps above, then continue with the next section.

## What to do

1. Read the blocking claim ID and the address from the job reason or from the
   claim list.
2. Wait until the blocking claim ends. A claim of a runner job ends when its job
   ends, or within 30 seconds after the claim of its runner on the job ends
   (for example, the runner stops and its lease expires). The claim list shows the state `ended` and the field `endedAt` for the
   blocking claim.
3. Start a new job for the workspace. A blocked job does not come back, so the
   new job gets a new job ID and registers its own claims.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  https://dustpan.example.com/api/dustpan/v1/namespaces/$NS/jobs \
  -d '{"unit":{"tool":"opentofu","name":"network"},"operation":"plan","location":{"repository":"acme/infra","ref":"main"}}'
```

The start answers 201 with the new job. This version starts plan jobs only.

## Claims of an OpenTofu apply

An apply of an OpenTofu workspace needs an accepted claim. Without one, the
server answers 409 with the code `claim-required`, and the apply does not
start. A Pulumi job needs no claim.
