## 1. Recorder

- [x] 1.1 Add `RecordInvalidRecord` and the action `blob:invalid-record` in `internal/scopeaudit/scopeaudit.go`. Check: `TestAuditRecordInvalidRecord` reads the denied entry; `TestAuditRecordInvalidRecordRefuses` sends a put, an operation with a line break, a bad and an empty namespace ID, and fails when the allowlist or the ID check is removed.

## 2. Layers

- [x] 2.1 Record the refusal in `ItemKeyBlobs.KeyOfRecord` and `ItemKeyBlobs.Get` (`pkg/secret/itemkeyblob.go`). Check: `TestItemKeyBlobsKeyOfRecordRefusesARecordWithNoValidBlob` (hostile table), `TestItemKeyBlobsGetRefusesBlobInfoOfAnotherKey`, `TestItemKeyBlobsKeyOfRecordFailsClosedWhenTheRecorderFails` and `TestItemKeyBlobsInvalidRecordAuditEndToEnd`; each fails when the record of its layer is removed.
- [x] 2.2 Record the index refusal and use `KeyOfRecord` in the sealer (`pkg/secret/itemsealer.go`). Check: the suite cases "a record with no blob key is refused and recorded" and "a record that the index refuses is recorded" in `TestItemSealerConformance` on SQLite and PostgreSQL.

## 3. Docs

- [x] 3.1 Describe `blob:invalid-record` in `docs/guides/audit-log.md`. Check: `make docs-lint`.
