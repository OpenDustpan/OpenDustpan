## 0. Confirm against the code

- [ ] 0.1 Confirm `internal/removalalertsvc/removalalertsvc.go` has the `Config` ports Outbox, Audit, Logger and Now, and the `alert` function.
- [ ] 0.2 Confirm `pkg/notify/notify.go` has `MembershipMassRemoval` and `Types()`.
- [ ] 0.3 Confirm `internal/api/server/principals.go` `disablePrincipal` calls the disable method of the principal service in `pkg/principal/service.go`.
- [ ] 0.4 Confirm the change keep-two-working-break-glass is on main.
- [ ] 0.5 Confirm `internal/api/server/server.go` `Config` (line 59), `Handler` (line 248) and `newHandlerFields` (line 343) have no field for a notice service.
- [ ] 0.6 Confirm `pkg/dustpan/area_installation.go` `newServerHandler` (line 97) passes no notice service, and `serverHandlerInputs` (line 37) has no outbox field.

## 1. Failing tests first

- [ ] 1.1 `pkg/notify/notify_test.go`: `Types()` holds `break-glass.disabled`.
- [ ] 1.2 NEW `internal/removalalertsvc/breakglass_disable_test.go`: table of hostile inputs (empty actor, account that is not break-glass, invalid attribute), the notice content, the audit entry, a failing outbox.
- [ ] 1.3 NEW `internal/api/server/break_glass_disable_notice_test.go`: a disable sends one notice to the administrators, a refused disable sends none, a failed notice keeps the disable. With a nil `BreakGlassDisableNotice`, a disable of a break-glass account answers 500 and stores no disable.
- [ ] 1.4 `e2e/break_glass_test.go`, in `runNoWorkingBreakGlassOnStore`. Disable one of two accounts. Then `GET /api/audit/entries?organization=@server` holds one entry of action `principal:break-glass-disable-notice`, outcome success, with the account as object. After the refused disable of the last account, no second entry exists. This step shows that a disable through the real binary sends the notice.

## 2. Build

- [ ] 2.0 Preflight. 30 files hold a literal of `server.Config`: 28 untagged and 2 with the build tag `e2e`. That is more than 10 files, so a mechanical struct-field preflight lands the NEW field `BreakGlassDisableNotice` first. The preflight is the type change plus a `go fix -fixtool` rewrite with spec-compiler `tools/fillfield`. The rewrite fills each non-empty literal with the zero value, untagged and with `-tags e2e`. It has no change of behavior. After it is on main, this change drops those files from its touches, with two exceptions. `pkg/dustpan/area_installation.go` stays a touch. A test file whose handler disables a break-glass account and expects 200 sets a real `BreakGlassDisableNotice`, so it stays a touch. On main the candidates are `internal/api/server/principals_test.go`, `internal/api/server/access_test.go` and `internal/api/server/routes_test.go`. They hold a literal, and `rg -l -i 'break-glass|BreakGlass' internal/api/server/*_test.go | xargs rg -l '/disable'` lists them. Count: `rg -l --type go '(serverapi|server)\.Config\{' .` gives `e2e/coverage_server.go`, `e2e/coverage_signin.go` (tag `e2e`), `pkg/dustpan/area_installation.go` and 27 test files in `internal/api/server/`. A branch that adds a literal later runs the same rewrite again.
- [ ] 2.1 Add the NEW const `BreakGlassDisabled` to `pkg/notify/notify.go` and to `Types()`.
- [ ] 2.2 Add the NEW const `ActionBreakGlassDisableNotice` to `pkg/principal`.
- [ ] 2.3 NEW `internal/removalalertsvc/breakglass_disable.go`.
- [ ] 2.4 `internal/api/server/server.go`: add the NEW field `BreakGlassDisableNotice *removalalertsvc.DisableNotice` to `Config` (if the preflight did not add it). Add the NEW field `breakGlassNotice *removalalertsvc.DisableNotice` to `Handler`. Set `breakGlassNotice: cfg.BreakGlassDisableNotice` in `newHandlerFields`.
- [ ] 2.5 `pkg/dustpan/area_installation.go`: add the NEW field `outbox notify.Outbox` to `serverHandlerInputs`, and the NEW function `outboxOf(st notify.SinkStore) notify.Outbox`. Do not merge the outbox into `audit.Store`.
- [ ] 2.6 `pkg/dustpan/area_installation.go`, `newServerHandler`. When `in.outbox` is not nil, call `removalalertsvc.NewDisableNotice(removalalertsvc.Config{Log: nil, Members: nil, Outbox: in.outbox, Audit: in.extras.audit, Logger: in.logger, Now: in.now, Limits: nil})`. Return its error. Set `BreakGlassDisableNotice` in the `serverapi.Config` literal.
- [ ] 2.7 `pkg/dustpan/dustpan.go`: set `outbox: outboxOf(cfg.sinks.store)` in the `serverHandlerInputs` literal.
- [ ] 2.8 `internal/api/server/principals.go`, `disablePrincipal`: for a break-glass target, refuse before the store write when `h.breakGlassNotice` is nil. Call `Notify` after the disable is stored.

## 3. Side effects

- [ ] 3.1 `docs/guides/break-glass-accounts.md`: name the notice, its recipients and where to read it.
- [ ] 3.2 The API description and the clients need no change: no route changes. Run `make generate` and confirm a clean diff.

## 4. Definition of done

- [ ] 4.1 `make check` passes with zero findings.
- [ ] 4.2 `go test -race ./internal/removalalertsvc/... ./internal/api/server/... ./pkg/notify/...` passes.
- [ ] 4.3 `make e2e` passes, with the step of task 1.4.
- [ ] 4.4 The pull request body holds the output of the checks.
