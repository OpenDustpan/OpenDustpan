## Why

**Persona: runner operator.** A runner operator runs a runner pool on a cluster with a cloud workload identity webhook. The webhook adds a projected token volume to the pod of an operation, mounts it read-only into each container, and adds environment variables that name the token file. With the default pod check `designed`, the coordinator counts the added mount as a change of a designed container and refuses each operation with the code `volume`. Today the operator must exclude the namespace of the runner from the webhook.

The user path this change must make work:

1. **Docs page.** The operator reads "Parts that the cluster adds" in `docs/guides/runners.md` and learns which added parts the default check ignores and which it refuses.
2. **API.** The operator reads the pool. The field `podCheck` shows `designed`, the effective default.
3. **Coordinator.** An operation starts. The coordinator checks the admitted pod, ignores the token mount and the environment variables that the webhook added, and gives the handoff.
4. **Audit.** When an added part reaches a designed part, the coordinator gives the claim back with the reason `operation-pod-refused` and the code `volume`. The server writes the audit entry `claim-refused` with the outcome denied.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The webhook adds a mount with write access, a mount on a designed path, or an environment variable with a designed name | The audit entry `claim-refused` has the outcome denied and the refusal code `volume`. | `opendustpan runner pools list --namespace acme`, then change the webhook or exclude the namespace of the Jobs from it |
| The pool sets `strict` and the webhook adds any part | The audit entry `claim-refused` has the outcome denied and the refusal code `volume` (an added volume), or `admitted-mismatch` (an added environment variable). | `curl -X PATCH .../runner-pools/build -d '{"podCheck":"designed"}'` |

Evidence for the claims above:

- The check refuses one more mount in a designed container. Proof: `pkg/launcher/pod.go` on main, `checkMount` returns `refuse(RefusedVolume, "the container %q mounts the volume %q", ...)` for a volume that `mountRules` does not give, and `design.parts` keeps each designed container whole.
- The pod model has no field for an environment variable. Proof: `rg -n 'Env' pkg/launcher/pod.go` on main gives no match in `PodContainer`.
- The test on main expects the refusal. Proof: `pkg/launcher/pod_added_test.go` on main, case "added volume mounted in the workload" expects `launcher.RefusedVolume` with `designed`.

## What Changes

- `launcher.PodContainer` gets the field `Env []PodEnv`. `PodEnv` holds a name and a literal value. An environment variable with `valueFrom` stays a field that the type does not hold (`OtherFields`), so the check refuses it.
- `launcher.CheckAdmittedPod` with `designed` ignores a read-only mount of a volume that the cluster added, and an environment variable that the cluster added, in a designed container (`copy`, `helper`, `workload`). It refuses each limit of ADR 434 decision 2 with the code `volume`.
- A second, independent layer (`checkAddedReach`) reads the full admitted pod and refuses each added part that reaches a designed part.
- `NewOperationPod` refuses an environment variable with a name that is not valid, a name that is there two times, or a value with `$(`, with the code `field`. Kubernetes expands `$(NAME)` from the variables before it, so an added variable could change such a value.
- With `designed`, an added container with a designed name and an added container that mounts a designed volume now get the code `volume` (was `admitted-mismatch`), as ADR 434 decision 2 says.
- The strict check does not change, also not its codes: it keeps each designed container whole, and the shared checks refuse each added part with the code that they gave before. The evidence of termination does not change.
- `docs/guides/runners.md`, section "Parts that the cluster adds", and the refusal table change.

Out of scope:

- The Kubernetes adapter that fills `PodTemplate` from an admitted pod (not in this repository).
- A change of a designed field keeps its code: `admitted-mismatch` from the comparison, or the code of the shared check that fails first (for example `image` or `secrets-volume`).

## What main already does

- `CheckAdmittedPod` ignores an added container, init container and volume with `designed` (`pkg/launcher/pod.go`, `CheckAdmittedPod` and `design.parts`).
- The server writes the audit entry `claim-refused` with the outcome denied and the refusal code for each code of `launcher.PodRefusalCodes` (`internal/api/runnerapi/claim_refusal.go:64`; test `TestOperationTemplateDeniedAudit` sends the code `volume`).
- `CheckPodEnded` reads the state of each container of the pod, also an added one (`pkg/launcher/pod.go`, `CheckPodEnded`).

## ADR check

**ADR 434: The pod check ignores each part that the cluster adds, also inside a designed container** (owner-tagged: decisions 1 and 2).

- Changed by: none. Current rule: this ADR.
- Quote: "With the pod check `designed`, the coordinator verifies only what OpenDustpan designs. It ignores each part that the cluster adds and that leaves the designed parts as they are: a container, an init container, a volume, a mount in a designed container and an environment variable in a designed container. The strict check does not change: it refuses each part that the design does not name."
- Quote: "The coordinator refuses the pod, with the code `volume` and a denied audit entry, in each of these cases for a part that the cluster adds:" followed by the six limits.
- Quote: "A container that the cluster adds counts for the evidence of termination (ADR 427 decision 2)."
- Effect: this change implements decisions 1 to 3. Each limit has a guard in `design.parts` and in `checkAddedReach`, and a hostile test at each.
- Conflict: none.

**ADR 427: The pod of an operation: the handoff, the evidence of termination and the size of a read** (owner-tagged: decisions 1 to 4).

- Changed by: ADR 434 changes decision 4. Chain to the end: ADR 434. Current rule: "this ADR, with ADR 434".
- Quote (decision 4, changed): "A designed container that gets one more mount counts as changed." ADR 434 says this sentence does not apply now.
- Quote (decision 1): "The credentials of ADR 134 decision 7 go to the workload only through this socket." This change does not touch the handoff.
- Quote (decision 2): "The server counts a workload as ended only when the API server reports that each container of the pod terminated". `CheckPodEnded` does not change.
- Conflict: none.

**ADR 134 decision 7 (owner).** Quote: "Credentials go to the tool step only (owner)." This change does not touch the delivery of credentials. Conflict: none.

## Open questions

Open questions: none.

Questions considered and answered:

- Which code does each limit use? ADR 434 decision 2: `volume`, with the pod check `designed`. A change of a designed field keeps its current code, because the comparison cannot tell which added part made the change. The strict check keeps each code that it had, because ADR 434 says that it does not change. The lead session of the PM agreed to this reading on 20 December 2026.
- Does the rule cover the helper and `copy`? Yes. ADR 434 decision 1 says "a designed container", and the archived change `pod-check-general-rule-adr` records the answer "Yes: the owner accepted the rule for each designed container."
- A designed mount path of which container? The check uses the mount paths of all designed containers. This refuses more than the paths of one container, and no known webhook mounts on `/work`, `/dustpan` or `/home/workload`.
- A designed environment variable name of which container? The names of all designed containers, for the same reason.
- Can an added mount use a `hostPath` volume that the cluster added? Yes, read-only, outside designed paths. ADR 434 decision 1 leaves each added part to the cluster administrator. The strict check refuses it.
- An added environment variable with `valueFrom`? The adapter puts it in `OtherFields`, so the check refuses it with `field`. This is safe and needs no new decision.
