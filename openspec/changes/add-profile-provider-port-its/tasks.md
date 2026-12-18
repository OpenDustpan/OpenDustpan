## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Complete provider conformance in `pkg/profile/provider/providertest`. Run `go test ./pkg/profile/provider/providertest/ -run TestRunProviderConformance -count=1`. The base revision reports no test files.
  - [x] Run Spec, Check, Open, failure and deadline cases against the OIDC adapter. Check the registry for secret literal refusal and message masking with a test adapter.
  - [ ] Test an oversize HTTP answer, status mapping, a non-JSON body, a redirect and the `caCertificates` input when a provider makes an HTTP exchange. No adapter on main makes an HTTP exchange (the OIDC adapter uses a token source), so these cases wait for the first HTTP adapter.
- [x] 1.2 Add `RunRotator` in `pkg/profile/provider/providertest/rotator.go` with each rotator case of the conformance rules: Spec and Check, refused inputs and requests with no credential made, a valid Rotate, one credential for one rotation ID, the current credential kept, full slots that keep the other slots valid, Retire of a gone credential, a failure that leaves the request and the remote system as they were, each error class, and a deadline. A test rotator with a fake remote system passes it in `TestRunRotatorConformance` for 0, 2 and 8 slots, with and without a server-made credential, under goleak. Check: `go test -race ./pkg/profile/provider/providertest/ -run TestRunRotatorConformance -count=1` passes, and the test does not build on main (no `RunRotator`).
- [ ] 1.3 Table tests of the provider egress rules.
  - [x] `pkg/egress/provider_networks_test.go`: `TestCheckProviderNetworksRefusals`, `TestCheckProviderDial` and `TestProviderNetworksWiden`. They refuse link-local, loopback, metadata, reserved and unlisted private addresses, and allow a listed `host:port` or range only for its namespaces. The rules are functions over the setting value (`CheckProviderNetworks`, `CheckProviderDial`, `ProviderNetworksWiden`): a new exported type in `pkg/egress` must be reachable from the SDK entry, and no SDK caller needs one. Check: `go test ./pkg/egress/ -run 'TestCheckProviderNetworks|TestCheckProviderDial|TestProviderNetworksWiden' -count=1` passes, and the tests do not build on main.
  - [x] `internal/egress/egresshttp/provider_test.go`: the dial guard alone (`TestProviderControl`), the client with a URL check and a dial guard that each refuse alone (`TestProviderClientRefusals`), no redirect and no client for a bad value (`TestProviderClientRefusesARedirectAndABadNamespace`).
  - [ ] Verify a provider call with its namespace policy and its error mapping. No provider adapter on main calls the network, so this waits for the first HTTP adapter.
- [x] 1.4 Add registry tests in pkg/profile/provider/registry_test.go for Register and Lookup, with a duplicate pair and an unknown pair. Check: `go test ./pkg/profile/... -run TestProviderRegistry -count=1` fails on main
  - [x] Rotators in the registry: `TestNewRegistryRotators` (two rotators with one name answer `profile.ErrConflict`; a provider and a rotator with one name are allowed), `TestRegistryRotatorSpec`, `TestRegistryRotateRefusesBeforeTheCall`, `TestRegistryRotateChecksTheRotator`, `TestRegistryRotateDeadline` and `TestRegistryRefusesAnUnknownRotator` in `pkg/profile/provider/rotator_test.go`.
- [ ] 1.5 Add validHost, Fetcher and Checkout hostile tests in NEW file internal/source/hostile_test.go (Checkout is at internal/source/source.go:263). Check: `go test ./internal/source/... -run TestFetcherPinAndCheckout -count=1` fails on main. Moved to #1079.

## 2. Wiring

- [ ] 2.1 The ports, Spec and the registry.
  - [x] `Provider`, `TokenSource`, `Spec`, the sentinels and `NewRegistry` with the refusal of a duplicate kind and name are on main (`pkg/profile/provider/provider.go`, `pkg/profile/provider/registry.go`).
  - [x] Add the `Rotator` port, `RotatorSpec` with its targets, server-made outputs and slots, `CheckRotatorSpec`, `CheckRotateRequest`, `CheckRetireRequest` and `CheckRotation` in `pkg/profile/provider/rotator.go`. `NewRegistry` takes `provider.Adapters` and refuses two rotators with one name. `Registry.Rotate` and `Registry.Retire` in `pkg/profile/provider/rotator_run.go` check each request before the call and each result after it, stop at `MaxTimeout` and clean each message. Check: `go test -race ./pkg/profile/provider/... -count=1` passes.
  - [x] Depguard: main holds all of `pkg/profile` to the domain rules with the glob `**/pkg/profile/**`, and the adapters live in `internal/profileproviders`, not in `pkg/profile/adapter`. So no glob changes.
- [x] 2.2 Add the two settings through `internal/cli/settings.go`, declared by `internal/egress/providernet` with a database layer, a check, and a security flag for a change that opens a destination for a namespace or trusts a new CA. A value that does not parse stops the start (`checkProviderSettings` in `cmd/opendustpan/main.go`) and fails closed at each read (`providernet.ReadConfig`). A refused change writes a failure audit entry, as for every setting. The fresh step of a weaker change applies only while `freshAuthEnabled` is on (ADR 385 decision 2). Check: `go test ./internal/egress/providernet/ ./internal/cli/ ./cmd/opendustpan/ -count=1` passes, and the e2e steps of task 4.2 pass.
- [ ] 2.3 Wire the egresshttp client into the provider calls.
  - [x] Add `egresshttp.ProviderClient` and `egresshttp.ProviderControl` in `internal/egress/egresshttp/provider.go`: https only, no redirect, no proxy from the environment, the provider networks of the namespace on each resolved address, and the extra CAs with the system roots. Check: `go test -race ./internal/egress/... -count=1` passes.
  - [ ] Give the client to each adapter that calls the network, with a 1 MiB read limit and at most 16 calls at the same time to one host. No adapter on main calls the network, so this waits for the first HTTP adapter.
  - [ ] Route the source Fetcher through the dial guard in internal/source/source.go. Moved to #1079.

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [x] 4.1 The configuration reference of profileProviderNetworks and profileCACertificates comes from the declarations in `internal/cli/settings.go` (`docs/reference/configuration.md`, made with `go test ./internal/cli/ -run TestConfigurationReference -update`). The provider and rotator ports and their suites are in `docs/reference/sdk.md`. Check: `make docs-lint` passes.
- [x] 4.2 Run an e2e step that starts the real server, then calls `GET /api/dustpan/v1/settings` with an administrator access token and checks both settings. Check: `go test -tags e2e ./e2e/ -run '^TestSettings$'` passes with `settingsProviderNetworks` (defaults, four refusals, a change and a clear) and the wider list in `settingsFreshStep` (403 `mfa.fresh-step-required` while the fresh step is on).
- [ ] 4.3 Run make check with zero findings. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
