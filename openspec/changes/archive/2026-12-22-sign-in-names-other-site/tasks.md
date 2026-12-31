## 1. Name the cause

- [x] 1.1 Return `ErrSignInOtherSite` or `ErrSignInMediaType` from `SignInFromBody` and `SignInFromOrigin`. Check: `go test ./internal/sessionauth/ -run SignIn`. It sends hostile headers straight to this layer, and fails when a check goes away.
- [x] 1.2 Add the code `sign-in.other-site` to the catalog. Check: `go test ./internal/errcode/`.
- [x] 1.3 Answer the cause on the five sign-in routes, and name the public URL in the denied audit entry. Check: `go test ./internal/api/server/ -run 'AnotherSite'`. It fails when a route loses the check, and it reads the denied audit entry.
- [x] 1.4 Write one log line each minute with the route and the public URL. Check: `go test ./internal/api/server/ -run 'OtherSiteLog|PublicOrigin'`.
- [x] 1.5 Drive the answer in `TestLocalPasswordSignIn` of the e2e suite. Check: `go vet -tags e2e ./e2e/` and the e2e run of CI.

## 2. Document

- [x] 2.1 Describe the two answers in the guides of the local users, the LDAP sign-in and the dev server, and in the passkeys API reference. Check: `make docs-lint`.
