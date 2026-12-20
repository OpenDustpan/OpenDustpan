## Context

`launcher.CheckAdmittedPod` compares the pod that the API server admitted with the pod that the coordinator built. With the pod check `designed`, `design.parts` removes the added containers and volumes, and `checkPod` and `samePod` check the rest. A designed container is kept whole, so an added mount or environment variable fails the check.

## Decisions

1. **Trim each designed container.** `design.parts` keeps in each designed container only the mounts of designed volumes and the environment variables that the designed container names. It checks each other mount with `checkAddedMount` and each other environment variable with `checkAddedEnv` before it drops it. `checkPod` and `samePod` then see only designed parts, as for an added container.
2. **A second layer reads the full pod.** `checkAddedReach` does not use the `design` type. It counts the mounts of designed volumes by container and volume, and the designed environment variable names by container, over the full admitted pod. It checks each other mount in a container with a designed name. It runs with the pod check `designed`.
3. **Code `volume` for each limit with `designed`.** Each refusal of an added part uses `RefusedVolume`, as ADR 434 decision 2 says.
5. **No expansion into a designed value.** Kubernetes expands `$(NAME)` in an environment variable from the variables before it. `checkEnv` refuses a designed value with `$(` (code `field`). `checkAddedEnv` and `checkAddedReach` each refuse an added variable that a designed value names (code `volume`).
6. **Containers before volumes.** `design.parts` checks the containers before it refuses a volume, so that the strict check keeps its codes when the cluster adds more than one part.
4. **The strict check keeps its codes.** With `strict`, `keep` does not trim a designed container, and an added container with a designed name in another list keeps `RefusedAdmittedMismatch`. `checkPod` and `samePod` refuse each added mount and environment variable with the codes of main.

## Structure

No type removes the need for the check: the admitted pod comes from the API server, so its value is outside the control of the constructor. `OperationPod` stays the only checked value, with unexported fields. The limits are guards, each with a removal test (mutation proof below). No new tool and no custom analyzer.

## Contract

```go
// PodEnv is one environment variable of a container with a literal value.
type PodEnv struct {
	Name  string
	Value string
}

type PodContainer struct {
	// ... the fields of main ...
	Env []PodEnv
}

func CheckAdmittedPod(want *OperationPod, admitted *PodTemplate, check runner.PodCheck) error
```

`CheckAdmittedPod` returns a `*PodRefusalError` that wraps `ErrPodRefused`. Codes: `RefusedVolume` for each limit of an added part, `RefusedAdmittedMismatch` for a changed designed field, `RefusedField` for an environment variable whose name is not valid or is there two times in a new pod.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Boundary: `design.parts` (`splitVolumes`, `checkAdded`, `trim`, `checkAddedMount`, `checkAddedEnv`) | Each limit of ADR 434 decision 2 | `TestLayerParts`, `TestLayerPartsStrict`, `TestLayerAddedMountStrict`, `TestLayerStrictKeepsCodes` send each hostile pod straight to the layer |
| Independent re-check: `checkAddedReach` | Mounts of designed volumes, added mounts (read-only, a volume of the pod, clean path, no overlap), designed environment variable names, valid names | `TestLayerReach` sends each hostile pod straight to the layer |
| Shared checks: `checkPod` and `samePod` | A kept designed part that fails a rule or differs from the built pod; a name that is not valid or two times | `TestOperationEnvNames`, `TestLayerSamePodEnv` |
| End to end: `CheckAdmittedPod` | All layers, with each pod check | `TestOperationClusterParts`, `TestOperationAddedParts` |
| Server: release with `operation-pod-refused` | Denied audit entry with the code `volume` | `TestOperationTemplateDeniedAudit` in `internal/api/runnerapi` |

## Risks

- A later change of `design.parts` drops an added part that reaches a designed part. `checkAddedReach` refuses it alone.
- A webhook that mounts on a designed path is refused. The guide names the fix.
