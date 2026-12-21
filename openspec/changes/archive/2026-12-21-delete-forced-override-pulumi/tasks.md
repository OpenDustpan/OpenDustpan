## 0. Confirm against the code first

- [x] 0.1 Read each fact of "What main already does" on main. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 `pkg/stack/delete_override_test.go` (NEW): hostile entry actions at the service, the allowed paths, fail closed, and `HasResources`. Check: `go test -race -run 'ForceDelete|HasResources' ./pkg/stack/` passes; on main the package does not build (no `ErrDeleteOverride`, no `HasResources`).
- [x] 1.2 `internal/api/pulumi/delete_override_test.go` (NEW): 403 with a denied entry, the allowed path with its audit action, an empty stack, and the guard without force; a row for `ErrDeleteOverride` in `internal/api/pulumi/errcode_stack_test.go`. Check: `go test -race ./internal/api/pulumi/` passes.

## 2. Implementation

- [x] 2.1 Add `unit:delete-forced` in `pkg/identity/identity.go` (and the catalog count in `pkg/identity/actions_test.go`) and its family in `pkg/access/access.go`. Check: `go test ./pkg/identity/ ./pkg/access/...` passes.
- [x] 2.2 Add `HasResources`, `ErrDeleteOverride` and the check in `ForceDelete` in `pkg/stack/stack.go`. Guard removal tests: removing the check fails `TestForceDeleteOfAStackWithResourcesNeedsTheOverride`; a loose match of the action fails it too; removing the fail-closed read fails `TestForceDeleteFailsClosedWhenItCannotCount`.
- [x] 2.3 Add the check in `internal/api/pulumi/pulumi.go` (`forceDelete`) and the 403 mapping. Guard removal tests: removing the authorization fails `TestForcedDeleteOfAStackWithResourcesNeedsTheOverride` (no denied entry); skipping the resource check fails it too. Denial entry: the same test reads it.

## 3. Docs

- [x] 3.1 `docs/guides/deleted-units.md` (section "Delete a stack that still has resources") and `docs/guides/audit-log.md`. Check: `make docs-lint` passes.

## 4. Definition of done

- [x] 4.1 e2e step `runForcedDeleteRefusal` in `e2e/refusal_test.go`, with `SeedResourcesIn` in `e2e/harness.go`: the maintainer's `pulumi stack rm --force` is refused with the action named and audited, the stack stays, and the admin's deletes. Check: `go test -tags e2e -run TestRefusedActionsAreAudited ./e2e/` passes on SQLite and PostgreSQL.
- [x] 4.2 Usability check: the guide text matches the CLI output of the e2e step.
- [x] 4.3 `make check` reports zero findings. Confirmed by: CI.
- [ ] 4.4 The OpenTofu path. It moves out of this change and stays in #925. The two safe-delete routes are task 2.3.2 of the change `write-state-version-unit-state-follows-trigger-start` (#1211). No change holds these two parts yet: `can-force-delete` in the workspace document (ADR 153 decision 10), and the check of `unit:delete-forced` on `DELETE` of a workspace with resources (ADR 309 decision 3).
