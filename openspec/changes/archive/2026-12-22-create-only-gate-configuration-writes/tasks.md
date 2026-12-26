## 1. Tests first

- [x] 1.1 SECURITY. Add `TestCreateOnlyPutNeverReplaces`, `TestCreateOnlyPutRefusesAnUnclearPrecondition` `TestCreateOnlyPutIsCheckedInTheWrite` and `TestCreateOnlyRefusalLeavesARecord` (it reads the denied audit entry of each refusal) in the NEW file internal/api/server/gate_create_only_test.go. Check: `go test ./internal/api/server -run TestCreateOnlyPut` fails on main and passes after the change.
- [x] 1.2 Add `If-None-Match` to the preflight check in pkg/dustpan/dustpan_test.go. Check: `go test ./pkg/dustpan -run TestCORS` fails without the header in the answer.
- [x] 1.3 Add the create-only steps to e2e/gate_routes_test.go for each kind. Check: `go test -tags e2e ./e2e -run TestGateRoutes` passes on SQLite and PostgreSQL.

## 2. The server

- [x] 2.1 Read the header in internal/api/server/gate_config.go with one helper for the four kinds, and answer 412 and 400 with the NEW codes `gate.object-exists` and `request.if-none-match-invalid`. Check: 1.1 passes.
- [x] 2.2 Add the header to `Access-Control-Allow-Headers` in pkg/dustpan/web.go. Check: 1.2 passes.

## 3. The API description and the clients

- [x] 3.1 Add the shared parameter `IfNoneMatch` and the flag of an operation in internal/api/apidesc. Check: `go test ./internal/api/apidesc/... ./pkg/dustpan -run 'Desc|Header'` passes.
- [x] 3.2 Add the option to the Go and the TypeScript generator in internal/clientgen. Check: `make clients-check` and `make clients-ts-test` pass.

## 4. Docs

- [x] 4.1 Describe the header in docs/reference/gate-config-api.md, docs/reference/api-description.md and docs/guides/approval-rules.md. Check: `make docs-lint` passes.
