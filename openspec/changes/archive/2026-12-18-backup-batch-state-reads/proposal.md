---
version: 3
---

Issue: #2127.

## Problem

A backup checks the plain bytes of each sealed state blob against the SQL data. For each blob it reads the state version, its workspace and the secret key of its scope with one statement each. A restore makes a backup first, so its round trips grow the same way: 3 reads for each state version, 9 at 3 workspaces and 90 at 30.

## Evidence

- The check opens each blob on its own and reads the version, the workspace and the key. Proof: pkg/workspace/service.go, func Service.OpenStateBlob
- The copy loop opens one blob at a time. Proof: pkg/backup/service.go, func Service.copyBlobs
- The growth rule of the round-trip test named the three reads as its allowance. Proof: internal/servertest/roundtrips_test.go, func noGrowthAllowance

## Decisions

- Add three batch reads to the ports: `StateStore.GetStateVersions`, `Store.GetWorkspacesByID` and `KeyStore.GetKeys`. Each takes a list of IDs or scopes and returns the rows that exist, with one statement.
- Add `Service.PrepareStateBlobs` to the workspace service. It reads the versions, the workspaces and the keys of a page of blob keys with one read of each kind, and returns a page that opens each blob without a read of its own. A key that the page did not load opens through `Service.OpenStateBlob`, so the errors stay the same.
- Add `PrepareStateBlobs` to `backup.StateOpener`. The copy loop prepares each page of at most 500 blobs before it copies them.
- Remove the allowance from the growth rule of the round-trip test.

Out of scope:

- The reads of the restore that do not come from the backup that it makes.

## Open questions

none
