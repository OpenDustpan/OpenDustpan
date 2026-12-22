# 427. The pod of an operation: the handoff, the evidence of termination and the size of a read

Status: accepted · 2026-12-18. Records decisions of the project owner of 18 December 2026 on the three open questions of the operation-job change of [RFC 145](../rfc/0145-one-environment-per-operation.md). Decision 4 records a decision of the project owner of 19 December 2026 on the follow-up issue #5441.

Changed by:

- ADR 434 changes decision 4: the check also ignores a read-only mount and an environment variable that the cluster adds to a designed container.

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

A mutating admission webhook of the cluster can add a container or a volume
to the pod after the coordinator builds it, for example a service mesh
sidecar or the token volume of a cloud workload identity. The first design
refused each such part, so a cluster with such a webhook could run no
operation. The project owner decided this question on 19 December 2026.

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
4. **The check of the admitted pod ignores parts that the cluster adds, by
   default (owner, 19 December 2026).** The check verifies only the parts
   that OpenDustpan designs: its own containers, volumes and mounts. It
   ignores a container or a volume that the cluster added and that the
   design does not name. It still refuses a designed part that is missing
   or changed. A part that the cluster adds cannot take the name of a
   designed part. A designed container that gets one more mount counts as
   changed. A container that the cluster adds cannot mount a designed
   volume. A runner pool setting, the pod check, is `designed` by default.
   The value `strict` also refuses a pod with any container or volume that the
   design does not name (the strict check), and the refusal writes an audit entry with the
   outcome denied. The API shows the effective value of the setting.

   Reason: the cluster administrator configures the webhooks that add these
   parts. That person can reach the secrets of the pod by other means. A
   refusal by default protects the administrator from their own cluster at
   a real cost: each cluster with a mesh or a cloud workload identity would
   refuse each operation. A team that wants the stronger guarantee turns on
   the strict check.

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
- On a cluster with a mesh sidecar, operations run with the default check.
  A container that the cluster adds runs in the pod of the operation beside
  the helper and the workload, with no mount of a designed volume.
- A webhook that mounts its volume into each container, also into the helper
  or the workload, changes a designed container. The default check refuses
  that pod. The operator excludes the namespace of the runner from that
  webhook.
- Decision 2 does not change: a container that the cluster adds counts for
  the evidence of termination. A sidecar that does not terminate keeps the
  operation from ending until the pod with the recorded UID no longer
  exists.
- A pool with the strict check on such a cluster gets a refusal for each
  operation until the operator excludes the namespace of the runner from
  the webhook.
- The other refusals of the operation-job change stay in force: the pod
  template, the secrets volume of ADR 416 decision 3, the service account
  and the file checks of a read.
