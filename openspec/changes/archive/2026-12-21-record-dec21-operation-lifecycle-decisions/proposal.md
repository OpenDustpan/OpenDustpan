# Record the December 21 decisions on failure and revocation

Part of #4843

## Problem

The lifecycle review still asks when to revoke credentials. It needs to
distinguish a failed changing command from a temporary loss of contact.

## Evidence

[December 21, items 2 and 3](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7911121388)
bound the unknown outcome by the recorded start and the signed result.
Confirmed pod termination or user cancellation triggers immediate
revocation of the job token and step credentials.

## Fix boundary

Update only the [lifecycle proposal](../../operation-lifecycle/proposal.md),
design and task 0.1 review cases. Keep the capability open for the
remaining answers and independent review.

## Check

Compare all three failure cases, transient outages and both revocation
triggers with the comment. Check question 3 and the task boxes.

## ADR check

- ADR 416 decision 3 (owner): "The server requires the recorded result, closed logs and consistent termination evidence. A helper exit of zero alone cannot prove success." and "Never replay a changing command after a recorded start." Changed by: ADR 427 extends decision 3, ADR 429 extends decision 4. Current rule: this ADR, with ADR 427, 429.
- ADR 427 decisions 1 and 2 (owner): "The handoff is a Unix socket" and "The server counts a workload as ended only when the API server reports that each container of the pod terminated, or that the pod with the recorded UID does not exist." Changed by: ADR 434 changes decision 4. Current rule: this ADR, with ADR 434.
- ADR 434 decision 3 (untagged): "A container that the cluster adds counts for the evidence of termination (ADR 427 decision 2)." Changed by: none. Current rule: this ADR.

## Open questions

none

Which items belong in this record? The comment identifies items 2 and 3
as owner decisions on lifecycle. Does item 4 settle deletion authority?
The comment calls it a lead proposal. Question 3 stays open.
