## Design

### When

The launcher reports a late result only when a step with `changesResources` began. It marks the
begin before it calls the server, because the server can record the begin while its answer gets
lost. A new launcher on the same work directory reads the local state of the steps. A state that
it cannot read counts as begun.

### What

The result comes from the local state of the steps, in order:

| State of a step | Result |
| --- | --- |
| Each step ended with the exit code 0, or with another code and `allowFailure` | succeeded |
| No state | failed: `step <name> did not run: the claim is lost` |
| Not ended, or not readable | failed: `step <name> has no known end: the claim is lost` |
| Another exit code than 0, and the claim was lost when the step ended | failed: `step <name>: the claim is lost`, also with `allowFailure` |
| A log that is not complete | does not change the result |

A failed sandbox always gives a failed result.

### How

The launcher first ends each step and each loop of the session. A process that lives after the kill signal
gives a failed result. Then it sends the finish. A call
waits for at most 30 seconds. The wait between two calls doubles, from 1 second to 30 seconds. A
call with no answer, a 429 and each 5xx get another try. A longer `Retry-After` raises the wait, up
to 30 seconds. With a clock that it cannot read, the launcher tries one time. Each other answer ends the tries. A stop
signal ends the waits, and one last call goes out. The exit code stays 69.

The normal finish of such a phase uses the same tries after its short retries, also for at most 15
minutes. The end of the lease ends the waits, and the late result follows.
A call that is on its way goes on for at most 30 seconds. When the server takes it, no late result follows.

A renewal can get `claim-lost` because the server already took the finish, while the answer to the finish
is on its way. The launcher then sends no late result, and the exit code is the one of the finish.

In Kubernetes, the deadline of the Job leaves 2 minutes after the longest time of the steps. So a step
that used its full timeout and grace leaves less than 15 minutes for the late result. This change does
not raise the deadline: the result is then unknown, as today.

### Layers

| Hostile or wrong input | Layers |
| --- | --- |
| A call other than the finish after the loss | the canceled context of the session calls; the end of both loops before the first late call |
| A success for a step that the launcher ended | the reason that the end of the step stores; the check of the exit code |
| A second result for a phase that the server has | the mark of the finish that the server took; the refusal of the server |
| A server that never answers | the limit of one call; the limit of all tries |

## Contract

`POST /runner/v1/session/finish` gets one optional field. An absent field means false.

```json
{"succeeded": false, "message": "step apply: the claim is lost", "leaseLost": true}
```

The Go type is `protocol.Finish` with `LeaseLost bool`. The answers do not change: 204, or 409
`claim-lost`.
