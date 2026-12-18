## 1. Test the cover check of the transaction against the reach setting

- [x] 1.1 `TestMemberAddInTransactionCoverObeysReachSetting` in `pkg/access` passes, and fails when the reach snapshot of the service copy is replaced with `FixedSettings(true)`. Check: `go test -race -run TestMemberAddInTransactionCoverObeysReachSetting ./pkg/access/`.
