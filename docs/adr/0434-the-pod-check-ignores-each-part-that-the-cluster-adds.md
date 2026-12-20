# 434. The pod check ignores each part that the cluster adds, also inside a designed container

Status: accepted · 2026-12-20. Records a decision of the project owner of 20 December 2026 on the scope of ADR 427 decision 4.

Changes:

- Changes ADR 427 decision 4: the check `designed` also ignores a mount and an environment variable that the cluster adds to a designed container. Decision 2 below gives the limits. The sentence "A designed container that gets one more mount counts as changed" does not apply now.

## Context

ADR 427 decision 4 lets the pod check ignore a container or a volume that
the cluster adds. Its reason names the cost of a refusal by default: "each
cluster with a mesh or a cloud workload identity would refuse each
operation."

The decision still counts a designed container that gets one more mount as
changed. A cloud workload identity webhook mounts its token volume into
each container of the pod, and it adds environment variables that name the
token file. So the default check refuses each operation on such a cluster.
That is the cost that the reason of decision 4 names. The operator had to
exclude the namespace of the runner from the webhook.

The PM asked the project owner on 20 December 2026 if decision 4 also
covers an added mount in a designed container: a read-only mount of a
volume that the cluster added, which never touches a designed volume. The
owner answered:

```text
"Yes, make ADR 427 a general rule"
```

## Decision

1. **One rule for each part that the cluster adds (owner).** With the pod
   check `designed`, the coordinator verifies only what OpenDustpan
   designs. It ignores each part that the cluster adds and that leaves the
   designed parts as they are: a container, an init container, a volume, a
   mount in a designed container and an environment variable in a designed
   container. The strict check does not change: it refuses each part that
   the design does not name.
2. **The limits of an added part (owner).** The coordinator refuses the pod,
   with the code `volume` and a denied audit entry, in each of these cases
   for a part that the cluster adds:
   - It mounts a designed volume, in any container.
   - It is a mount in a designed container that is not read-only, or that
     mounts a volume that the design does not name and the cluster did not
     add.
   - It is a mount in a designed container whose path is a designed mount
     path, is inside one, or holds one.
   - It is an environment variable in a designed container with the name of a
     designed environment variable.
   - It takes the name of a designed container or volume.
   - It changes or deletes a designed container, volume, mount or field, for
     example the image, the command, the security context or a designed
     environment variable.
3. **The evidence of termination does not change.** A container that the
   cluster adds counts for the evidence of termination (ADR 427
   decision 2).

## Consequences

- On a cluster with a cloud workload identity webhook, operations run with
  the default check. The operator does not exclude the namespace of the
  runner from the webhook.
- The workload can read the token of the cloud identity that the cluster
  administrator gives the pod. The administrator decides that reach, as for
  each other part that the cluster adds. Credentials that OpenDustpan
  delivers still go only through the helper (ADR 134 decision 7 and ADR 427
  decision 1). A team that does not want the cluster identity in the
  workload turns on the strict check, or excludes the namespace from the
  webhook.
- The coordinator, its tests and the runners guide change in one later
  pull request. Until it merges, the guide and the code keep the rule of
  ADR 427 decision 4. The pull request has one hostile test for each limit
  of decision 2.
