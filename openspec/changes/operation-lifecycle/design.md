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

## Design rules

Each rule fails closed. Each refusal writes an audit entry with the outcome
denied, the claim, the pod UID and the reason.

1. **The completion record.** Only the constructor of the unexported type
   `completionRecord` makes one. It takes the bound claim, the bound pod UID,
   the authenticated result, the log closure and the termination evidence,
   and refuses when one is missing or when they disagree.
2. **The result message.** The server accepts a result only when it is
   authenticated for the bound claim and the bound pod UID, and only once. A
   forged message, a replayed message, or a result for another claim or
   another pod UID is refused. Defense in depth: the constructor of
   `completionRecord` compares the claim and the pod UID again, so a caller
   that skips the message check still cannot make a record for another pod.
3. **No replay.** After a recorded changing start, a takeover never starts
   the command again. The server refuses a replay and writes a denied audit
   entry.

## Contract

This change defines behavior. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Test operation-job and both adapters together with real cancellation and coordinator restart.

## ADR check

See the proposal.
