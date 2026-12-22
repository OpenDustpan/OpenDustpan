## Why

**Persona: operator.** An operator runs runners on a cluster with a cloud workload identity webhook and reads the decisions to learn if the pod check refuses each operation.

ADR 427 decision 4 lets the pod check ignore a container or a volume that the cluster adds, so that a cluster with a mesh or a cloud workload identity can run operations. A cloud workload identity webhook also mounts its token volume into each designed container, and the decision counts that as a change. So the default check still refuses each operation on such a cluster. The project owner decided on 20 December 2026: "Yes, make ADR 427 a general rule".

## What Changes

- A new ADR 434 records the owner decision and changes ADR 427 decision 4. With the pod check `designed`, the coordinator also ignores a read-only mount and an environment variable that the cluster adds to a designed container, under fixed limits.
- ADR 427 gets the reverse "Changed by" item. `make adr-index` and `make adr-decisions` regenerate `docs/adr/INDEX.md` and `.repowise/decisions.yaml`.
- No code and no behavior change in this change. A later pull request changes the coordinator, its tests and the runners guide.

## ADR check

- ADR 427 decision 4 (owner, 19 December 2026). The owner widens it in person on 20 December 2026, so the change needs no RFC.
- ADR 134 decision 7 and ADR 427 decision 1 do not change: credentials that OpenDustpan delivers go only through the helper.

## Open questions

Open questions: none. Considered: "Does the rule cover the helper container too?" Yes: the owner accepted the rule for each designed container. "Does it cover an added environment variable?" Yes: the webhook adds the variables with the mount, and the owner asked for a general rule. A variable with the name of a designed variable stays refused.
