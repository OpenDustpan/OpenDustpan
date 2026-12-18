Issue: #4570.

## Problem

Four size limits declare the default `0` and say that 0 means the default: `max-checkpoint-bytes`, `max-secret-batch-bytes`, `max-state-bytes` and `max-body-bytes-in-flight`. The settings API and the configuration reference show `0`, not the value that the server applies.

## Evidence

`rg -n '"0",' internal/cli/settings.go` lists the four declarations. The domain defaults are `stack.DefaultMaxCheckpointBytes`, `secret.DefaultMaxBatchBytes` and `workspace.DefaultMaxStateBytes` (32 MiB each) and `bodygate.DefaultMaxInFlight` (128 MiB).

## Fix boundary

Declare the effective value as the default of each of the four settings (33554432, 33554432, 33554432 and 134217728). The value 0 stays valid and means the same as the default. A test pins each declared default to its domain constant. Regenerate the reference with `go test ./internal/cli/ -run TestConfigurationReference -update`.

## Check

`go test ./internal/cli/ ./cmd/opendustpan/`.

## ADR check

No ADR is touched.

## Open questions

none
