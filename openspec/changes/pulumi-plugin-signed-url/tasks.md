## 0. Confirm against the code first

- [ ] 0.1 Read each fact of the proposal "Evidence" and of the design "Context" at its file and function on the current main and at the pinned Pulumi CLI versions of `e2e/tool.go`. Record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Signer and key store (`pkg/registry`)

- [ ] 1.1 Add failing tests in NEW file `pkg/registry/pluginurl_test.go` for `NewPluginURLSigner`, `Sign` and `Verify`: a round trip for each platform of one version; refusal of another version, another plugin, another namespace ID, an expiry at now, now minus 1 and now plus 361 seconds, an unknown key ID, a previous key after `verifiesUntil`, and a moved byte between two fields with equal total length. Check: TestPluginURL_RoundTrip and TestPluginURL_ScopeAndExpiry fail on main, pass after fix.
- [ ] 1.2 Guard: the token and file allowlist of `Verify` (design, signer table, boundary row). Removal test: TestPluginURL_TokenAllowlist sends 513 bytes, `=` padding, `v2.`, three dots, an empty MAC, `%00` and a file name with `/` and fails when the allowlist is removed. The signer writes no audit entry; its denial entry test is task 3.4. Check: TestPluginURL_TokenAllowlist passes and fails with the guard removed.
- [ ] 1.3 Guard: `NewPluginURLSigner` refuses a key under 32 bytes, an empty key ID and no current key. Removal test: TestNewPluginURLSigner_RefusesWeakKey. Check: the test fails when the length check is removed.
- [ ] 1.4 Add `PluginURLKeyStore` in `pkg/registry/ports.go` and its conformance cases in `pkg/registry/registrytest` (first create wins a race; stale `expectCurrent` gives `ErrConflict`; zero `verifiesUntil` leaves one row; delete removes only expired previous keys). Implement it in `internal/store/sqlite` and `internal/store/postgres`, with the table `registry_url_keys` in the baseline schema of each dialect (`internal/store/schema/`). Check: `go test -race -timeout 60m ./internal/store/...` passes the new cases; `sqlc diff` is clean.
- [ ] 1.5 Add the forbidigo rule in `.golangci.yml` that refuses `fmt.Sprint*` and `slog.Any` with a `*registry.PluginURLSigner` value. Check: a test file in the pull request that logs the signer fails `golangci-lint run`; the pull request body shows the finding, and the file is then removed.

## 2. Registry service (`internal/registry/service`)

- [ ] 2.1 Add failing tests in NEW file `internal/registry/service/plugin_package_test.go` for `ResolvePluginPackage`: exact published, `latest`, exact retracted, exact revoked (404), deprecated as published, unknown plugin, unknown version. Check: TestResolvePluginPackage_LifeCycle fails on main, passes after fix.
- [ ] 2.2 Guard: the field check of `PluginPackageRequest` in the service (defense in depth; the handler checks too). Removal test: TestResolvePluginPackage_HostileFields calls the service direct with each value of the handler table and expects `ErrInvalid` and no store read. Denial entry test: TestResolvePluginPackage_HostileFieldsAudited reads the installation-scope denied entry. Check: both fail when the guard is removed.
- [ ] 2.3 Guard: `registry:read` on `namespace/<ID>` at issue. Removal test: TestResolvePluginPackage_Authorizes (a caller with no grant gets `ErrNotFound`, and the test fails when the authorizer call is removed). Denial entry test: TestResolvePluginPackage_DeniedAudited reads a denied entry through the denial limiter. Check: both pass, and the removal test fails with the guard removed.
- [ ] 2.4 The allowed answer writes `registry.plugin-url-issued` with the principal, the grant IDs from `access.Authorizer.Explain` (or the administrator flag), the namespace ID, the plugin, the version, the issuance ID and the expiry, and never the token. Check: TestResolvePluginPackage_IssueAudited.
- [ ] 2.5 `ListPluginPackages` with the rules of design decision 3. Check: TestListPluginPackages_ReadableOnly (two readable namespaces, one unreadable, the 499 bound, the continuation token).
- [ ] 2.6 Guard: the issuer is authorized again at download. Removal test: TestStreamSignedPluginArchive_IssuerReauthorized revokes the grant between issue and download and fails when the check is removed. Denial entry test: TestStreamSignedPluginArchive_ReauthDeniedAudited. Check: both pass.
- [ ] 2.7 Guard: the revoked check at download. Removal test: TestStreamSignedPluginArchive_RevokedRefused (409 `registry.version-revoked`, no byte). Denial entry test: TestStreamSignedPluginArchive_RevokedAudited. Check: both pass; the removal test fails with the guard removed. Blocked until `artifact-registry-lifecycle-cli` lands; write the issue number here if it moves.
- [ ] 2.8 Guard: the namespace state check at download (`disabled`, `deleted`). Removal test: TestStreamSignedPluginArchive_NamespaceState. Denial entry test: TestStreamSignedPluginArchive_NamespaceStateAudited. Check: both pass.
- [ ] 2.9 The download audit entry names the issuer, the grants from `Explain` at download, the issuance ID and the platform; the existing SHA-256 check and spool bound run on the signed path. Check: TestStreamSignedPluginArchive_AuditAndIntegrity (valid download, corrupt blob, busy spools).
- [ ] 2.10 `RotatePluginURLKey` and the housekeeping sweep that deletes an expired previous key, with an audit entry for each rotation and each delete. Guard: `server:manage-settings` at the service. Removal test: TestRotatePluginURLKey_Authorizes. Denial entry test: TestRotatePluginURLKey_DeniedAudited. Check: TestRotatePluginURLKey_KeepsInFlight and TestRotatePluginURLKey_EndIssuedURLs pass, and the guard tests pass.
- [ ] 2.11 Guard: no key-encryption key gives `secret.ErrKeyNotConfigured` and no URL. Removal test: TestResolvePluginPackage_NoKeyEncryptionKey. Denial entry test: TestResolvePluginPackage_NoKeyEncryptionKeyAudited. Check: both pass.

## 3. HTTP adapters

- [ ] 3.1 Add the two discovery routes in `internal/api/pulumi/routes.go` with their handlers in NEW file `internal/api/pulumi/registry.go`. Check: TestRegistryPackage_Answer compares the JSON with the Contract of the design, field by field.
- [ ] 3.2 Guard: the allowlists of design decision 2 in the discovery handler. Removal test: TestRegistryPackage_HostileInput (the handler table of the design) fails when the allowlist is removed, also with the service check in place. Denial entry test: TestRegistryPackage_HostileInputAudited reads the installation-scope denied entry that the service writes for the request that reaches it. Check: both pass.
- [ ] 3.3 Add the download route in `internal/api/registry/routes.go` with its handler in NEW file `internal/api/registry/plugin_signed.go`, registered as a signed route that reads no `Authorization` header. `route.Guard.Authenticate` does not change. Check: TestSignedPluginDownload_NoAuthHeaderNeeded and TestGuard_BasicSchemeStillRefused.
- [ ] 3.4 Guard: the token and file allowlist in the download handler (defense in depth; the signer checks too). Removal test: TestSignedPluginDownload_HostileToken runs with a signer that accepts everything and fails when the handler allowlist is removed. Denial entry test: TestSignedPluginDownload_BadSignatureAudited reads a denied entry that names no payload field. Check: both pass.
- [ ] 3.5 The answer headers of design decision 11 on the signed route and the `X-Dustpan-Archive-SHA256` header on the existing token route. Check: TestPluginDownload_Headers.
- [ ] 3.6 No token in logs: after a download and after each refusal, a test scans the log buffer, the audit entries, the metric labels and the error bodies for the token and the MAC. Check: TestSignedPluginDownload_NoSecretInLogs.
- [ ] 3.7 Add the key routes `GET /api/dustpan/v1/registry/plugin-url-keys` and `POST /api/dustpan/v1/registry/plugin-url-keys/rotate`, and the effective values in `GET /api/dustpan/v1/settings`. Regenerate the API description and the clients with `make generate` and `make clients-generate`. Check: TestPluginURLKeys_Routes; `make clients-check` passes.
- [ ] 3.8 Wire the signer, the key store and the routes in `pkg/dustpan/registry.go`, so that each instance of one installation reads the same key. Check: TestServer_PluginURLAcrossInstances in `internal/servertest` (two servers on one database).

## 4. OpenDustpan CLI (`internal/cli`)

- [ ] 4.1 Add `opendustpan registry plugin install` in NEW file `internal/cli/registry_plugin.go`, with the rules of design decision 14. Check: TestRegistryPluginInstall_Success runs a fake server and a fake `pulumi` binary and reads the arguments that the fake received.
- [ ] 4.2 Guard: the argument allowlists before a request. Removal test: TestRegistryPluginInstall_HostileArgs (the fake server records no request; fails when the allowlist is removed). No denial entry: the CLI refuses before it sends a request, so the server writes none. Check: the test passes and fails with the guard removed.
- [ ] 4.3 Guard: the SHA-256 check before the Pulumi CLI runs. Removal test: TestRegistryPluginInstall_ChecksumMismatch (wrong header, missing header; the fake `pulumi` is not run). Check: the test fails when the check is removed.
- [ ] 4.4 Guard: no token variable in the environment of the Pulumi CLI, and the size bound. Removal tests: TestRegistryPluginInstall_CleanEnvironment and TestRegistryPluginInstall_SizeBound. Check: each fails when its guard is removed.

## 5. Docs and glossary

- [ ] 5.1 Change `docs/registry/pulumi-plugins.md`: replace the section "The Pulumi CLI" with three ways (the plain CLI, curl, `opendustpan registry plugin install`), the `<namespace>/<name>` form, the built-in names, `--server`, `PULUMI_DISABLE_REGISTRY_RESOLVE`, `pulumi up` on a fresh runner, the validity of a URL, what the CLI prints, and each status of the download route. Change `docs/guides/private-registry.md` to link the page. Check: `make docs-lint` passes; the e2e steps of task 6 run each command of the page.
- [ ] 5.2 Add a page section for the key routes in the docs of the settings API (`docs/reference/`). Check: `make docs-lint`.
- [ ] 5.3 Add the terms **Signed plugin URL** and **Plugin URL signing key** to `GLOSSARY.md`, each with its _Avoid_ line. Check: `make docs-lint` passes and both terms are in `GLOSSARY.md`.

## 6. E2e with the real Pulumi CLI

- [ ] 6.1 E2e step: `pulumi login` against the test server over TLS, then `pulumi plugin install resource acme/payments 1.0.0` on each pinned Pulumi CLI version of `e2e/tool.go`. Check: the plugin is in `PULUMI_HOME/plugins`, and the request log of the test server shows the registry call with a token and the download with none.
- [ ] 6.2 E2e step: the three-part form and the bare form with one readable namespace; the bare form with two readable namespaces gives the ambiguity error of the CLI. Check: the e2e test asserts the output.
- [ ] 6.3 E2e step: fallback A (the curl commands of the docs page, run as written) and fallback B (`opendustpan registry plugin install acme/payments 1.0.0`). Check: the plugin is installed in each case.
- [ ] 6.4 E2e step: `pulumi up` of a project whose SDK names the plugin, after `pulumi plugin install`, downloads nothing; the same project with a `packages` entry in `Pulumi.yaml` and no installed plugin records whether the language host calls the registry route. Write the result on the docs page. Check: the e2e test asserts the request log.
- [ ] 6.5 E2e step: a revoke after the issue gives 409 at download; an expired URL gives 403; a rotation with `"endIssuedURLs": true` gives 403. Check: the e2e test asserts each status.

## 7. Done

- [ ] 7.1 Usability check: a person in the developer persona completes the user path from the docs page alone, and each error of the proposal table names its command. Record where the path still costs time in the pull request body. Check: the record is in the pull request body.
- [ ] 7.2 `make check` with zero findings. Check: the output is in the pull request body.
