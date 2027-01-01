# Tasks

- [x] 1. Add `backup.Failure` with the fixed causes, and a table of hostile errors: a driver text, a token, a line break in a name.
- [x] 2. Store its text in the row. Write the log line with the backup ID, the cause and the text.
- [x] 3. Give the pre-backup step of a restore the text with the cause. Compare the live data before and after such a stop on both stores.
- [x] 4. Write the audit entry in the transaction that ends the row, with conformance cases for both ends on both stores.
- [x] 5. Add `LastGoodBackup` to the port with conformance cases: none, a failed one, one before a restore, two good ones, after a restore of an older backup.
- [x] 6. Add the three metric families and wire them.
- [x] 7. Show with a test that a backup starts and succeeds after a failed one.
- [x] 8. Add the alert rules, the causes, the texts and the audit entry to the guides. Name the list route for the state of the last backup.
- [x] 9. Add the restore text to the e2e suite.
- [x] 10. Name the workspace for damaged bytes at the start, in the middle and at the end of a state.
- [x] 11. Name a purge that ran while the backup ran, and correct the guide of deleted units.
- [x] 12. Add conformance cases for a deleted workspace with several versions, a rollback, a client-encrypted state and a missing blob.
