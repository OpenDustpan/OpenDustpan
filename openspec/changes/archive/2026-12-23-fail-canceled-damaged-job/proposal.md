# A damaged job that a person cancels ends failed

Issue: #4843.

## Why

A **namespace operator** finds a damaged job in `damagedJobs.rows`: the server cannot read the stored record of the job. The guide `docs/guides/jobs.md` tells them to cancel it. The job then reads `canceled`. ADR 464 says that `canceled` means that nothing changed, but the server cannot read which steps of this job began. An apply can have changed resources. The operator then reads `canceled` and does not look at the unit.

The user path does not change: one request clears the job.

## What Changes

1. The cancel of a damaged job ends it `failed`.
2. The answer has a reason: the server cannot tell if a change began.
3. The audit entry has the new state, beside the person, their reason and the kind of the damage.
4. The 409 `job.damaged` names the unit of the job (`errorArgs.unit`) and the state of the row (`errorArgs.state`), for a caller who may read the job. The console needs the unit to check `job:cancel` before it shows the cancel button.

### Not in this change

- The durable operation of the job. The cancel leaves it as it is, as before.
- The locks and the claims of the unit. They follow the same rules as before.

## Usability

The state no longer says more than the server knows. The operator needs the same one action. What still costs time: they must read the state of the unit, because the server cannot do it for them. The stored row cannot keep the reason, so only the answer of the cancel has it. The guide has the same text.

## ADR check

**ADR 464: A job that a person cancels before a change ends canceled.** Decision 1 (owner): "A job that a person cancels before it changes anything ends `canceled`. When a change began, the job still ends `failed`." Decision 3: the job ends `failed` when the records do not show that no change began. This change applies that rule to a damaged job, and updates the consequence that named it as an exception.

**ADR 100: A shared job model on durable operations.** The table of transitions does not change. The cancel of a damaged job does not use it, because it reads no body.

**ADR 250: Defense in depth for security code** (owner). The checks of the caller, of the namespace, of the fence and of the damage stay. No conflict.

The "Changed by" chains are in `docs/adr/INDEX.md`. No ADR or RFC says that a damaged job ends `canceled`: `rg -i damaged docs/adr docs/rfc` finds no other rule for its cancel.

## Open questions

none

Questions considered:

- Does a damaged job that is `queued` also end `failed`? Yes. The state column alone does not show what an earlier phase did.
- Can the row keep the reason? No. The reason is in the body, and the body does not decode.
