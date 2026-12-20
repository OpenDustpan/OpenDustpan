## 1. Run the check on every sign-in route

- [x] 1.1 Add `SignInFromOrigin` to the session checker and let `SignInFromBody` call it. Test: `go test ./internal/sessionauth/ -run SignInFrom`.
- [x] 1.2 Run `SignInFromBody` on the dev sign-in and the end of the passkey sign-in, and `SignInFromOrigin` on the start, with an audit entry for each refusal. Test: `go test ./internal/api/server/ -run 'RefusesAnotherSite|DevCode|PasskeySignIn'`.
- [x] 1.3 Send `Content-Type: application/json` from the e2e client and the command test of the dev sign-in. Test: `go vet -tags e2e ./e2e/` and `go test ./cmd/opendustpan/ -run Dev`.

## 2. Document

- [x] 2.1 Describe the check in the dev server guide and the passkeys API reference.
