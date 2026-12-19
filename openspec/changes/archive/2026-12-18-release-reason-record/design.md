## Layers

| Layer | Code | Hostile test |
| --- | --- | --- |
| Domain check | `runner.CheckReleaseReason` | `TestCheckReleaseReason`: CR, LF, tab, NUL, escape, DEL, right-to-left override, zero width space, line separator, invalid UTF-8, one byte over the limit |
| Boundary | `checkRelease` calls the check before the release; `releaseClaim` writes the denied entry | `TestReleaseClaimRefusesAHostileReason`: 400 `invalid`, no release, no `claim-released` entry, one denied entry with no byte of the reason |
| Encode at use | `runner.SafeReleaseReason` in `recordClaimRelease` and the log line | `TestRecordClaimReleaseCleansTheReason` calls the record with no check before it; `TestSafeReleaseReason` |
| Record | `recordClaimRelease` writes `claim-released` after the release | `TestReleaseClaimRecordsAnotherReason`, e2e `TestCancelClaimedJob` |

The record comes after the release, as for `claim-refused`: an append that
fails answers an error, and the release stays.
