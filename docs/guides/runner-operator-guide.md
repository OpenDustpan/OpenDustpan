# Operate a runner in a jobs pool

Use a server with a public HTTPS URL and a runner that implements the
[runner protocol](../reference/runner-api.md#the-runner-protocol). This example
uses one runner and one OpenTofu plan in the namespace `acme`.

On the runner host, use a private directory outside the repository. Set the
shell variable `api` to the namespace URL, for example
`https://dustpan.example.com/api/dustpan/v1/namespaces/acme`. Use a file
creation mask of `077`. Have your credential manager put one HTTP header in
`access.header` with mode `0600`. Use the header name `Authorization`, the
scheme `Bearer` and your access token. Keep tracing off. Never put a token in
a URL, a command argument or shell history.

You need `namespace:read` on the namespace. Use `namespace:manage-runners` for
each change to a pool, token or runner and `namespace:read-runners` for lists.

## Create the pool

Choose the namespace before you create the pool. Check that the name `ci`
is free there. The answer gives the pool `id`.

```sh
curl -q -fsS -H @access.header -d '{"name":"ci","purpose":"jobs"}' "$api/runner-pools"
```

## Issue a token and start the runner

Use a fresh file for the response. It contains a secret that the server
shows only once. The default lifetime is one hour.

```sh
curl -q -fsS -H @access.header -X POST -o join.json "$api/runner-pools/ci/join-tokens"
```

Start your coordinator with the exact public server URL, the pool ID from
`pool` in `join.json` and a unique runner name. Use its secret input to
read only the `token` field from the file. For a coordinator that reads
standard input, pipe the output of `jq -er .token join.json` directly to
that input. Never run the extraction by itself. Do not execute the response
as a script.

The coordinator makes a key pair and sends the token, public key and signed
proof in the body of `POST /runner/v1/join`. The join token grants `runner:join`.
The runner signs subsequent polls with its key, which has `runner:claim`.
Keep the operator access token separate. Delete the response file after
the join. Keep the runner key private.

## Check the namespace and the runner

```sh
curl -q -fsS -H @access.header "$api/runner-pools"
```

```sh
curl -q -fsS -H @access.header "$api/runner-pools/ci/runners"
```

Match the pool ID in both lists. Find your runner by name and set the
shell variable `runner` to its `id`. Check that its status is `online`.

## Watch claims and logs

Use the ID of a [plan job](runner-pools.md#start-a-job-with-required-labels)
in this pool as the variable `job`. Select `ci` when you start the job.
Omit `requiredLabels` unless the runner has all the labels in the request.
You need `job:read` on the workspace and also `job:read-logs` for the log.

```sh
curl -q -fsS -H @access.header "$api/jobs/$job"
```

Compare `poolID` with the pool ID in the namespace. Under `phases`, check
`claims` for the plan. This number counts attempts. It does not show how
many claims are active. After the phase starts, read its log.

```sh
curl -q -fsS -H @access.header "$api/jobs/$job/logs/plan"
```

### Check the code of a plan

For a [job on a Git commit](jobs.md#start-a-job-on-one-commit), read
`location.revision` in the job. The runner uses that commit even if someone
pushed to the branch while the job waited. If the job failed before the
first step, repeat the first command in [Watch claims and logs](#watch-claims-and-logs).
Read the `reason` field of the job. The step can have no log.

A backup does not include the source snapshot. If the reason says that
the source of the job is no longer on the server, start a new plan.
To use the same code, give the old `location.revision` as `revision` in
the new request. Check the commit in the answer before you continue.

## Read a claim that the server gave back

When a runner polls and the server cannot read the job, the namespace of the
job, the gates of its unit, the classification of its starter or the profile
revision of its commands, or cannot write the claim, the server gives the
phase back. The phase stays unclaimed, and a later poll tries again. The poll
goes on to the next phase in the queue. It answers with the error when it finds
no phase that can run. A failure of the queue itself ends the poll with an error.

When the server cannot read the gates of the unit of a `dispatched` job, the job
also waits, and shows the wait reason `gates-unread`. The first wait is 1 second.
Each later wait is about twice as long, up to 1 minute. No runner gets the phase in
this time. The first wait writes one audit entry in the namespace, with the outcome
`denied` and the action `runner:claim`. The job runs after the server can read the
gates again, or expires at its dispatch timeout.

One poll tries at most 64 phases. When it holds two or more phases that it cannot
run and 5 seconds passed, it tries no further phase. The queue goes by age, so 64
such phases at its head keep each later phase of the pool waiting until the
server can read them again or their jobs end. With a slow store, a smaller
number of such phases, two or more, has the same effect. The entries below name
the jobs.

The server writes one audit entry for each job, cause and minute. The entry has
the outcome `denied`, the action `runner:claim` and the scope `@server`. Its
object and `jobID` are the job. Its `code` change is `job-unread`,
`fence-unread`, `gates-unread`, `revision-unread`, `starter-unread` or `job-unwritten`. Its `count`
change is the number of give-backs that the entry stands for. The next entry of the job and the cause
carries the count of the polls that wrote no entry. When an entry fails to
append, the server keeps its count for the next entry. When the server stops
with a signal, it writes the counts that it still holds. Read the entries with
`GET /api/audit/entries` on the scope `@server`, and look for the code and the
job. Many entries of one cause show that a store does not answer: check the
database, then poll again.

## Drain before retirement

```sh
curl -q -fsS -H @access.header -X POST "$api/runners/$runner/drain"
```

List the runners again. Check for `draining: true`. The runner takes no new
claims. It can finish its current work. Read the job again and wait for
`finishedAt` on the plan phase. Check the coordinator for other active
claims. The runner list alone cannot tell you when the last claim ends.

Retire the runner only when it holds no claims. **Retirement is final.**
It ends any remaining claims and invalidates the key.

```sh
curl -q -fsS -H @access.header -X POST "$api/runners/$runner/retire"
```

List the runners again. The retired runner no longer appears.

## Recover from a failure

The commands use curl's `-f` option. For a failed management request, replace
`-fsS` with `-sS` to read the error body. Keep the token response in its private file.
Use the namespace URL as the base for the management paths below.

| Symptom | Action |
| --- | --- |
| Join returns `token-expired` (401). | Discard the expired token. Repeat `POST /runner-pools/ci/join-tokens` and join with the new token. |
| Join returns `token-used` (401). | A join used the token or an operator revoked it. Check `GET /runner-pools/ci/runners` before you issue a new token with `POST /runner-pools/ci/join-tokens`. |
| A pool or runner lookup returns `runner.not-found` (404). | Check the namespace and ID with `GET /runner-pools`. Then check `GET /runner-pools/ci/runners`. |
| A poll returns `retired` (403). | Stop the old coordinator. Check retirement with `GET /runner-pools/ci/runners`. Join a new runner with a fresh token. |
| No runner claims the job. | Use `GET /runner-pools` in the job namespace. If the ID differs, select the pool in that namespace for the next job and join a runner there. If it matches, check [required labels](runner-pools.md#find-why-a-job-stays-queued). |

To revoke an unused token, set `token_id` to its `id` from the issue
response, never its secret. Then repeat the issue step if necessary.

```sh
curl -q -fsS -H @access.header -X POST "$api/runner-pools/ci/join-tokens/$token_id/revoke"
```
