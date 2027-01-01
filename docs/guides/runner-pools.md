# Runner pools

This guide shows how to make a runner pool, how to make a join token for a
runner, how to list the runners of a pool, and how to drain and retire a
runner. It also shows how to give a job required labels, how to find why a job
stays queued, and why the server refuses a TFE agent token.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A runner pool is a set of runners in one namespace. A runner joins a pool with
a join token. The server serves these routes only when the installation has a
public URL. The [runner API reference](../reference/runner-api.md) has the
fields and the limits.

Each job on the pool uses its own job token.
[Jobs and agents](../reference/code-rules.md#jobs-and-agents) lists what a job
token can do.

The examples use a personal token in `$TOKEN`, the host `dustpan.example.com` and
the namespace `acme`. The token needs these actions on the namespace:

- `namespace:read`
- `namespace:read-runners`
- `namespace:manage-runners`

## Make a pool

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools \
  -H @- \
  -d '{"name":"jobs","purpose":"jobs"}'
```

The answer is `201` with the pool. Use the pool `id` or its name in the next
commands. The purpose of a pool does not change after you make it.

A request with a field that is not valid gets `400` with the code
`runner.invalid`. The message names the field and the rule, for example
`runner request is not valid: lease: use 0, or 30000 to 600000 milliseconds.`
The message never repeats the value that you sent. These are the valid values:

| Field | Valid values |
| --- | --- |
| `name` | 1 to 63 lowercase letters, digits and `-`. It starts and ends with a letter or a digit. |
| `purpose` | `jobs` or `sweeps`. The field is required. |
| `lease` | 0, or 30000 to 600000 milliseconds. Zero takes 90000. |
| `concurrency` | 0, or 1 to 64. Zero takes 1. |
| `isolation` | A list of `kubernetes`, `firecracker`, `gvisor` or `process`. |
| `gitCredentials.mode` | `none`, `forge` or `custom`. For `forge`, see [Read the repository of the job with git](#read-the-repository-of-the-job-with-git). |
| `podCheck` | `designed` or `strict`. An empty value takes `designed`. The answer always shows the effective value. The setting has no effect on a job yet, because no user can start a job in the pod of an operation. See [the pod of an operation](runners.md#parts-that-the-cluster-adds). |

A step on a runner with the isolation `process` uses the network of the
machine. It can reach the services on localhost, the local network, and the
metadata service of a cloud machine, which can give it the cloud credentials of
the machine. List `process` only for tests and for a developer machine. On a
cloud machine, give the machine no cloud role. The isolation `gvisor` does not
by itself block the metadata service. The runner list shows `"network": "host"`
for a runner with the isolation `process`.

## List the pools

List the pools of the namespace with the CLI:

```sh
opendustpan runner pools list --namespace acme --server https://dustpan.example.com
```

The command prints one line for each pool, with the columns name, id, purpose,
concurrency and isolation separated by one tab, sorted by name. Add
`--output json` to print the server answer unchanged.

To list the pools with curl, use `GET` on the same path:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools \
  -H @-
```

## Make a join token

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools/jobs/join-tokens \
  -H @-
```

The answer is `201`. The field `token` holds the secret, and the field `command`
holds the command for the runner. The server shows the secret one time. A token
is good for one join and lives 1 hour by default. Replace `<name>` in the
command with the runner name. Give the token to the runner on standard input.

To list the tokens of a pool, use `GET` on the same path. The list has no
secret. To revoke a token that no runner used, send `POST` to
`/api/dustpan/v1/namespaces/acme/runner-pools/jobs/join-tokens/{id}/revoke`.

## List the runners of a pool

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools/jobs/runners \
  -H @-
```

The list holds the runners that are not retired. Each entry has the fields
`status`, `draining`, `network`, `keyIdentifier` and `labels`. The field `labels` holds the
labels that the runner sent when it joined, for example `{"gpu":"a100"}`.

## Drain a runner

Set `runner` to the `id` from the runner list. Drain and retire each return
`204` on success.

Cancel stops one job. The runner can still claim the next job.

A draining runner claims no new work. It keeps the work that it has.
To let a plan finish before you retire the runner, send the drain request.
A `204` response means the server accepted the request. Wait for the plan to finish and
for `dustpan-runner run` to exit before you send the retire request.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runners/$runner/drain" \
  -H @-
```

You can send a drain again after a lost answer. See
[Retry a change](#retry-a-change).

## Retire a runner

A retired runner authenticates nothing. The retire ends the claims of the
runner in the same transaction. List the runners of the pool again to
see that the runner ID is absent. The audit log keeps the retirement
record.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runners/$runner/retire" \
  -H @-
```

## Retry a change

A client can lose the answer to a request that changed data. To send the
request again safely, put the same `Idempotency-Key` header on the first request
and on the retry. Use a new random key for each change:

```sh
key=$(uuidgen)

printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools \
  -H @- \
  -H "Idempotency-Key: $key" \
  -d '{"name":"jobs","purpose":"jobs"}'
```

These requests take the header:

- make, change and delete a pool
- make and revoke a join token
- drain and retire a runner

For 24 hours, the same principal can send the same request to the same path
again. The change does not run a second time, and the answer is the first
success answer with the header `Idempotent-Replayed: true`. The server checks
access again before it answers. Without the header, each request runs
separately.

The server does not keep the secret of a join token. When you send the request
for a join token again, the answer is `409` with the code
`request.idempotency-key-replayed-secret`. The argument `objectID` holds the ID
of the token. If you did not get the secret, revoke that token and make another
one with a new key.

| Answer | Cause | What to do |
| --- | --- | --- |
| `400` | The key is not valid. A key has 1 to 255 printable ASCII characters. | Send a valid key. |
| `409` `request.idempotency-key-in-progress` | The first request still runs. | Send the request again later. |
| `409` `request.idempotency-key-lost` | The first request took more than 5 minutes and a retry took the key. | Send the request again later. |
| `409` `request.idempotency-key-replayed-secret` | The first request made a join token. | Revoke the token, or use it if you have its secret. |
| `422` | The key was used with another request. | Send a new key for a new request. |

## Start a job with required labels

The example uses the OpenTofu workspace `network` in `acme`. To start and read
the job, the token also needs `namespace:read` on `acme` and `unit:run-plan`,
`unit:define-steps` and `job:read` on `network`. The start needs
`unit:define-steps` because it specifies a code location.

A job can require runner labels. Only a runner of the pool that holds each
required label, with the same value, claims the job. A runner with more labels
also claims it. The server adds no label of its own: a job without the field
`requiredLabels` has no required labels.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST https://dustpan.example.com/api/dustpan/v1/namespaces/acme/jobs \
  -H @- \
  -d '{"unit":{"tool":"opentofu","name":"network"},"operation":"plan","pool":"jobs","location":{"repository":"acme/infra","ref":"main","directory":"net"},"requiredLabels":{"gpu":"a100"},"reason":"needs a GPU"}'
```

The answer is `201` with the job. The field `requiredLabels` of the job holds
`{"gpu":"a100"}`. The audit entry of the start lists the labels as
`gpu=a100`. The [jobs API reference](../reference/jobs-api.md) has the other
fields of the start.

These are the rules for the labels:

| Part | Valid values |
| --- | --- |
| Key | 1 to 63 bytes of lowercase letters, digits, `.`, `_` and `-`. It starts and ends with a letter or a digit. |
| Value | 1 to 63 bytes of letters, digits, `.`, `_` and `-`. |
| Count | At most 32 labels. |

A start that breaks a rule gets `400` with the code `job.invalid`. The message
does not repeat the value.

## Find why a job stays queued

A job stays queued when no runner of its pool holds each required label. Read
the job. Replace `{job}` with the `id` from the start response.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/jobs/{job} \
  -H @-
```

For a job that waits for a label, the answer has these fields:

```json
{
  "state": "dispatched",
  "requiredLabels": {"gpu": "a100"},
  "missingLabels": {"gpu": "a100"},
  "labelWait": {"state": "queued", "reason": "job stays queued; no runner reports labels gpu=a100"}
}
```

The field `missingLabels` holds each required label that no runner of the pool
reports. The job read shows `missingLabels` and `labelWait` only for a job in
the state `queued` or `dispatched`, and only when a label is missing. A job in
the state `dispatched` waits for the claim of a runner of its pool.

[List the runners of the pool](#list-the-runners-of-a-pool). Compare
`requiredLabels` with the `labels` of each runner. For example, if the job
requires `gpu=a100` and `zone=eu-1`, one runner must report both. If one
runner reports only `gpu=a100` and another reports only `zone=eu-1`, the job
still waits. In this case the response omits `missingLabels` and `labelWait`.

If no runner has all the labels, join a runner with all of `requiredLabels`.

1. Make a join token for the pool (see [Make a join token](#make-a-join-token)).
2. Join the runner with the token. The join request of the runner holds the
   field `labels`, for example `{"gpu":"a100"}`. The
   [runner API reference](../reference/runner-api.md) has the join request.

A runner that is online cannot join again with the same name. To change the
labels of a runner, retire it, then join it again with a new join token and
the new labels. When a runner with the labels polls, it claims the job.

## TFE agent tokens are refused

A runner of OpenDustpan joins a pool with a one-use join token. The server
makes no TFE agent token. A request to make one gets an error:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST https://dustpan.example.com/api/v2/agent-pools/{pool-id}/authentication-tokens \
  -H @- \
  -H "Content-Type: application/vnd.api+json" \
  -d '{"data":{"type":"authentication-tokens","attributes":{"description":"runner"}}}'
```

The answer is a JSON:API error document:

| Case | Status | Code |
| --- | --- | --- |
| No pool has the ID. | `404` | `runner.not-found` |
| The caller does not hold `namespace:manage-runners` on the namespace of the pool. | `403` | an access code |
| The caller holds `namespace:manage-runners`. | `403` | `runner.tfe-agent-token-refused` |

The `detail` of the refusal names the one command that helps, with the
namespace and the pool ID:

```text
TFE agent tokens are refused: a runner joins a pool with a one-use join token. To create a join token, send POST /api/dustpan/v1/namespaces/acme/runner-pools/{pool-id}/join-tokens
```

Send that request to make a join token (see
[Make a join token](#make-a-join-token)). The refusal writes one audit entry
with the outcome denied. No answer stores a token.

## Read the repository of the job with git

With the git credential mode `forge`, a tool step gets a token that reads the
repository of the code location of its job, and no other repository. This
release does not configure git in a step. Configure it in the image of the step:

1. Link the launcher binary as `git-credential-dustpan` in a directory of the
   `PATH`.
2. Set the helper, and send the path of the repository to it. Replace
   `github.com` with the host of your Git host, and with its port when the
   address has one:

```sh
git config --system credential.helper dustpan
git config --system credential.https://github.com.useHttpPath true
```

Without `useHttpPath`, git does not send the path, and the launcher refuses each
request. Set it for this host only, so that other credential helpers continue
to get the host alone.

A step that asks for another repository of the same host gets no credential.
The audit log of the namespace then holds an entry with the action
`source:fetch`, the outcome `denied` and one of these reasons:

| Reason | What to do |
| --- | --- |
| `git-other-repository` | The entry names the repository. To read more than the repository of the job, set `gitCredentials.mode` to `custom` and use your own helper. |
| `git-no-path` | Set `credential.https://<host>.useHttpPath` to `true` in the image. |
| `git-path-invalid` | Use an address such as `https://github.com/acme/infra.git`. A path that holds a token or the whole value of a run variable also gives this reason. The entry then names no repository. When a variable holds the full address, the entry can name its repository. |
| `git-more-refusals` | The step asked for more than 15 different repositories. The entry counts the other requests. |

The entries arrive at the end of the step. To read them, see
[the audit log](audit-log.md).

## Errors

A caller who cannot read the namespace gets `404`. A caller who can read the
namespace but lacks the action of the route gets `403`. A change writes one
audit entry. The [audit log guide](audit-log.md) shows how to read it.

The CLI refuses some input before it sends a request, for example a pool name
that is not valid. This is a usage error. It has no audit entry. The server
audits each call that reaches it.
