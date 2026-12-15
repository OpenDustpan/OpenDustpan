# Reconcile completion and cancellation

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

An operator needs to distinguish a completed apply from a lost connection without repeating a change.

## What changes

Extend the evidence available from runner.Cluster.JobEnded. Construct a private completion record only for the bound claim and pod after log closure, result and termination agree. Separate helper health from tool status. Store a changing start before permission to execute. Reconcile from durable records after a restart.

## Impact

Test operation-job and both adapters together with real cancellation and coordinator restart. Show the outcome and reason in the API and console. Let an operator
check pool availability with `opendustpan runner pools list --namespace acme`.
Link the decision record for a refusal. Keep secret values out of the result.

## ADR check

- ADR 416 (owner), “One invocation” and “One trust domain for user code”, changes ADR 136 with 139 and 305, ADR 134 with 199, 330 and 414, and ADR 414 decision 2. Retain “One Job for each claim” (ADR 136 decision 1, owner).
- ADR 100 decision 9 (untagged), “A takeover never repeats a change”, stays in force under ADR 416.

## Open questions

The runner owner must define the grace bounds and evidence required after node loss.
