# Reconcile completion and cancellation

Extend the evidence available from runner.Cluster.JobEnded. Construct a private completion record only for the bound claim and pod after log closure, result and termination agree. Separate helper health from tool status. Store a changing start before permission to execute. Reconcile from durable records after a restart.

## Execution and failure handling

Record the changing start before releasing the command. Confirm the
claim, pod UID, log closure, operation result and both container outcomes.
A reported tool failure may accompany a healthy helper. Refuse success if
evidence disagrees. Reconcile a lost finish response from durable state.
On cancel stop grants, signal, wait through grace and delete by UID.
API disappearance alone cannot establish that provider writes ended.
Keep unknown execution visible. Never auto-replay after a changing start,
including when takeover follows a successful step.

## Contract

This change defines behaviour. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Test operation-job and both adapters together with real cancellation and coordinator restart.

## ADR check

- ADR 416 (owner), “One invocation” and “One trust domain for user code”, changes ADR 136 with 139 and 305, ADR 134 with 199, 330 and 414, and ADR 414 decision 2. Retain “One Job for each claim” (ADR 136 decision 1, owner).
- ADR 100 decision 9 (untagged), “A takeover never repeats a change”, stays in force under ADR 416.
