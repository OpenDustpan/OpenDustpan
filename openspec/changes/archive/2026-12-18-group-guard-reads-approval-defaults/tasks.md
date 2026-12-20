## 1. Port and conformance

- [x] 1.1 Add the conformance case `approval-default-list-every-scope` to `pkg/gate/gatetest`. Check: the case fails on the SQLite store when the adapter returns no default.
- [x] 1.2 Add `ListApprovalDefaultsEveryScope` to `gate.Settings` and implement it in `internal/store/gatestore`. Check: the case passes on SQLite and PostgreSQL 18.

## 2. Guard

- [x] 2.1 Read the approval defaults in `limitgroups.Reader` for an add. Check: `TestDefaultLiftedBy` and `TestDefaultLiftedByFailsClosed` pass, and fail when the read is removed.
- [x] 2.2 Name an approval default by its scope in the refusal of `access.Service`. Check: `TestCheckGroupGrantsNamesTheKindOfTheObject` passes, and fails when the refusal prints an empty ID.
- [x] 2.3 Add the wired rows in `pkg/dustpan/group_limits_internal_test.go`. Check: an add to a group of an approval default is refused, a remove and an administrator's add pass.

## 3. Docs and definition of done

- [x] 3.1 Name the approval defaults in `docs/guides/principals-and-groups.md` and `docs/reference/code-rules.md`. Check: `make docs-lint` passes.
- [x] 3.2 Regenerate the SDK surface with `go run ./cmd/sdksurface -write`. Check: only `api.txt` changes.
- [x] 3.3 Run `make test-changed`. Check: exit 0.
- [ ] 3.4 Run `make check` with zero findings. Left open: CI runs it on the pull request.
