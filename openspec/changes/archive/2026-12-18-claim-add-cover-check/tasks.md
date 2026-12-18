## 1. Cover rule of the claim add

- [x] 1.1 The applier runs the cover check of each add in the write transaction, refuses the group with an audit entry on a refusal or an error, and refuses each add with no check. Check: `go test -run 'TestApplierCover|TestApplierRefusesASubjectThatChanged' ./internal/store/groupclaims/` passes and fails when the rule is removed.
- [x] 1.2 The SQL stores give the subject, the reads of the transaction and take the cover check. Check: `go test -run TestGroupClaims ./internal/store/sqlite/` passes.
- [x] 1.3 The server wires the check of the access service. Check: `go test -run TestSignInRefusesAClaimAddThatGivesMoreReach ./pkg/dustpan/` passes and fails when the wiring gives a check that allows.
- [x] 1.4 The guide `docs/guides/principals-and-groups.md` names the reason. Check: `make docs-lint` passes.
