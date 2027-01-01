## 1. Failing tests first

- [x] 1.1 SECURITY. Add the cases of the port: one pass for each record, parallel issues, the age and the unknown record. Check: go test ./internal/store/sqlite ./internal/store/postgres -run Gate passes.
- [x] 1.2 SECURITY. Test the age in the service alone. Check: go test ./internal/gatepasssvc -run TestIssueRefuses passes.
- [x] 1.3 Test the answer and the audit entry of each error. Check: go test ./internal/api/decisionrecord -run TestIssueBreakGlass passes.

## 2. Build

- [x] 2.1 Add the unique index and the insert that stores no second row to both dialects.
- [x] 2.2 Check the record and its age in the transaction of the issue and in the service.
- [x] 2.3 Add the error codes `gate.pass-issued` and `gate.record-too-old`.

## 3. Definition of done

- [x] 3.1 Update the API description, the clients and the guide.
- [x] 3.2 Add the second request to the e2e step of the break-glass.
- [x] 3.3 SECURITY. Each guard has a removal test.
