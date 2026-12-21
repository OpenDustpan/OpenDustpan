## 1. The audit chain record (#670 item M10)

- [x] 1.1 Confirm against the code first. Check: the pull request body lists each difference between the first version of this change and main.
- [x] 1.2 Add the conformance cases of `SwapChainRecord` and `UpdateChainRecord` in `pkg/audit/audittest/record_swap.go`: a stale write, one difference in each field, eight concurrent writers, concurrent updates of three fields. Check: `go test ./internal/store/sqlite ./internal/store/postgres -run TestAuditChainConformance` passes, and the four cases fail when the statement compares nothing.
- [x] 1.3 Replace `SaveChainRecord` with `SwapChainRecord` in the port and in both stores. Check: `rg SaveChainRecord --type go` has no match outside the name of a test helper.
- [x] 1.4 Run a lost decision of a start, a restore step and a migration again. Check: `go test ./pkg/dustpan -run 'TestStartKeeps|TestStartCompares|TestStartFailsClosed|TestMaintenanceNote|TestRestoreStep'` and `go test ./pkg/audit -run 'TestMigrationKeeps|TestUpdateChainRecordStops'` pass.

## 2. The limit of an audit entry

- [x] 2.1 Exercise the user agent byte limit through Store.Append on SQLite and PostgreSQL. Verify the exact limit, refusal one byte over it, unchanged chain head, next sequence and chain verification.
- [x] 2.2 Give each other text field of `audit.Entry` a byte limit in `Entry.Validate`. Check: a test walks the fields of the type, sets each one to one byte over its limit and gets `ErrInvalidEntry`, so a new field without a limit fails it. The suite appends such an entry to both stores and finds the head unchanged.

## 3. The lease of a Pulumi update (#670 item M23)

- [x] 3.1 Return the time of the database with the update from `GetUpdate`, in the same statement. Check: a conformance case of `pkg/store/storetest/updates.go` compares it with `DatabaseNow` on both stores.
- [x] 3.2 Decide, start and renew the lease with that time. Check: a test with a process clock one hour ahead and one hour behind gets the same answers for renew, save and complete. It fails when the service reads its own clock.

## 4. Stored sessions and sign-in requests (#670 item M23)

- [ ] 4.1 Return the time of the database with a session and decide its limits with it. Check: a test with a process clock one hour ahead and one hour behind gets the same answers. It fails when the service reads its own clock.
- [ ] 4.2 Do the same for the take of a sign-in request. Check: as 4.1, and an expired request is gone after the take.
- [ ] 4.3 Take the start time of a session and of a sign-in request from the database clock. Check: a session of an instance with a fast clock ends at the same time as one of the other instance.

## 5. Definition of done

- [ ] 5.1 Say in `docs/guides/several-instances.md` which clock decides, and what the operator must keep in sync. Check: `make docs-lint`.
- [ ] 5.2 Confirm the round-trip budgets of `internal/servertest/roundtrips*_test.go`. Check: the budgets of the update and session flows pass. Confirmed by: CI.
- [ ] 5.3 Run the e2e suite. Check: `make e2e`. Confirmed by: CI.
