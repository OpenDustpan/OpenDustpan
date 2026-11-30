## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add failing publish test in NEW file internal/registry/service/plugin_publish_test.go for plugin archive set, registry-safe name, and upload checks. Check: TestPluginPublish_ChecksSignatureAndName fails on main, passes after fix.
- [ ] 1.2 Add failing download test in NEW file internal/registry/service/plugin_download_test.go for valid name, version, OS, and arch on the new plugin route. Check: TestPluginDownload_StreamsStoredArchive fails on main, passes after fix.
- [ ] 1.3 Add failing test in NEW file internal/registry/service/plugin_verdict_test.go that a bad signature or bad checksum version returns 403 with no bytes. Check: TestPluginDownload_BadVerdictRefused fails on main, passes after fix.
- [ ] 1.4 Add failing tests in NEW file internal/registry/service/plugin_auth_test.go for 401 on missing token and 404 on no read access or cross-namespace URL. Check: TestPluginDownload_AuthAndIsolation fails on main, passes after fix.
- [ ] 1.5 Add failing tests in NEW file internal/registry/service/plugin_stream_test.go for stream SHA-256 mismatch, mid-stream blob failure, and audit entries on success and refusal. Check: TestPluginDownload_StreamIntegrityAndAudit fails on main, passes after fix.

## 2. Build

- [ ] 2.1 Wire the registry release to the new plugin download route with registry read actions and audit entries. Add the route as a read route with the registry read action in `internal/api/registry/routes.go`, with a new path constant next to the others; add its operation label in `internal/api/registry/operations.go`; write its handler in the NEW file `internal/api/registry/plugin.go`. Check: GET on the new plugin download route with a personal access token streams bytes; bad version gives 403 that names the artifact.
- [ ] 2.2 Add e2e step in NEW file e2e/pulumi_plugin_test.go against the real Pulumi CLI on SQLite and PostgreSQL. It publishes through PUT /api/dustpan/v1/namespaces/{}/registry/providers/{}/versions/{} (existing route, unchanged: `versionPath` in `internal/api/registry/routes.go`) and installs through the new plugin download route (route in `internal/api/registry/routes.go`, handler in the NEW file `internal/api/registry/plugin.go`), both with a personal access token. Check: `go test -tags e2e -count=1 -run '^TestPulumiPlugin' ./e2e` over TLS against the new plugin download route with a personal access token passes on both dialects.
- [ ] 2.3 Write docs page in NEW file docs/registry/pulumi-plugins.md for publish and install of a private Pulumi plugin. Check: `make docs-lint` passes; the NEW test e2e/pulumi_plugin_test.go (task 2.2) runs each command of the docs page against the e2e test server.

## 3. Side effects (computed from main)

- [ ] 3.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 4. Definition of done

- [ ] 4.1 Run wiring check, route authorization check, docs page, usability walk, and full check set. The routes are the new plugin download route (route in `internal/api/registry/routes.go`, handler in the NEW file `internal/api/registry/plugin.go`) and the existing route PUT /api/dustpan/v1/namespaces/{}/registry/providers/{}/versions/{}; the credential kind is a personal access token. Check: Route test shows registry read actions on the new plugin download route (personal access token); the e2e step above passes; docs test passes; `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
