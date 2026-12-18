---
version: 3
---

Issue: #2125.

## Problem

The maintenance scan of the active work reads the running update of each stack with one statement. A restore runs the scan twice, so its round trips grow with the number of stacks: 6 reads at 3 stacks and 60 at 30.

## Evidence

- The scan loops over the stacks of a namespace. Proof: pkg/maintenance/maintenance.go, func Service.activeUpdates
- The port has only a read for one stack. Proof: pkg/stack/updates.go, interface UpdateStore, method ActiveUpdate
- The growth rule of the round-trip test names this as its one allowance. Proof: internal/servertest/roundtrips_test.go, func restoreGrowthAllowance

## Decisions

- Add the port method `ActiveUpdatesInNamespace(ctx, ns)` that returns the running mutating update of each live stack of a namespace, with one statement.
- Use it in the scan, and remove the allowance and the per-unit term from the round-trip model.

Out of scope:

- The N+1 reads of state versions in backup and restore.

## Open questions

none
