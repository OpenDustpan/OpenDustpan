## 1. Tests first

- [x] 1.1 SECURITY. Add the hostile tables of the service and the handler (design, "Layers"). Check: `go test ./pkg/session ./internal/api/server`
- [x] 1.2 SECURITY. Prove that a second callback fails for OpenID Connect and for plain OAuth 2.0. Check: `go test ./internal/api/server -run WorksOnce`

## 2. Implementation

- [x] 2.1 Seal the request at the start and open it at the callback, in internal/api/server/signin.go, pkg/session/service.go and pkg/dustpan/signin.go.
- [x] 2.2 Remove the table, the store methods, and the backup and dev-data code. The schedule `signin-prune` prunes the used sign-in responses. Check: both store suites pass and `sqlc diff` is clean.

## 3. Definition of done

- [x] 3.1 Add an e2e step for a second callback, and update docs/guides/console-sign-in.md.
- [x] 3.2 Run the full check. Check: `make check` with zero findings. Confirmed by: CI
