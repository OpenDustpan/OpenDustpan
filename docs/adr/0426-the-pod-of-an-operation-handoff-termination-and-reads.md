# 426. The pod of an operation: the handoff, the evidence of termination and the size of a read

Status: accepted · 2026-12-18. Records decisions of the project owner of 18 December 2026 on the three open questions of the operation-job change of [RFC 145](../rfc/0145-one-environment-per-operation.md).

Changes:

- Extends ADR 416 decision 3: the handoff socket, the evidence of termination and the size limit of a read.

## Context

ADR 416 decision 3 puts the helper and the workload of an operation in
separate containers of one pod. It left the protocol between the two
containers open, and no Job of this shape gets dispatch until the owner
decides it. The helper must give the workload the permission to run and the
credentials of a step of the role `tool` (ADR 134 decision 7). The workload
runs user code, so a file on the shared checkout and a report of the
workload can be hostile.

The design of the change proposed three answers. The project owner accepted
them on 18 December 2026.

## Decision

1. **The handoff is a Unix socket (owner).** The helper serves a Unix
   socket on an `emptyDir` with `medium: Memory`. Only the helper can write
   to that volume. The helper checks each peer with `SO_PEERCRED` and with a
   key for each claim. The credentials of ADR 134 decision 7 go to the
   workload only through this socket. The design does not use loopback
   mTLS. It does not use a file handoff through the secrets volume.
2. **The evidence of termination is the Kubernetes API (owner).** The server
   counts a workload as ended only when the API server reports that each
   container of the pod terminated, or that the pod with the recorded UID
   does not exist. A report from the workload is never evidence of
   termination alone.
3. **A helper read from the shared volume has a limit of 16 MiB (owner).**
   The helper refuses a file on the shared volume that is larger than
   16 MiB, and reads nothing from it.

## Consequences

- The socket and the per-claim key are not on the checkout volume. User
  code that writes the checkout cannot replace the socket or read the key
  from there.
- A peer with another user ID, or with no valid key for the claim, gets no
  credential. The refusal writes an audit entry with the outcome denied.
- A coordinator that cannot read the pod from the API server has no
  evidence of termination. The operation does not count as ended until it
  has that evidence.
- The helper refuses a result or a log file above 16 MiB. A tool that writes a
  larger file fails the read. The helper names the limit in the refusal.
- The other refusals of the operation-job change stay in force: the pod
  template, the secrets volume of ADR 416 decision 3, the service account
  and the file checks of a read.
