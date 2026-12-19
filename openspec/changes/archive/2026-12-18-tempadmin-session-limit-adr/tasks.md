## 1. Record the owner decision

- [x] 1.1 Write `docs/adr/0425-the-temporary-administrator-session-limit-is-a-setting.md` with a "Changes:" item for ADR 245 decision 10. Check: `make docs-lint` passes.
- [x] 1.2 Add the reverse "Changed by:" item to ADR 245 and run `make adr-index` and `make adr-decisions`. Check: `adr-index: 376 ADRs, the links and the index are correct`.
- [x] 1.3 Confirm that the code matches each decision. Check: `go test -run 'TestTempAdmin|TestHostIssuerSessionLimit' ./pkg/tempadmin/ ./pkg/accesstoken/` passes.
