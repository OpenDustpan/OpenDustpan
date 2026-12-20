## 1. Service

- [x] 1.1 Add the field `LimitGroups` to `gate.ConfigServiceConfig` and the caller to `PutAccessLimit`. Check: `TestPutAccessLimitChecksTheGroupReach` passes, and fails when the check or the nil guard is removed.
- [x] 1.2 Add `limitgroups.Reach`. Check: `TestReachRefusesAnAuthorWhoMayNotManageGroups` passes, and fails when the refusal, the nil authorizer guard or the parse guard is removed.
- [x] 1.3 Wire the check in `pkg/dustpan/gateconfig.go`. Check: `make test-changed` passes.

## 2. Handler

- [x] 2.1 Keep the handler check with a defense-in-depth comment. Check: `TestAccessLimitNamesOnlyManagedGroups` fails when the handler check is removed (the audit reason changes).
- [x] 2.2 Answer 503 and audit a failed decision with the outcome failure. Check: `TestAccessLimitNamesOnlyManagedGroups/the_group_decision_fails` passes, and fails when the failed decision maps to `ErrLimitGroupReach` again.

## 3. Docs and definition of done

- [x] 3.1 Name the 403 and the 503 in `docs/reference/gate-config-api.md` and `docs/guides/state-write-gates.md`. Check: `make docs-lint` passes.
- [x] 3.2 Regenerate the SDK surface. Check: only `api.txt` changes.
- [x] 3.3 Run `make test-changed`. Check: exit 0.
- [ ] 3.4 Run `make check` with zero findings. Left open: CI runs it on the pull request.
