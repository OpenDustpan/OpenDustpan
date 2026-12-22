## 1. Rename

- [x] 1.1 Rename the wire fields to `freshAuthSeconds` and `freshAuthDefault`, and the audit change key. Check: `TestSessionPolicyFreshAuth` and `TestSessionPolicyRefusesBadChanges` (the old field answers 400) in `internal/api/server`.
- [x] 1.2 Rename the Go names of `pkg/session` and their callers, and regenerate the SDK surface. Check: `go build ./...` and `go run ./cmd/sdksurface` with no difference.
- [x] 1.3 Update `docs/guides/console-sign-in.md` and the other pages that name the window. Check: `make docs-lint`.
- [x] 1.4 The e2e step of the session policy reads `freshAuthSeconds` and `freshAuthDefault`, and the old field answers 400. Check: `TestSessionPolicy` in `e2e` (Confirmed by: CI).
