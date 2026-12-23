# Tasks

- [x] 1.1 SECURITY. One package decides who sees the name of a principal, and hides it when it does not know the caller. Check: `TestNameOfAPrincipal`, `TestManualKeepsTheRefusal`.
- [x] 1.2 SECURITY. The adapters of the CLIs use it for each field and each error text. Check: `TestJobTokenReadsNoNameOfAPerson`, `TestJobTokenStartMeetsAManualLockWithNoName`, `TestJobTokenSeesTheJobOfALock`, `TestJobTokenWritesUnderALockWithNoName`, `TestJobTokenSeesTheJobOfAnUpdate`, `TestWriteErrorHidesTheHolder`, `TestJobTokenRestoreNamesNoHolder`, `TestJobTokenListsNoFenceWriter`.
- [x] 1.3 SECURITY. The claims of a workspace use it. Check: `TestClaimListNamesNoPersonToAJob`, `TestClaimNameOf`.
- [x] 1.4 OpenTofu shows the lock of a person to a job without the login. Check: `TestJobTokenRunsOpenTofu`.
- [x] 1.5 The user documentation says what a job token sees. Check: `make docs-lint`.
