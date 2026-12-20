## 1. Failing tests

- [x] 1.1 Add the hostile cases for each limit in `pkg/launcher/pod_cluster_parts_test.go` and update `pkg/launcher/pod_added_test.go` and `pkg/launcher/pod_test.go`. Check: `TestOperationClusterParts` fails on main (the workload identity case gets `volume`, and main has no `Env` field).
- [x] 1.2 Add the layer tests in `pkg/launcher/pod_layers_internal_test.go`. Check: `TestLayerParts`, `TestLayerReach`, `TestLayerPartsStrict`, `TestLayerAddedMountStrict` and `TestLayerSamePodEnv` pass, and each guard fails its test when it is removed (mutation proof in the pull request body). The denial entry test is `TestOperationTemplateDeniedAudit` (code `volume`).

## 2. Build

- [x] 2.1 Add `PodEnv` and `PodContainer.Env`, the trim of designed containers, `checkAddedReach` and `checkEnv` in `pkg/launcher/pod.go`, and run `go run ./cmd/sdksurface -write` for `internal/tools/sdksurface/api.txt`. Check: `go test -race ./pkg/launcher/` passes.
- [x] 2.2 Update the section "Parts that the cluster adds" and the refusal table in `docs/guides/runners.md`. Check: `make docs-lint` passes.
- [x] 2.3 Align the scenario "Added part that changes a designed part" of `openspec/changes/operation-job/specs/operation-job/spec.md` with ADR 434. Check: `npx @fission-ai/openspec@1.15.0 validate --all` passes.

## 3. Definition of done

- [x] 3.1 Run `make test-changed`. Check: it passes.
- [x] 3.2 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI
