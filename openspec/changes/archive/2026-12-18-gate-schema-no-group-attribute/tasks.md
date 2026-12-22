## 1. Test

- [x] 1.1 Add `TestNoSchemaReachesAGroupThroughAnAttribute` in `pkg/gate/cedargo/schema_groups_internal_test.go`. Check: it passes on main, and fails with a `Group` field in the access context and with a `Set<Principal>` field in the group `state`.
- [x] 1.2 Add `TestGroupReachesFindsEachShape` with one hostile schema for each shape. Check: each hostile case gives one finding.

## 2. Definition of done

- [x] 2.1 Run `golangci-lint run ./pkg/gate/cedargo/...` and `make test-changed`. Check: zero findings.
- [ ] 2.2 Run `make check` with zero findings. Left open: CI runs it on the pull request.
