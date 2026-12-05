## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file and line on the current main. Record each difference in the pull request body before the first test. Check: the body lists the differences, or says there are none.
- [ ] 0.2 Read the depguard rules of `.golangci.yml` for `internal/cli` and `pkg/dustpan`. Decide where `Transport` lives (design, "Structure"). Check: the pull request body names the package and the rule that allows the import.
- [ ] 0.3 List every caller that opens a PostgreSQL store with a weaker mode: `rg -n 'dustpan\.OpenStore\(' --glob '*.go'` and `rg -n 'sslmode=' --glob '*.go' --glob '*.sh'`. Check: the pull request body lists them; task 2.5 changes each one.

## 1. Failing tests first

- [ ] 1.1 Add `TestTransportOfClassifiesEachHost` in the NEW file `internal/store/postgres/transport_test.go`: a table with `verify-full`, `verify-ca`, `require`, `require` with `sslrootcert`, `disable`, a Unix socket host, `allow`, `prefer`, no `sslmode`, `PGSSLMODE=prefer` with no `sslmode` in the URL, `PGSSLMODE=verify-full` with no `sslmode` in the URL, `sslrootcert=system` with `sslmode=require`, `sslnegotiation=direct` with no `sslmode`, two hosts where one is `disable`, and a hand-made `pgconn.Config` with an unknown TLS shape. Set the environment with `t.Setenv` in subtests that do not run in parallel. Check: the test fails to build on main (no `TransportOf`).
- [ ] 1.2 Add `TestOpenRefusesAFallbackTransport` in `internal/store/postgres/transport_test.go`. It calls `postgres.Open` with `sslmode=prefer`, `allow` and no `sslmode` against an address that accepts no connection. Check: it fails on main (main tries to connect and returns a connection error, not `ErrTransportFallback`).
- [ ] 1.3 Add `TestOpenStoreRefusesAnInsecureTransport` in `pkg/dustpan/builtin_stores_test.go`: `disable`, `require`, `verify-ca` and a Unix socket without `WithStoreInsecureTransport`, each refused before a connection; with the option, the open goes on to connect. Check: it fails to build on main.
- [ ] 1.4 Add `TestCheckDatabaseTransport` in the NEW file `internal/cli/dbtransport_test.go`: a table of each mode with and without the setting, and the exact error text of the spec. Check: it fails to build on main.
- [ ] 1.5 Add `TestServeRefusesAnInsecureDatabase` and `TestServeWarnsWithTheInsecureSetting` in `cmd/opendustpan` (next to the tests of the plain HTTP refusal), and `TestDoctorAgreesWithServeOnTheDatabase` next to the doctor tests. Check: each fails on main.
- [ ] 1.6 Add the settings rows to the tests of the settings resource (`cmd/opendustpan/settings_resource_test.go`): `database.postgres.tlsMode` and `database.allowInsecureTransport` in the GET answer, and 409 for a PATCH of each. Check: they fail on main.
- [ ] 1.7 Add the lines of each NEW error code in `internal/errcode/testdata/catalog/`. Check: `go test ./internal/errcode/ -run TestNewCodesHaveTheirLine -count=1` passes.

## 2. Build

- [ ] 2.1 Write `internal/store/postgres/transport.go` (or the package of task 0.2): `TransportMode`, `Transport`, `ErrTransportFallback`, `ErrTransportUnknown`, `TransportOf` and `ParseTransport` (design decision 4). Check: 1.1 passes.
- [ ] 2.2 SECURITY. Call `TransportOf` in `poolConfig` (`internal/store/postgres/postgres.go`) after `pgxpool.ParseConfig`, and refuse `ErrTransportFallback` and `ErrTransportUnknown` before the pool opens. Check: 1.2 passes.
- [ ] 2.3 SECURITY. Add `dustpan.WithStoreInsecureTransport()` and the check in `dustpan.OpenStore` for a PostgreSQL URL, with the defense-in-depth comment that names the command check. Check: 1.3 passes.
- [ ] 2.4 SECURITY. Add the setting `allow-insecure-database` (`DUSTPAN_ALLOW_INSECURE_DATABASE`, file key `database.allowInsecureTransport`, bool, default `false`, static only, `mayReduceSecurity: true`) to the settings table in `internal/cli/settings.go` and to `ServeFlags` in `internal/cli/serve.go`. Add `cli.CheckDatabaseTransport` in the NEW file `internal/cli/dbtransport.go`. Call it in `serve` before `openStore`, in `host create-temp-admin` before `openStore` (`cmd/opendustpan/host.go`), and in `doctor`. `serve` logs the WARN of design decision 7 at each start with the setting and a weaker mode. Pass `dustpan.WithStoreInsecureTransport()` to `openStore` only when the setting is on. Check: 1.4 and 1.5 pass.
- [ ] 2.5 Pass `dustpan.WithStoreInsecureTransport()` in each test caller of task 0.3 that opens a PostgreSQL URL with `sslmode=disable` (`internal/servertest`, `e2e/harness.go`, `e2e/dbproxy.go` and the tests of `cmd/opendustpan` and `pkg/dustpan`), and pass `--allow-insecure-database` where an e2e test starts the binary with such a URL. Do not change a workflow file: every CI URL already says `sslmode=disable`. Check: `make test-changed` passes, and `go test ./e2e/ -run TestE2E -count=1` passes against a local PostgreSQL.
- [ ] 2.6 Declare the read-only setting `database.postgres.tlsMode` next to the bounds of a PostgreSQL store, with the effective mode, source `default`, `apply` `restart`. Check: 1.6 passes.
- [ ] 2.7 Helm: add `database.allowInsecureTransport` (default `false`) to `deploy/helm/opendustpan/values.yaml` and `values.schema.json`, map it to `DUSTPAN_ALLOW_INSECURE_DATABASE` in the deployment template, refuse the variable in `server.extraEnv`, and add `ci/refused/extraenv-allow-insecure-database.yaml` and a golden case with the value `true`. Check: `make chart-lint` passes.
- [ ] 2.8 SECURITY. Prove each layer of the layers table of the design: remove each guard in turn in a local run and see its test fail. Check: the pull request body lists each guard and the test that failed.

## 3. Docs

- [ ] 3.1 `docs/reference/configuration.md`: the setting, its variable and file key, and the modes it allows. `docs/reference/settings-api.md`: the two keys. `docs/guides/install.md`: one paragraph on `sslmode=verify-full`, `sslrootcert` for a private CA, and the setting for a local test database. `docs/reference/helm-values.md`: the value. Check: `make docs-lint` passes, and the docs test that runs each command of the docs passes.

## 4. Side effects (computed from main)

- [ ] 4.1 Regenerate the files that list the settings and the error codes with their generators (`make generate`, `make clients-generate` if the API description changes). Check: the generators leave no diff after a second run.
