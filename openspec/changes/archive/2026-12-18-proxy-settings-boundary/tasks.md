## 1. Failing tests

- [x] 1.1 Add hostile tests for the text, the host and the audit entry at the handler, the service and the domain layer.

## 2. Implementation

- [x] 2.1 Refuse invalid UTF-8 and lone surrogate escapes in the body of a save (`textbody.Refused`).
- [x] 2.2 Add the host syntax check and the URL length limit to `runner.NewProxySettings`.
- [x] 2.3 Write a denied audit entry for each refused save (`Service.RecordRefusedSave`).
- [x] 2.4 Update the guide and the spec.

## 3. Check

- [x] 3.1 Each new guard fails a test when removed.
- [x] 3.2 `make test-changed` passes.
