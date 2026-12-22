## 1. Failing tests first

- [x] 1.1 The service gives one warning in the scope of the namespace. Check: `go test -run TestServiceTokenWarning ./internal/tokenwarnsvc`.
- [x] 1.2 Each state that gives no warning, and each failure. Check: the same command.
- [x] 1.3 Who can read the type. Check: `go test -run TestScopeActions ./pkg/notify`.

## 2. Build

- [x] 2.1 The type `service-token.expiry-warning` and its actions in `pkg/notify`.
- [x] 2.2 The service principals in `internal/tokenwarnsvc`, wired in `pkg/dustpan/tokenwarnings.go`.

## 3. A user can reach it

- [x] 3.1 E2e step with a receiver that checks the signature, on both stores: `e2e/service_token_notice_test.go`.
- [x] 3.2 Docs: `docs/guides/notification-destinations.md`, `docs/guides/access-tokens.md` and `docs/reference/notification-destinations-api.md`.
