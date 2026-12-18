## Context

The claim registry refuses a claim whose base is stale. The merge path records the addresses that each claim-bound commit changed as a touch of the workspace. The check compared each touch with the claim, but not with the base, and a restore left no touch.

## Decisions

1. **Finalize time on the touch.** `ClaimTouch` holds `FinalizedAt`, the finalize time that the store stamped on the version. Each store stamps a finalize after every earlier finalize of the workspace, so this time orders the commits of a workspace. The serial does not: a forced upload and the restore of an older version commit a lower serial, so a touch after the base could have a serial below the base. `NoteCommitted` reads the committed version again and takes the stored time, because the store can stamp a later time than the merge holds. A touch counts for a base when `touch.Version != base.ID` and the touch was not finalized before the base (`ClaimTouch.AfterBase`). A tie counts, and so does each touch for a base with no finalize time.
2. **Touch of every address.** `ClaimTouch.All` matches each address. Only the restore writes it, with no address.
3. **Restore.** `deriveClaimTouches` (each dialect) inserts, in the swap transaction, one row for each workspace with a state version: `seq` 1, the current version (or the version finalized last when no version is current), the latest finalize time of the workspace (at least 1), `[]` and `all_addresses` true. A version that commits after the restore gets a later finalize time, so a claim on it is accepted. The table is empty after the swap. One statement, so the round-trip model of the restore gets one more round trip.
4. **Validation.** `ValidateClaimTouch` runs in the memory store and in both SQL stores before the write, and in both SQL stores on each read. The table CHECK refuses a finalize time of 0 or below.
5. **Base read.** `checkBase` returns the base version and refuses an answer of another version or another workspace.

## Layers and hostile tests

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Registry | `AfterBase` filter, tie rule, base with no time, `All` match | `TestClaimTouchOrderIsTheFinalizeTime`; conformance cases "touch of the base and the finalize time of a touch", "touch of every address after the base" |
| Registry | `NoteCommitted` reads the stored finalize time and refuses a version that did not commit | `TestNoteCommittedTakesTheStoredFinalizeTime`, `TestNoteCommittedRefusesAVersionThatDidNotCommit` |
| Registry | `checkBase` identity check | `TestClaimBadWorkspaceOrBase` (another version, another workspace) |
| Store write | `ValidateClaimTouch` in `AddClaimTouch` (memory, SQLite, PostgreSQL) | conformance case "hostile store transactions" |
| Store read | `ValidateClaimTouch` in `Touches` | `TestDamagedClaimTouchFailsClosed` (PostgreSQL) |
| Schema | CHECK `finalized_at_ms > 0` | `TestClaimTouchTableRefusesATouchWithNoFinalizeTime` (PostgreSQL) |
| Restore | `deriveClaimTouches` | restore conformance case "a restore keeps the touched-base check of the apply claims" |
| End to end | the route after two merges | `TestClaimMergeHistory` step "refuse a claim on a stale base", "accept a claim on the current version" |

## Risks

- A claim on a base before a restore is refused for every address, also an address that no later version changed. The caller plans again from the current version. This is the fail-closed choice.
