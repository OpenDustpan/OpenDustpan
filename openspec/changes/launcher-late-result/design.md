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

The launcher first ends each step and each loop of the session. Then it sends the finish. A call
waits for at most 30 seconds. The wait between two calls doubles, from 1 second to 30 seconds. A
call with no answer, a 429 and each 5xx get another try. Each other answer ends the tries. A stop
signal ends the waits, and one last call goes out. The exit code stays 69.

The normal finish of such a phase uses the same tries after its short retries. The end of the
lease ends them, and the late result follows.

### Layers

| Hostile or wrong input | Layers |
| --- | --- |
| A call other than the finish after the loss | the canceled context of the session calls; the end of both loops before the first late call |
| A success for a step that the launcher ended | the reason that the end of the step stores; the check of the exit code |
| A server that never answers | the limit of one call; the limit of all tries |

## Contract

`POST /runner/v1/session/finish` gets one optional field. An absent field means false.

```json
{"succeeded": false, "message": "step apply: the claim is lost", "leaseLost": true}
```

The Go type is `protocol.Finish` with `LeaseLost bool`. The answers do not change: 204, or 409
`claim-lost`.
