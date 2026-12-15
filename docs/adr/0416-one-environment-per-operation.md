# 416. One disposable environment per operation

Status: accepted · 2026-12-15. Records decisions of the project owner on [RFC 145](../rfc/0145-one-environment-per-operation.md).

Changes:

- Changes ADR 136 decisions 2 and 5: separate containers for the helper and user code, with evidence from both.
- Changes ADR 134 decision 11: the Kubernetes workload has its own supervisor and process space.
- Changes ADR 414 decision 2: the workload supervisor runs as PID 1 on Kubernetes.
- Supersedes ADR 304 decisions 3, 5, 6, 7 and 10: Terragrunt runs the whole invocation.
- Changes ADR 304 decision 8: remove only the fan-out job rule.
- Supersedes ADR 401: Terragrunt owns discovery, order and failure handling.
- Changes ADR 100 decisions 2 and 20: remove the Terragrunt discovery job and token exceptions.
- Changes ADR 103 decision 8: remove the discovery action exception.
- Changes ADR 190 decisions 3 and 10: only the rules for orders from discovery end.

## Context

A team can import one resource, update a stack or run Terragrunt over a tree.
A platform team supplies a runner pool with limits on images, identities,
network access and resources. A separate pod for each command adds storage
and scheduling work. A shared checkout still lets one command affect another.

## Decision

1. **One invocation (owner).** The user selects an operation and context.
   The server checks its scope. Each authorised invocation gets a disposable
   environment. Keep the durable operation and one Job per claim of ADRs 100
   and 136. A tool can do many things in a single invocation. A change of
   authority requires a new decision and a fresh environment.
2. **One trust domain for user code (owner).** Preparation, the tool and
   completion can share files. Assess their combined access. Retain the
   timeouts, process cleanup, log masking and tool-only credential delivery
   of ADRs 134 and 414. A later credential delivery cannot make a writable
   checkout trustworthy. Keep privileged checks outside user code.
3. **Kubernetes (owner).** A coordinator starts a short-lived Job with a
   helper and a workload in separate containers. Use Restricted admission,
   drop all capabilities and use an emptyDir for the checkout. The helper
   keeps the session and its private files. A supervisor runs as PID 1 in
   the workload. It ends the processes of each step. The server requires
   the recorded result, closed logs and consistent termination evidence.
   A helper exit of zero alone cannot prove success. Keep ADR 100 decision 9
   on takeover. Never replay a changing command after a recorded start.
4. **Native Terragrunt only (owner).** Pass the invocation to Terragrunt.
   It selects units, orders work and handles partial failures. Remove the
   planned shim, discovery job and automatic change order. Keep explicit
   change orders, local use, workspace locks and per-workspace access checks.
   Never combine grants. A team that needs distinct identities splits the
   work itself. ADR 310 still governs state operations.

## Consequences

The runner and server need a joint test before rollout. Keep existing
non-Kubernetes execution paths. RFC 145 records what the experiment tested.
