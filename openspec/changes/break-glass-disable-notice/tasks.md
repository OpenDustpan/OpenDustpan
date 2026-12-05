## 0. Confirm against the code

- [ ] 0.1 Confirm `internal/removalalertsvc/removalalertsvc.go` has the `Config` ports Outbox, Audit, Logger and Now, `ErrMissingDependency` and the `alert` function.
- [ ] 0.2 Confirm `pkg/notify/notify.go` has `MembershipMassRemoval` and `Types()`.
- [ ] 0.3 Confirm `internal/api/server/principals.go` `disablePrincipal` (line 1053) calls `switchPrincipal` (line 1018), which reads the target at line 1025.
- [ ] 0.4 Confirm the change keep-two-working-break-glass is on main.
- [ ] 0.5 Confirm `internal/api/server/server.go` `Config` (line 59), `Handler` (line 248) and `newHandlerFields` (line 343) have no field for a notice service.
- [ ] 0.6 Confirm `pkg/dustpan/area_installation.go` `newServerHandler` (line 97) passes no notice service, and `serverHandlerInputs` (line 37) has no outbox field.
- [ ] 0.7 Confirm `*principal.Service` has `GetPrincipal` (`pkg/principal/service.go:203`) and `CountWorkingBreakGlass` (`pkg/principal/service.go:341`). Confirm `principal.ParseKind` (`pkg/principal/principal.go:127`).

## 1. Failing tests first

- [ ] 1.1 `pkg/notify/notify_test.go`: `Types()` holds `break-glass.disabled`.
- [ ] 1.2 NEW `internal/removalalertsvc/breakglass_disable_test.go`. One table. The reader, the outbox and the audit store are mocks. Each row sets what each mock returns. Rows:
  - Boundary: an account ID with no `prn-` prefix, with a `/`, and of 65 bytes. Each is refused, with no read and no notice.
  - Boundary: the actor kind `robot` is refused. The empty actor kind gives `unknown`.
  - Boundary: an empty actor ID, an actor ID with CR or LF, and an actor ID of 257 bytes. Each is refused.
  - Encode: the reader returns a display name with CR, LF and `<b>`. The summary equals the fixed template and holds no part of the name.
  - Object check: the reader returns `BreakGlass` false. The result wraps ErrNoticeRefused, and no notice is appended.
  - Object check: the reader returns a zero `DisabledAt`. The result wraps ErrNoticeRefused, and no notice is appended.
  - Fail closed: the read fails, the count fails, the outbox fails, and the audit write fails. Each result wraps ErrNoticeFailed and the cause.
  - Each refusal and failure row checks one audit entry of outcome failure with its reason. It also checks one Warn log line with the account ID and the cause.
  - Limit: the success row checks one notification with the five keys `principal.id`, `actor.kind`, `actor.id`, `working.remaining` and `disabled.at` only. It checks the summary, the recipients, the severity and one success entry.
  - Constructor: `NewDisableNotice` with a nil reader, and with each nil port, returns ErrMissingDependency.
- [ ] 1.3 NEW `internal/api/server/break_glass_disable_notice_test.go`. Rows:
  - A disable of one of two working break-glass accounts sends one notice to the administrators.
  - A refused disable sends no notice.
  - A disable of a person that is not break-glass sends no notice.
  - The read of the target fails. No disable is stored, and one failure entry exists.
  - The stored kind of the target is `robot`. The answer is 500, no disable is stored, and one failure entry has the reason `principal.invalid`.
  - A nil `BreakGlassDisableNotice`: a disable of a break-glass account answers 500. No disable is stored. One failure entry has the action `server:manage-principals` and the reason `principal.break-glass-notice-unavailable`.
  - A `Notify` failure: the answer is 500 and the disable stays stored. Only the failure entry of the notice exists, with no second route entry.
- [ ] 1.4 `pkg/dustpan`: a test of `newServerHandler` with a nil outbox. One Warn log line exists, and `BreakGlassDisableNotice` is nil.
- [ ] 1.5 `e2e/break_glass_test.go`, in `runNoWorkingBreakGlassOnStore`. Disable one of two accounts. Then `GET /api/audit/entries?organization=@server` holds one entry of action `principal:break-glass-disable-notice`, outcome success, with the account as object. After the refused disable of the last account, no second entry exists.

## 2. Build

- [ ] 2.0 Preflight. A mechanical struct-field preflight lands the NEW field `BreakGlassDisableNotice *removalalertsvc.DisableNotice` of `server.Config` first. It has no change of behavior. The edit is the same in each literal: add the line `BreakGlassDisableNotice: nil,` as the last field. The literals on main (`git grep -c -E '(serverapi|server)\.Config\{' -- '*.go'`) are 47 in 30 files:
  - `e2e/coverage_server.go` (1) and `e2e/coverage_signin.go` (1), with the build tag `e2e`.
  - `pkg/dustpan/area_installation.go` (1).
  - In `internal/api/server/`: `access_test.go` (1), `agent_connection_test.go` (1), `audit_chain_test.go` (1), `audit_sinks_test.go` (1), `backups_test.go` (2), `checkpoints_test.go` (1), `deleted_test.go` (1), `devsignin_test.go` (1), `firstadmin_test.go` (1), `forbidden_test.go` (1), `gate_config_test.go` (1), `githost_fixture_test.go` (1), `instances_test.go` (1).
  - In `internal/api/server/`: `ip_allowlist_test.go` (1), `maintenance_test.go` (2), `metrics_test.go` (1), `namespaces_list_test.go` (2), `namespaces_test.go` (1), `preferences_test.go` (1), `principals_test.go` (3), `restores_test.go` (5), `routes_test.go` (4), `sessionpolicy_test.go` (1), `settings_test.go` (1), `signin_test.go` (2), `store_checks_test.go` (1), `upgrade_test.go` (5).
  - Verify: `golangci-lint run ./...` reports no exhaustruct finding, and `go vet -tags e2e ./e2e/...` passes.
  - A branch that adds a literal later adds the same line.
  - After the preflight is on main, this change keeps `pkg/dustpan/area_installation.go` as a touch. It also keeps each test file whose handler disables a break-glass account and expects 200. On main the candidates are `principals_test.go`, `access_test.go` and `routes_test.go` in `internal/api/server/`.
- [ ] 2.1 Add the NEW const `BreakGlassDisabled` to `pkg/notify/notify.go` and to `Types()`.
- [ ] 2.2 Add the NEW const `ActionBreakGlassDisableNotice` to `pkg/principal`.
- [ ] 2.3 Add the three NEW codes `principal.break-glass-notice-failed`, `principal.break-glass-notice-refused` and `principal.break-glass-notice-unavailable` to `internal/errcode/catalog_principal.go`, with their specs.
- [ ] 2.4 NEW `internal/removalalertsvc/breakglass_disable.go`: `BreakGlassReader`, `ErrNoticeRefused`, `ErrNoticeFailed`, `DisableNotice`, `NewDisableNotice` and `Notify`, as the design gives them.
- [ ] 2.5 `internal/api/server/server.go`: add the NEW field `breakGlassNotice *removalalertsvc.DisableNotice` to `Handler`. Set `breakGlassNotice: cfg.BreakGlassDisableNotice` in `newHandlerFields`.
- [ ] 2.6 `internal/api/server/principals.go`, `disablePrincipal`: give it its own body, and keep `switchPrincipal` for the enable. Read the target and parse its kind before the store write. Refuse a failed read and an unknown kind. For a break-glass target, refuse before the store write when `h.breakGlassNotice` is nil. Call `Notify` after the disable is stored.
- [ ] 2.7 `internal/api/server/principals.go`: `classifyBreakGlass` (line 1382) maps ErrNoticeRefused and ErrNoticeFailed to their codes. `servePrincipalChange` (line 493) writes no route failure entry for an error that wraps one of them.
- [ ] 2.8 `internal/api/server/audit.go`, `refusalReason` (line 57): map the NEW unavailable error to `principal.break-glass-notice-unavailable`, and the unknown kind to `principal.invalid`.
- [ ] 2.9 `pkg/dustpan/area_installation.go`: add the NEW field `outbox notify.Outbox` to `serverHandlerInputs`, and the NEW function `outboxOf(st notify.SinkStore) notify.Outbox`. Do not merge the outbox into `audit.Store`.
- [ ] 2.10 `pkg/dustpan/area_installation.go`, `newServerHandler`: when `in.outbox` and `in.principals` are not nil, call `removalalertsvc.NewDisableNotice` with the config of the design and `in.principals`. Return its error. Set `BreakGlassDisableNotice` in the `serverapi.Config` literal. When `in.outbox` is nil, write the one Warn line of the design.
- [ ] 2.11 `pkg/dustpan/dustpan.go`: set `outbox: outboxOf(cfg.sinks.store)` in the `serverHandlerInputs` literal (line 3206).

## 3. Side effects

- [ ] 3.1 `docs/guides/break-glass-accounts.md`: name the notice, its recipients, where to read it, and the Warn line at startup.
- [ ] 3.2 Run `make generate`. The three NEW codes change `internal/api/apidesc/openapi.json`, `internal/clientgen/golang/testdata/golden/models.go.golden` and `internal/errcode/testdata/catalog/principal.txt`. Commit the output of the generators. Never edit these files by hand.

## 4. Definition of done

- [ ] 4.1 `make check` passes with zero findings.
- [ ] 4.2 `go test -race ./internal/removalalertsvc/... ./internal/api/server/... ./pkg/notify/... ./pkg/dustpan/...` passes.
- [ ] 4.3 `make e2e` passes, with the step of task 1.5.
- [ ] 4.4 The pull request body holds the output of the checks.
