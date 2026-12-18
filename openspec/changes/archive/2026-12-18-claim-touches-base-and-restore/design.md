## Context

The claim registry refuses a claim whose base is stale. The merge path records the addresses that each claim-bound commit changed as a touch of the workspace. The check compared each touch with the claim, but not with the base, and a restore left no touch.

## Decisions

1. **Serial on the touch.** `ClaimTouch` holds `Serial`. The merge passes the committed version, and `NoteCommitted` takes its serial. A touch counts for a base when `touch.Version != base.ID && touch.Serial >= base.Serial` (`ClaimTouch.AfterBase`).
2. **Touch of every address.** `ClaimTouch.All` matches each address. Only the restore writes it, with no address.
3. **Restore.** `deriveClaimTouches` (each dialect) inserts, in the swap transaction, one row for each workspace with a current version: `seq` 1, the current version, its serial, `[]` and `all_addresses` true. The table is empty after the swap. One statement, so the round-trip model of the restore gets one more round trip.
4. **Validation.** `ValidateClaimTouch` runs in the memory store and in both SQL stores before the write, and in both SQL stores on each read. The table CHECK refuses a negative serial.
5. **Base read.** `checkBase` returns the base version and refuses an answer of another version or another workspace.

## Layers and hostile tests

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Registry | `AfterBase` filter, tie rule, `All` match | conformance cases "touch at or before the base is not stale", "touch of every address after the base" |
| Registry | `checkBase` identity check | `TestClaimBadWorkspaceOrBase` (another version, another workspace) |
| Store write | `ValidateClaimTouch` in `AddClaimTouch` (memory, SQLite, PostgreSQL) | conformance case "hostile store transactions" |
| Store read | `ValidateClaimTouch` in `Touches` | `TestDamagedClaimTouchFailsClosed` (PostgreSQL) |
| Schema | CHECK `serial >= 0` | `TestClaimTouchTableRefusesANegativeSerial` (PostgreSQL) |
| Restore | `deriveClaimTouches` | restore conformance case "a restore keeps the touched-base check of the apply claims" |
| End to end | the route after two merges | `TestClaimMergeHistory` step "refuse a claim on a stale base", "accept a claim on the current version" |

## Risks

- A claim on a base before a restore is refused for every address, also an address that no later version changed. The caller plans again from the current version. This is the fail-closed choice.
