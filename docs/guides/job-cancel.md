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

## Check the result

```sh
job_request "$job_url"
```

Read `state` in the response.

| State | What to do |
| --- | --- |
| `canceling` | Wait and read the job again. |
| `canceled` | The job stopped. No further cancel request is necessary. |
| `succeeded` | The last phase finished before the runner saw the request. Check the result. |
| `failed` | Check the job logs and the resources before you retry. |
| `rejected` | A person closed the pull request or merge request, or merged it without the change of the job. The `reason` says which. |
| `awaiting-state` | The job already delivered its commit. If its pull request or merge request is not merged, you can send the cancel request again. Otherwise, wait for the state version and read the job again. |

## If the request fails

| HTTP status | What to do |
| --- | --- |
| 400 | Send only the reason in the JSON body. Remove any `Idempotency-Key` header. |
| 403 | Ask the unit administrator for `job:cancel`. |
| 404 | Check the namespace and job ID. Ask the administrator to check your `job:read` grant. |
| 409 with `job.wrong-state` | Read the job again. You cannot cancel a job that ended, that pushed its commit directly to the branch, or whose pull request or merge request is merged. You can still cancel a job whose pull request or merge request is not merged. |

For a damaged job, see [Damaged jobs](jobs.md#damaged-jobs).
