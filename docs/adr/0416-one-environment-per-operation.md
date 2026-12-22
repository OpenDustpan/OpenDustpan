# 416. One disposable environment per operation

Status: accepted · 2026-12-15. Records decisions of the project owner of 15 December 2026 on [RFC 145](../rfc/0145-one-environment-per-operation.md).

Changed by:

- ADR 427 extends decision 3: the handoff socket, the evidence of termination and the size limit of a read.
- ADR 429 extends decision 4: the owner decides the goal and the exit test of milestone 9.
- ADR 439 changes decision 3: a signed result stays when the logs or the evidence of termination are missing. A missing result gives an unknown outcome.

Changes:

- Changes ADR 136 decisions 2 and 5: separate containers for the helper and user code, with evidence from both.
- Changes ADR 134 decision 11: the Kubernetes workload has its own supervisor and process space.
- Changes ADR 414 decision 2: the workload supervisor runs as PID 1 on Kubernetes.
- Supersedes ADR 304 decisions 5 and 10: no shim turns a Terragrunt invocation into a fan-out.
- Changes ADR 304 decision 3: the fan-out method ends. The goal of milestone 9 and its exit test stay in force until the owner decides.
- Changes ADR 304 decision 6: no discovery job starts until a later owner decision.
- Changes ADR 304 decision 7: no shim. The TFE-compatible API adapter still has no run-all logic.
- Changes ADR 304 decision 8: remove only the fan-out job rule.
- Supersedes ADR 401 decisions 1, 2, 4, 5 and 8: Terragrunt owns discovery, order and failure handling. Decisions 3, 6 and 7 stay in force.

## Context

A team can import one resource, update a stack or run Terragrunt over a tree.
A platform team supplies a runner pool with limits on images, identities,
network access and resources. A separate pod for each command adds storage
and scheduling work. A shared checkout still lets one command affect another.

## Decision

1. **One invocation (owner).** The user selects an operation and context.
   The server checks its scope. Each authorized invocation gets a disposable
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
   These rules of earlier ADRs stay in force in the new pod:
   - **The secrets volume (ADR 136 decision 2).** Delivered credentials live
     only on an `emptyDir` with `medium: Memory` and a size limit. It is a
     separate volume from the checkout. The checkout volume never holds a
     credential. The credentials of a step stay only until that step ends,
     so a later step never reads a credential of an earlier step (ADR 134
     decision 7). If the secrets volume is not in memory, no handoff occurs,
     the process ends with exit code 67 of ADR 134 decision 10, and the server
     writes a denied audit entry.
   - **Credential delivery (ADR 134 decision 7).** This decision does not
     change ADR 134 decision 7: a step of the role `tool` gets its
     credentials, a step of the role `hook` gets nothing. The protocol that
     carries the delivery across the container boundary is an open question
     of the operation-job change. Until the owner decides it, no Job of this shape
     gets dispatch.
   - **The pod template (ADR 136 decision 2).** The refusals of a pod
     template stay in force for the helper and the workload.
4. **Native Terragrunt only (owner).** Pass the invocation to Terragrunt.
   It selects units, orders work and handles partial failures. Remove the
   planned shim, discovery job and automatic change order. Keep explicit
   change orders, local use, workspace locks and per-workspace access checks.
   Never combine grants. A team that needs distinct identities splits the
   work itself. ADR 310 still governs state operations. Decision 5 limits
   each operation to the workspace of its unit.
5. **The limits of a multi-workspace operation stay (owner, 15 December
   2026).** ADR 401 decisions 3 and 6 stay in force, and so do ADR 100
   decisions 2 and 20 (one job, one unit, and a job token limited to the
   unit of the job). They stay until a later owner decision replaces them.
   Until then:
   - A Terragrunt operation reaches only the workspace of its unit. The
     server refuses each backend request, state write, lock or state read
     of another workspace with the job token, and writes a denied audit
     entry. A `cloud` block in the repository that names another workspace
     does not extend the set.
   - A multi-workspace Terragrunt operation stays disabled.
   - The gates of each workspace stay in force (ADR 224 and ADR 395
     decision 1): a unit applies only after its own plan passed the gates
     of its own workspace. The backend refuses a state write or a lock for
     a workspace whose own gates did not pass, and writes a denied audit
     entry.
   - ADR 401 decision 3 stays an open owner question in RFC 145. The
     security review of RFC 145 asks that the later decision fix the
     workspace set from trusted input before dispatch, limit the token to
     that set, keep the three layers that refuse an agent principal, and keep
     the count limit and the namespace limit of ADR 401 decision 6, each
     with a denied audit entry.

## Consequences

The runner and server need a joint test before rollout. Keep existing
non-Kubernetes execution paths. RFC 145 records what the experiment tested.
The goal of milestone 9 and the exit test of ADR 304 are an open owner
question in RFC 145. The exit test of ADR 304 stays in force.

ADR 401 decision 1 kept the server from running code of the repository.
That rule stays: Terragrunt runs only in the workload, and the server never
parses or evaluates `terragrunt.hcl`.
