## 1. Limiter

- [x] 1.1 Route each refused revoke by grant ID through the shared denial limiter, with a fixed cause code in the key, in `internal/api/server/access.go`. Check: `TestRevokeGrantRefusalsGoThroughTheDenialLimiter` (25 refusals of one cause write 1 denied entry) and `TestRevokeGrantRefusalCausesKeepTheirOwnEntry` fail when the call or the cause code is removed.
- [x] 1.2 Keep the denied entry of each layer. Check: `TestRevokeGrantRefusesAnIDThatIsNotAGrantID`, `TestRevokeUnknownGrantWritesAnEntry`, `TestRevokeByIDServeRefusesAnIDThatIsNotAGrantID` and `TestRevokeByIDServeWritesTheSameEntryForAnObjectWithNoGrantActions` read the denied entry, and fail when the record of their layer is removed. The hostile table checks that no reason holds the request text.

## 2. Docs

- [x] 2.1 Name the refused revoke by grant ID in `docs/guides/audit-log.md`. Check: `make docs-lint`.
