## 0. Confirm against the code first

- [ ] 0.1 Read each fact of the design "Context" at its file and line on the current main, and confirm that `opendustpan dev` resolves the serve settings (flag, environment variable, file). Record each difference in the pull request body. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Test the static key in `internal/cli` and `cmd/opendustpan`: flag, environment variable and file key, the precedence, and a value that is not a boolean. Check: fails on main: the key is not declared.
- [ ] 1.2 Test the lock through the real static layer, not a fake: in `internal/cli`, `cli.Resolve` of `ServeSettings()` with `--fresh-auth-enabled`, `DUSTPAN_FRESH_AUTH_ENABLED` and the file key, then `cli.NewStaticLayer`, gives `freshAuthEnabled` with the source and the flag, variable or file key, as `TestIPAllowlistsFlagIsTheStaticLockOfTheSwitch` does; a start that sets nothing gives no lock. In `internal/api/server`, a settings handler with that real layer shows `locked: true` and the source on `GET`, and gives the locked error that names `--fresh-auth-enabled` on a `PATCH` of the key. The existing `TestFreshAuthEnabledShowsAStaticSource` (`internal/api/server/settings_test.go`) uses the fake layer `settingtest.StaticMap` and passes on main; this task adds the path from the flag, the variable and the file key to the lock. Check: fails on main: `ServeSettings()` declares no `fresh-auth-enabled`, so the real layer has no value for `freshAuthEnabled`.
- [ ] 1.3 Test the handler with no console sign-in (hostile table; rows for `opendustpan serve` with no provider and no `--public-url` that the sign-in accepts (HTTPS, or HTTP on localhost or a loopback address), and for an SDK embedder): on to off gets 403 `mfa.fresh-step-required`, the message names the static key, the setting stays on, an audit entry records the refusal; off to on passes. A test removes the handler check and fails. Check: fails on main: `requireFreshStep` (`internal/api/server/settings.go:579`) returns nil when `h.signIn` is nil.
- [ ] 1.4 Test the service layer: the setting service refuses on to off with no fresh proof and no sign-in wiring, as if the handler did not check. A test removes the service check and fails. Check: fails on main.

## 2. Implementation

- [ ] 2.1 Declare the serve setting `fresh-auth-enabled` (`DUSTPAN_FRESH_AUTH_ENABLED`, file key `freshAuthEnabled`) in `internal/cli`, and give it to the static layer as a lock, as `--ip-allowlists` does. Check: 1.1 and 1.2 pass.
- [ ] 2.2 Change `requireFreshStep` and the setting service as the design says, with a defense-in-depth comment on each check. Check: 1.3 and 1.4 pass.

## 3. Docs and e2e

- [ ] 3.1 Add the row of the key to `docs/reference/configuration.md`, and the recovery path ("restart with `--fresh-auth-enabled=false`") to the guide of the setting. Check: `make docs-lint` passes.
- [ ] 3.2 Add e2e steps: start `opendustpan serve` with no provider and with no `--public-url` (or a `--public-url` with HTTP on a host that is not a loopback address), turn the setting on, and get 403 on the change to off with an access token; then restart with `--fresh-auth-enabled=false`, read the setting as locked, and get the locked error on a `PATCH`. Check: `make e2e` runs the step.
- [ ] 3.3 Run `make check`. Check: zero findings, output in the pull request body.
