## Context

`internal/writebacksvc/deliver.go` already tracks if a commit can exist. A release of the claim lost that knowledge.

## Decisions

1. **Not in the shared port.** `job.DurableClaimer` has the method `EndWithoutPush`, and the interface of the write-back executor names it. `job.Claimer` does not have it, so the runner protocol, which gets a `job.Claimer`, cannot say that a push did not happen.
2. **One transaction.** `OperationEnd.NoPush` carries the cause. The store writes `Job.NoPush` in the transaction that checks the claim and the fence, ends the operation and moves the job. There is no time in which the record exists and the claim is live.
3. **The executor proves it.** The run says "no commit" only when all of these are true:
   - The delivery is a direct push, and this claim is the first one that began it.
   - Each call for the commit got an answer from an allowlist of refusals, or the run made no call.
   - A search after the last call ended and found no commit, and the run could still read the branch after it. A Git host answers "not found" also when the connection lost its access.
   The GitHub adapter gives a refusal only for an answer with no result and with known error types. An error next to a result, or a type that it does not know, is "no clear answer".
4. **The cause tells why.** `not-sent` or `refused`. The text for people comes from the cause, never from the Git host.
5. **The answer of the API is derived.** `Job.PushResult` returns `not-made` with the record, and `not-known` for each other ended job whose direct push began with no delivery.

## Security

A false record hides a change on the branch of a person. Each layer refuses it alone.

| Layer | Rule | Hostile test |
| --- | --- | --- |
| executor | An error that is not on the allowlist, a failed or short search, a branch that the run cannot read, and an earlier claim leave the result not known. | `TestDeliverDoesNotClaimNoPush`, `TestDeliverRefusalAfterALostAnswer` |
| adapter | An error next to a result, or with an unknown type, is no refusal. | `TestCommitMapsTheAnswersOfGitHub`: "an error next to a commit", "a type that is not known next to a refusal" |
| claimer | The job, the phase, the cause, the message and the step records fit. The commit step has the token of this claim only and did not end. | The conformance case "a claim that cannot know the result changes nothing" |
| store | The same checks in the transaction, the live claim and the fence. Only a failed phase, or the release of a canceling job, takes the record. | The conformance cases "a claim that another one replaced and a stale fence change nothing" and "the store refuses the record on another end" |
| decode | A stored record on a job that did not end, or that does not fit the delivery or the commit step, makes the row damaged. | `TestBodyNoPush` |
