## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the implementer's notes (the pull request body) before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 Write a test for the API field of a state version in the NEW file internal/api/tfe/state_version_client_encrypted_test.go. Check: go test ./internal/api/tfe/... -run StateVersionClientEncrypted fails on main
- [ ] 1.2 Write the e2e step with the real OpenTofu CLI in the NEW file e2e/state_client_encrypted_test.go. It uses the helper OpenTofu (e2e/tool.go:110). It reads the current version and GET /api/v2/state-versions with the access token of a principal that holds the read action. Check: make e2e runs the step in CI (the agent does not run it).

## 2. Implementation

- [x] 2.1 Add the field `client-encrypted` to each state version document of internal/api/tfe (`stateVersionDocument`, which serves the current version, one version, the list `GET /api/v2/state-versions`, the state at a time, the restore and the create answer). The handler calls `Service.ClientEncryptedOf` (pkg/workspace/state_encrypted.go:31) with the version it already read, and fails the read on an error of the service. Check: go test ./internal/api/tfe/... -run StateVersionClientEncrypted passes, and make generate gives no diff.

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: `internal/api/apidesc/openapi.json` describes only the paths under `/api/dustpan/v1` (docs/reference/api-description.md:7-10), and `client-encrypted` is a field of the TFE-compatible API under `/api/v2`. No generated file changes: `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description` and `make clients-generate` give no diff.

## 4. Definition of done

- [x] 4.1 Wire the field in the route, with the existing read action. Update the docs page of the API. Check that the page runs as written. Check: the route tests pass and make docs-lint passes.
- [ ] 4.2 Run all checks. Check: make check reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
