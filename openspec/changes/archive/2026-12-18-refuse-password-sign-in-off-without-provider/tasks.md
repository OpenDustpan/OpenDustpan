## 1. Refuse the lock-out

- [x] 1.1 Add the code `local-user.no-sign-in-path` to the catalog and regenerate the API description and the client. Test: `go test ./internal/errcode/... ./pkg/dustpan -run TestAPIDescriptionGolden`.
- [x] 1.2 Refuse a change of `signIn.localPassword.enabled` to `"false"` when the installation has no identity provider, and write the audit entry. Test: `go test ./internal/api/server/ -run PasswordSignInOff`.
- [x] 1.3 Test the provider check with each shape of the sign-in state. Test: `go test ./internal/api/server/ -run HasIdentityProvider`.

## 2. Document

- [x] 2.1 Describe the refusal in the settings guide and the local users guide.
