# Report the result of a change after the lease

Issue: #4843.

## Why

**Persona: runner operator.** The network between a runner and the server fails while an
apply runs. The lease of the claim ends, and the launcher ends the step. Today it then
reports nothing. When the network is back, nobody can see if the apply was complete, if it
failed, or if the launcher stopped it. The job gets an unknown outcome, although the launcher
knows the outcome.

A second case has the same effect. The apply ends, and the server does not answer the finish.
The launcher tries for about 15 seconds and then ends with the exit code 70, also when the
claim is live for a longer time.

The user path:

1. **Job page or API.** The job shows the outcome that the launcher reported after the lease,
   for example `step apply: the claim is lost`. The server part of ADR 439 adds the time of the result and
   the hold.
2. **Log of the launcher.** It says that the claim is lost, that only the result goes out, and
   if the server took it.
3. **Docs page.** `docs/reference/launcher.md`, "The lease of the claim".

## What Changes

- A launcher that lost its claim after a step that changes resources began sends one kind of
  call: the finish of the phase. It tries for 15 minutes.
- `Finish` gets the optional field `leaseLost`. It says that the launcher ended its steps
  because its lease ended.
- A launcher that gets no answer to the finish of such a phase goes on while it holds the claim.
- A phase that changes nothing works as before.

Out of scope: what the server does with a result after the lease. The change
`operation-lifecycle` has it. Until that part is on main, the server ignores `leaseLost`. It answers
`claim-lost` after the end of the lease, and the launcher stops at once. The launcher ends the lease 5
seconds before the server. In these seconds, the server can still take the result as a normal
finish, so the phase fails with the reason of the killed step. Without the result, the phase fails too, a
little later. In both cases the apply claim of the job ends.

## ADR check

- ADR 439 decision 16.1 (lead): "The server accepts the signed result until the deadline of
  decision 6, if the result belongs to the claim that started the step and no other runner took
  the claim." It agrees: this change sends that result.
- ADR 439 decision 6: the deadline is 15 minutes after the end of the lease. It agrees. The
  launcher counts from its own end of the lease, which is a few seconds earlier.
- ADR 439 decision 16.2 (owner): "the state lock stays held until a person examines the
  infrastructure and releases it." It agrees. The field `leaseLost` will let the server keep
  the lock also when the claim is still live there, because the answer to a renewal got lost.
- ADR 133 decision 11 (owner): "The session lives as long as the claim." Changed by: ADR 439
  changes decision 11, one signed finish until the stored deadline. It agrees: no other call
  goes out after the loss.
- ADR 134 decision 9 (owner): a lost claim ends the step at once. It does not change.

Conflict with an owner-tagged ADR: none.

## Open questions

none

Questions considered:

- Can a launcher that lies gain something with `leaseLost`? No. The field can only make the server
  stricter.
- Can the launcher report a success after the loss? Yes, when each step ended with success before
  the loss. The server part of ADR 439 will keep the hold then too.
- Does the launcher need the deadline of the server? No. A refusal ends the tries.
