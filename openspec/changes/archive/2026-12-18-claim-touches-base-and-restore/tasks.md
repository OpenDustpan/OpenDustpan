## 1. Failing tests

- [x] 1.1 Conformance cases for a touch at or before the base, a tie of finalize times and a touch of every address (`pkg/workspace/workspacetest/claims.go`).
- [x] 1.2 Restore conformance case (`pkg/store/storetest/restore_claim_touches.go`).
- [x] 1.3 E2E step "refuse a claim on a stale base" and "accept a claim on the current version" in `e2e/concurrent_applies_merge_history_audit_test.go`.

## 2. Implementation

- [x] 2.1 `ClaimTouch.FinalizedAt`, `ClaimTouch.All`, `AfterBase`, `Touches`, `ValidateClaimTouch`; `AddClaimTouch` takes a `ClaimTouch`; `NoteCommitted` takes the committed state version and reads it again, so the touch gets the stored finalize time.
- [x] 2.2 The touched-base check counts only touches after the base; `checkBase` returns the base and checks it.
- [x] 2.3 Columns `finalized_at_ms` and `all_addresses` in both baselines, the queries, `make generate`, the adapters and the backup column lists.
- [x] 2.4 `deriveClaimTouches` in the restore of each dialect, and the round-trip model.
- [x] 2.5 `docs/guides/claims.md`.

## 3. Check

- [x] 3.1 Mutation checks of each guard.
- [x] 3.2 Store tests on SQLite and PostgreSQL, `make test-changed`.
