---
version: 1
---

Issue: #2183.

## Why

**Persona: operator.** An operator runs a rolling deploy on one database and reads the readiness probe and the metrics to see that each instance is safe. Today the server skips three checks without a record when the store lacks a port:

1. The check of the binary minimum. A store without `installation.MinimumChecker` skips the start check of a restore, the check of the restore worker and the readiness check. Proof on main at `3ce8086`: `pkg/dustpan/instances.go:119` (`checker, ok := store.(minimumChecker); if !ok { return nil }`), `pkg/backup/restore_steps.go:663` (`if checker, ok := s.live.(installation.MinimumChecker); ok {`), `pkg/dustpan/dustpan.go:1784-1787` ("A store without the check leaves minimum nil: the probe skips the check.").
2. The admit step of a store check. A nil maintenance service or a store without restore rows admits a store check. Proof: `pkg/dustpan/storechecks.go:86` (`if maint == nil { return nil }`) and `:106` (`if restores == nil { return nil }`).
3. The blob purge backlog gauge. An inventory reader without `inventory.BlobPurgeCounter` adds no gauge. Proof: `pkg/dustpan/sweep.go:78-82`.

No conformance suite calls `CheckBinaryMinimum`. Proof: `git grep -n CheckBinaryMinimum origin/main -- pkg/store/storetest` has no output.

The user path:

| Step | Error | What the answer says | The command that helps |
| --- | --- | --- | --- |
| Start the server with a store that lacks one of these ports | The start fails with `missing required option` and names the port | the error text names `installation.MinimumChecker`, the restore rows, the maintenance service or the count of the blob purge records | `opendustpan serve --help` |
| Read the readiness probe | none: the probe always has the check of the binary minimum | | `curl /health/ready` |

## What Changes

- `installation.InstanceStore` and `backup.RestoreLive` embed `installation.MinimumChecker`. The compiler refuses a store without the check. The restore worker calls the check with no type assertion.
- `NewServer` refuses a namespace store without the check, with `ErrMissingOption`. The readiness check fails when it has no check, as a layer of its own.
- The start check of a restore refuses a store without the check with `ErrMissingOption`.
- The start of the store check service refuses a nil maintenance service and a namespace store without restore rows with `ErrMissingOption`. The admit steps refuse a nil input, as a layer of their own.
- `NewServer` refuses an inventory reader that does not count the blob purge records, with `ErrMissingOption`.
- The conformance suite `storetest.RunBinaryMinimum` checks `CheckBinaryMinimum`. Both SQL adapters run it.

Out of scope: the write check (`writeChecker`) of the readiness probe, which the issue does not name.

Upgrade path: none. Both built-in stores have each port. A custom store of the SDK that lacks one now fails at start with an error that names it.

## ADR check

- ADR 72 decision 11 (not owner-tagged; extended by ADR 249, which records the components on the version row; current rule: "this ADR, with ADR 73, 75, 103, 126, 151, 166, 240, 249, 280, 298"): "A binary refuses to start only on a schema whose minimum is above its own version." and "The write path checks the minimum." The change keeps these rules and removes the path that skipped them.
- ADR 281 decision 5 (owner-tagged; changed by ADR 340 decision 2 only, which is not decision 5): "**A backlog gauge (owner).** A metric gives the number of pending purge records and the age of the oldest one." The change makes the gauge required, so it agrees with the decision.
- Owner comment on #2183 (2026-12-17): "Decision: fail closed. Make the minimum check part of the store port (or refuse a store that lacks it at startup) and add a conformance case, so that no store skips the check silently." The change does both.

## Open questions

none

Considered: (a) port or start refusal: the owner allows both; the change does both, so the compiler and the start each stop it. (b) Does a built-in store lack a port? No: both SQL adapters implement each port, and the full `pkg/dustpan` and `cmd/opendustpan` tests start servers on both.
