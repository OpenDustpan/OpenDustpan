# Design: the hold on an address set

## The scope

| The changing step began, and the job holds | Scope |
| --- | --- |
| the state lock | the whole unit |
| only live claims, whose union equals the set that the server derives from the stored plan, and each changing step is a step of the server | that set |
| anything else, for example a custom step in the apply phase, or a plan that the server cannot read | the whole unit |

When the job takes the state lock later, the transaction of the lock widens the scope. The scope never becomes
smaller.

## The refresh job

A refresh job passes a hold on an address set in each step that it needs: the dispatch, the claim by a runner,
the apply claim or the state lock, and the write of the state. The server reads its operation from the stored
job, never from the request. It passes only when each of its steps is a step of the server.

It ends the hold only when all of these are true: it is not a drift check, its apply phase succeeded, it stored
a state version, and its recorded start came after the hold opened. This is stricter than "ends" in ADR 368
decision 4, so the ADR of this change says it.

## Contract

`change_holds` gets `scope` (`unit`, `addresses`), `addresses` and `claim_id`. The release route checks
`unit:manage` for a hold on an address set, and `unit:write-forced` for the whole unit.

## ADR check

See the proposal.
