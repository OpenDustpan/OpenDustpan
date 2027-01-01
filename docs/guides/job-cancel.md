# Cancel a job and check the result

Use this procedure if you started a job on the wrong branch. A cancel request
can reach the runner after it changed resources. Check the final job state
before you start another job.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

## Check the job

You need `curl` and a [personal access token](access-tokens.md) with
`job:read` and `job:cancel` on the unit. Set `TOKEN` in your shell. Keep
the token out of your shell history.

Set `SERVER` to the server URL without a final slash. Set `NAMESPACE` and
`JOB_ID` to the namespace and job ID from the start response. Run these
commands in the same shell.

```sh
job_url="${SERVER}/api/dustpan/v1/namespaces/${NAMESPACE}/jobs/${JOB_ID}"
job_request() {
  printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- "$@"
}
job_request "$job_url"
```

Check the `id`, `unit` and `state` in the response. Stop if the job is for
a different unit or already ended.

## Request the cancel

Replace the example reason with the reason for your request. The server
records it in the audit log. Keep secrets out of the reason.

```sh
job_request -H 'Content-Type: application/json' \
  -d '{"reason":"wrong branch"}' "$job_url/cancel"
```

The server returns the job. A queued job, a job that waits for approval, or a
dispatched job with no runner claim goes to `canceled` at once. A running job
goes to `canceling` while the runner stops. A second request during
`canceling` has no effect.

A job that writes config values to git can wait in `dispatched` after its direct
push or its pull request or merge request began. A cancel then ends the job
`failed` at once, and `reason` tells you what to search for.

## Check the result

```sh
job_request "$job_url"
```

Read `state` in the response.

| State | What to do |
| --- | --- |
| `canceling` | Wait and read the job again. |
| `canceled` | The job stopped, and the server has no record of a step that changes resources. The runner sends these records. If the job was running, `reason` names the person who canceled it and the time. A canceled plan job can still show a plan. The server stores a plan only when it is complete. For a job that writes config values to git, read `cleanup` to see if its branch stays. |
| `succeeded` | The change finished before the runner saw the request. Check the result. |
| `failed` | A change began: a step that changes resources, a direct push, or the open of a pull request or merge request. Or the server has no record that shows that none began. A direct push does not count when `push.result` is `not-made`. Read `reason`. When the server does not know if a push or a request arrived, `reason` says so and tells you what to search for. Check the job logs and the resources before you retry. |
| `rejected` | A person closed the pull request or merge request, or merged it without the change of the job. The `reason` says which. |
| `awaiting-state` | The job already delivered its commit. If its pull request or merge request is not merged, you can send the cancel request again. Otherwise, wait for the state version and read the job again. |

### Read the result of a direct push

A job that writes config values directly to a branch can stop after its push
began. Read `push` in the response:

| `push.result` | State | What to do |
| --- | --- | --- |
| `not-made` | `canceled`, or `failed` when nobody canceled the job | The job made no commit. You can send the edit again. `push.reason` tells why. |
| `not-known` | `failed` or `expired` | The commit can be on the branch. Search the branch for the trailer that `push.reason` names before you send the edit again. |

The server says `not-made` only when it knows the answer to each call that it
made for the commit. These cases stay `not-known`, also when the branch has no
commit of the job:

- **The Git host gave no clear answer.** The commit can still arrive for up to
  30 minutes after the push began. The job ends before that, and the server does
  not look again.
- **The server stopped during the push.** After a crash or a restart, the server does
  not know what the earlier call did.
- **The search of the branch failed.** The server searches after each refusal. A
  search with an error or with too many commits proves nothing. An empty search
  proves nothing when the connection can no longer read the branch.

## What the job can still do

After the cancel request, the job starts no new step and gets no new
credential. The job token that a step already has can do three things only:

- Write state under the lock that the job took itself. Only a phase that
  passed the apply decision can do this. The state then contains the resources
  that the tool made before it stopped.
- Release this lock.
- Encrypt values for the stack of the job, while a step of the apply phase runs.
  The state of a Pulumi stack needs this.

An [access limit](state-write-gates.md) can refuse both. The state then misses the
resources of the last step, and the lock stays.

The server refuses each other request with the job token, for example a read, a
new lock or a request for another unit. A request that the job token does not
allow gets 403 or 404 and a denied audit entry. Some requests that conflict with
a lock, for example an unlock of a free workspace, get 409 or 423 and have no
entry.

The token ends when the job ends. It ends at the latest 12 minutes after the
cancel request: the longest grace period of a step (10 minutes) and the time for
the last report (2 minutes). If the clock of the server is more than one minute
behind the clock of its database, the server refuses the token until its clock
is less than one minute behind the time of the cancel. After the end, the server
refuses the state write and the lock stays. Read the logs of the job. Then
remove the lock with `tofu force-unlock LOCK_ID`.

The first apply of a workspace is a limit. OpenTofu reads the state again before
the first save of a workspace that has no state, and the server refuses this read
after the cancel. OpenTofu then writes the state to `errored.tfstate` in the work
directory of the runner. On Kubernetes, this directory goes away with the pod, so
the file can be lost. Check the resources of the first apply before you retry.

A `pulumi` command writes its state with the lease of its update, not with the
job token. The lease follows the job: it works until the job phase ends, at the latest
12 minutes after the cancel request. In this time the command can save its state
and complete its update. If the phase loses its claim, the server refuses the
lease with 401. If the claim still holds but the grace period has passed, the
server refuses the lease with 403. The audit log has a denied entry with the job,
the update and the request type. A refused renewal and a refused checkpoint
have separate entries. More refusals of the same type in the next minutes,
also of another job with the same creator, only add to the count of a later entry.
The update then stays open and keeps the stack locked, also after its lease
expires. Run `pulumi cancel` to end it.

For `pulumi stack import`, the server starts and ends the update itself.
If the job ends before the server can save the deployment, the server marks
the import as failed and releases the stack. The previous deployment stays.
If the job ends after the save but before the import can finish, the server
also marks the import as failed and releases the stack. The new deployment
stays. Run `pulumi stack export` to check the state before you try again.

The state of a stack holds its secrets encrypted. So the job token can still
encrypt values for the stack of the job, while a step of the apply phase runs and
at the latest 12 minutes after the cancel request. It never decrypts a value after
the cancel, and a plan phase encrypts nothing. Check the resources of the stack
before you retry.

The job token does not cancel an update after the cancel of the job, also not the
update of the job itself. A `pulumi` command that stops in the usual way ends its
update with the lease. If the command was killed, the update stays open. A person
then cancels it with `pulumi cancel` and their own access token.

The runner itself can still upload the plan of a step that made one before it
stopped. This plan starts nothing: a canceled job has no next step.

## If the request fails

| HTTP status | What to do |
| --- | --- |
| 400 | Send only the reason in the JSON body. Remove any `Idempotency-Key` header. |
| 403 | Ask the unit administrator for `job:cancel`. |
| 404 | Check the namespace and job ID. Ask the administrator to check your `job:read` grant. |
| 409 with `job.wrong-state` | Read the job again. You cannot cancel a job that ended, that pushed its commit directly to the branch, or whose pull request or merge request is merged. You can still cancel a job whose pull request or merge request is not merged. |

For a damaged job, see [Damaged jobs](jobs.md#damaged-jobs).
