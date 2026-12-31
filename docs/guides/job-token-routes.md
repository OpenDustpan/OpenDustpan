# Routes of a job token

This guide lists the routes that a job token can call. Read it when a step or a
hook of a job calls the server, or when the server answers this error:

```text
a job token cannot use the route GET /api/v2/state-versions. Do this outside the job with your own access token. docs/guides/job-token-routes.md lists the routes of a job token.
```

A job token is the credential that a job gets for its run. A step of a plan runs
code of the unit before a person approves the change, and this code can use the
token. So the token opens only the routes that a run needs.

A route on this page gives no right. The server also checks the actions of the
[token limit](../reference/code-rules.md), the unit of the job and the grants of the
person who started the job.

## If your hook needs another route

Use a [personal or service token](access-tokens.md) with the smallest role that
works. Do not give this token to a plan of a change that nobody has read.

To manage OpenDustpan from a job, for example to change a setting or a grant, use an
access token that has its own grants. A job token never gets these routes.

A job token cannot restore an older version of the state.

## Read the job

A hook can read the job that it runs in:

```sh
curl --fail -H "Authorization: Bearer $JOB_TOKEN" \
  "$SERVER/api/dustpan/v1/namespaces/acme/jobs/$JOB_ID"
```

The field `tokenLimit` lists the actions of the current phase. An approval keeps
its `machine` flag. The gate omits `machineIds` and `machineEligibility`. The document has no
login, no approver group, no comment, no reason and nothing of a write-back. It also has no `proxyRecords`,
and its `refusals` are always an empty list, because a refusal names another runner. A
person who reads the same job sees them. The server answers 404 for each other job. A job that is `canceling` cannot
read itself.

## The list

### Start of the CLIs

| Route | Use |
| --- | --- |
| `GET /api/capabilities` | Reads what the server supports. |
| `GET /api/v2/ping` | Checks the TFE-compatible API. |
| `GET /.well-known/terraform.json` | Finds the APIs of the server. |
| `GET /api/user` | Reads the name of the job and its organization. |
| `GET /api/user/organizations/default` | Reads the organization of the job. |
| `GET /api/v2/organizations/{organization}/entitlement-set` | Reads what the organization of the job can use. |
| `GET /api/dustpan/v1/capabilities` | Reads what the server supports. |
| `GET /api/dustpan/v1/openapi.json` | Reads the description of the API. |

### Pulumi

| Route | Use |
| --- | --- |
| `GET /api/stacks/{namespace}/{project}/{stack}` | Reads the stack. |
| `GET /api/stacks/{namespace}/{project}/{stack}/export` | Reads the state. |
| `GET /api/stacks/{namespace}/{project}/{stack}/update/{update}` | Reads the progress of an update. |
| `POST /api/stacks/{namespace}/{project}/{stack}/encrypt` | Encrypts a value. Needs the apply decision. |
| `POST /api/stacks/{namespace}/{project}/{stack}/batch-encrypt` | Encrypts values. Needs the apply decision. |
| `POST /api/stacks/{namespace}/{project}/{stack}/decrypt` | Decrypts a value. |
| `POST /api/stacks/{namespace}/{project}/{stack}/batch-decrypt` | Decrypts values. |
| `POST /api/stacks/{namespace}/{project}/{stack}/decrypt/log-decryption` | Records a decryption. |
| `POST /api/stacks/{namespace}/{project}/{stack}/decrypt/log-batch-decryption` | Records decryptions. |
| `POST /api/stacks/{namespace}/{project}/{stack}/import` | Writes a state. Needs the apply decision. |
| `POST /api/stacks/{namespace}/{project}/{stack}/preview` | Creates a preview. |
| `POST /api/stacks/{namespace}/{project}/{stack}/update` | Creates an update. Needs the apply decision. |
| `POST /api/stacks/{namespace}/{project}/{stack}/refresh` | Creates a refresh. Needs the apply decision. |
| `POST /api/stacks/{namespace}/{project}/{stack}/destroy` | Creates a destroy. Needs the apply decision. |
| `POST /api/stacks/{namespace}/{project}/{stack}/update/{update}` | Starts the update. |
| `POST /api/stacks/{namespace}/{project}/{stack}/update/{update}/cancel` | Cancels the update. |
| `POST /api/stacks/{namespace}/{project}/{stack}/update/{update}/complete` | Ends the update. |
| `POST /api/stacks/{namespace}/{project}/{stack}/update/{update}/events/batch` | Sends the events of the update. |
| `POST /api/stacks/{namespace}/{project}/{stack}/update/{update}/renew_lease` | Renews the lease of the update. |
| `PATCH /api/stacks/{namespace}/{project}/{stack}/update/{update}/checkpoint` | Writes the state of the update. |
| `PATCH /api/stacks/{namespace}/{project}/{stack}/update/{update}/checkpointdelta` | Writes a change of the state of the update. |
| `PATCH /api/stacks/{namespace}/{project}/{stack}/update/{update}/checkpointverbatim` | Writes the state of the update without a change of its bytes. |
| `PATCH /api/stacks/{namespace}/{project}/{stack}/update/{update}/journalentries` | Writes journal entries of the update. |

### OpenTofu with a `cloud` block

| Route | Use |
| --- | --- |
| `GET /api/v2/organizations/{organization}/workspaces/{workspace}` | Reads the workspace by its name. |
| `GET /api/v2/workspaces/{id}` | Reads the workspace by its ID. |
| `GET /api/v2/workspaces/{id}/current-state-version` | Reads the current state version. |
| `GET /api/v2/workspaces/{id}/current-state-version-outputs` | Reads the current outputs. |
| `GET /api/v2/state-versions/{state_version_id}` | Reads a state version. |
| `GET /api/v2/state-versions/{state_version_id}/download` | Downloads a state. |
| `GET /api/v2/state-version-outputs/{output_id}` | Reads one output. |
| `POST /api/v2/workspaces/{id}/actions/lock` | Locks the workspace. |
| `POST /api/v2/workspaces/{id}/actions/unlock` | Releases the lock of the job. |
| `POST /api/v2/workspaces/{id}/state-versions` | Creates a state version. Needs the apply decision. |
| `PUT /api/v2/state-uploads/{id}/{token}` | Uploads the state. |
| `PUT /api/v2/json-state-uploads/{id}/{token}` | Uploads the JSON form of the state. |

### OpenTofu with an `http` backend

| Route | Use |
| --- | --- |
| `GET /tofu/state/{namespace}/{workspace}` | Reads the state. |
| `POST /tofu/state/{namespace}/{workspace}` | Writes the state. Needs the apply decision. |
| `LOCK /tofu/state/{namespace}/{workspace}` | Locks the workspace. |
| `UNLOCK /tofu/state/{namespace}/{workspace}` | Releases the lock of the job. |

### The job

| Route | Use |
| --- | --- |
| `GET /runner/v1/workspaces/{id}/claims` | Lists the claims. |
| `POST /runner/v1/workspaces/{id}/claims` | Registers the apply claim of the job. |
| `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/outputs` | Reads the outputs that a unit shares. |
| `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` | Reads the job of the token, and no other job. |

## What the server does on another route

- It answers 403 with the code `access.denied`.
- It writes an audit entry with the action `caller:use-route` and the outcome
  `denied`. The entry is in the log of the namespace of the job. Its reason names the
  route. The server can join equal refusals of one minute into one entry.
