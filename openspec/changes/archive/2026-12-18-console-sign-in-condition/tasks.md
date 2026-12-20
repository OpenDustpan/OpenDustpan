## 1. Name the condition

- [x] 1.1 Add `internal/consolesignin` with the seven conditions and `On` and `Off`. Test: `go test ./internal/consolesignin/`.
- [x] 1.2 Compute the condition in `pkg/dustpan` and pass it to the local-user service and the HTTP handler. Test: `go test ./pkg/dustpan/ -run 'LocalUsersPolicy|ConsoleSignInOf'`.

## 2. Name the cause

- [x] 2.1 Show the cause as the source of the local-user policy, and refuse an unknown condition at start. Test: `go test ./internal/localusersvc/ -run 'PublicURL|ConsoleSignIn'`.
- [x] 2.2 Add one sentinel, error code, message and audit reason for each cause, and regenerate the API description and the SDK surface. Test: `go test ./internal/errcode/... ./pkg/localuser/ ./internal/api/server/ -run 'NoPublicURL|ConsoleSignInOff'`.

## 3. Show the effective value and the record

- [x] 3.1 Show `consoleSignIn` in the capabilities document for a signed-in caller, and refuse a handler whose condition does not match its sign-in. Test: `go test ./internal/api/server/ -run 'CheckConsoleSignIn|NewHandlerRefuses|CapabilitiesShowTheConsoleSignIn'`.
- [x] 3.2 Record the skipped fresh step and its cause in the audit entry of a settings change. Test: `go test ./internal/api/server/ -run SkippedFreshStep`.
- [x] 3.3 Add the e2e step of the capabilities document on a server with no public URL. Test: `go vet -tags e2e ./e2e/`.

## 4. Document

- [x] 4.1 Describe the conditions in the console sign-in guide, the local users guide, the settings guide, the quickstart and the catalog of code rules.
