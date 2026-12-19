## 1. Remove the count limit of stack tags

- [x] 1.1 Remove `maxTags` from `pkg/stack/stack.go` and `maxTagCount` from `internal/api/pulumi/pulumi.go`; keep the name and value checks. Check: `go test -race -run 'TestTagBoundaryAgreesWithStackLimits|TestUpdateTagsAcceptsManyTags' ./internal/api/pulumi/ ./pkg/stack/` passes.
- [x] 1.2 Add `stack.TagChangeBatches`, and append one audit entry for each batch in both stores. Check: `go test -race -run TestTagChangeBatchesFitOneEntry ./pkg/stack/` and the store suite case "a tags update of more keys than one entry holds records each key" on SQLite and PostgreSQL pass.
- [x] 1.3 Add the e2e step "stack tag set 70 tags". Confirmed by: CI (the e2e job).
