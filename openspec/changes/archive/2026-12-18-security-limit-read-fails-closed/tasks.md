## 1. Failing tests

- [x] 1.1 Session layer: a hostile table of reader answers (error, zero, negative, out of the bounds, not whole seconds) refuses the break-glass session and calls the recorder once (`TestBreakGlassLimitFailsClosed`). A reader with no recorder is refused (`TestSetBreakGlassLimitNeedsARecorder`).
- [x] 1.2 Handler layer: a break-glass passkey sign-in with an unread limit answers 503 `break-glass.limit-unavailable` with no cookie (`TestPasskeySignInBreakGlassLimitUnread`).
- [x] 1.3 Wiring layer: the recorder writes one valid audit entry with fixed text and one ERROR line; a failed append writes a second ERROR line and counts (`TestBreakGlassLimitFailedRecords`, `TestBreakGlassLimitFailedAppendFails`). The removal alert off writes a WARN line (`TestRemovalAlertOffIsLogged`).
- [x] 1.4 Removal alert service: a reader error and each value outside the bounds fail closed with `ErrLimitsUnread`, no alert, the removals counted, one audit entry and one ERROR line (`TestRecordFailsClosedWhenTheReaderFails`, `TestRecordLimitsOutsideTheBounds`, `TestRecordAlertsAfterTheReadWorksAgain`, `TestRecordCountsWhenTheEntryOfTheFailedReadFails`).

## 2. Implementation

- [x] 2.1 `pkg/session`: `ErrBreakGlassLimitUnread`, `ActionBreakGlassLimitUnread`, `SetBreakGlassLimit(read, failed)`, `BreakGlassMaxLength` with an error, and `Authenticate` refuses on the error.
- [x] 2.2 `internal/api/server`: the passkey sign-in answers 503 with the new code `break-glass.limit-unavailable` (catalog, catalog line, API description and Go client golden from their generators).
- [x] 2.3 `pkg/dustpan`: the recorder of a failed read, and the WARN line of the removal alert that is off.
- [x] 2.4 `internal/removalalertsvc`: `ErrLimitsUnread`, the count over 24 hours, the audit entry and the ERROR line.
- [x] 2.5 Docs: the break-glass guide, the principals guide and the passkeys API reference.

## 3. Check

- [x] 3.1 Each new guard fails a test when removed (mutation table in the pull request).
- [x] 3.2 `make test-changed` passes.
