## 1. Address with the ID

- [x] 1.1 Add `namespace.HasIDForm`. Check: `go test -run TestHasIDForm ./pkg/namespace`.
- [x] 1.2 Resolve the namespace of each install route by ID or by name in `internal/api/tfe/registry.go`, `internal/api/tfe/registry_modules.go` and `internal/api/tfe/mirror.go`. Removal tests: `TestRegistryAddressWithNamespaceIDHostile` and `TestRegistryStoredNameWithIDForm`. Denial entry test: `TestRegistryAddressWithNamespaceIDDenied`. Check: `go test -run Registry ./internal/api/tfe`.
- [x] 1.3 Require the store that finds a namespace by ID in `pkg/dustpan/registry.go`. Removal tests: `TestNewHandlerNeedsRegistryNamespaces` and `TestRegistryProtocol_NeedsIssuerStore`. Check: `go test -run Registry ./internal/api/tfe ./pkg/dustpan`.
- [x] 1.4 Refuse a new name with the form of an ID in the create handler, `pkg/namespace` and `pkg/access`. Removal tests: `TestNamespaceCreateRefusesIDForm`, `TestNewNameRefusesIDForm` and `TestCreateNamespaceRefusesIDForm`. Check: `go test -run IDForm ./internal/api/server ./pkg/namespace ./pkg/access`.
- [x] 1.5 Compare the ID of the address in each service read. Removal test: `TestReadsCompareTheNamespaceID`. Denial entry test: `TestRegistryAddressWithMovedNamespace`. Check: `go test -run 'NamespaceID|MovedNamespace' ./internal/registry/service ./internal/api/tfe`.
- [x] 1.6 Do not take an ID as a name in the host check. Test: `TestRegistryHostGateWithNamespaceID`. Check: `go test -run HostGate ./internal/api/tfe`.

## 2. Reach the user

- [x] 2.1 Add the section "Use an address that never changes" to `docs/guides/private-registry.md`. Check: `make docs-lint`.
- [ ] 2.2 Install a provider with `tofu init` from the address with the ID in `e2e/registry_test.go` (step "registry init with the namespace ID"). Check: `go test -tags e2e -run TestRegistryTofuInit ./e2e`. Confirmed by: CI.

## 3. Definition of done

- [ ] 3.1 Pass the full check. Check: `make check`. Confirmed by: CI.

## 4. Namespace ID publication

- [x] 4.1 Record RFC 153 first and ADR 473 with the owner decision. Check the ADR index.
- [x] 4.2 Publish a provider and module under the ID of Team_A. Check TestPublishByNamespaceID including refusal and retry.
- [x] 4.3 Check exact denial audit and identity guards on both version routes.
- [x] 4.4 Run TestRegistryTofuInit and TestRegistryModuleTofuInit with Team_A on SQLite.
- [ ] 4.4a Repeat on PostgreSQL.
- [x] 4.5 Run make docs-lint and make openspec-validate.
- [ ] 4.6 Confirm a full e2e run.
