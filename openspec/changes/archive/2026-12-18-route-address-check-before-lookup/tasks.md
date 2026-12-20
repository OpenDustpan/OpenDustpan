## 1. Tests

- [x] 1.1 SECURITY. Add the hostile table `TestEnforceChecksTheAddressBeforeTheLookup` in `internal/api/route/address_test.go`: a refused address for a known and an unknown object, an authorizer error, a policy refusal, another namespace, an invalid name and a path with no namespace. Check: it fails on main.
- [x] 1.2 Add `TestAddressRefusalHidesWhatExists` in `internal/api/profile/address_order_test.go`: a known profile, an unknown profile and an unknown namespace get the same 403. Check: `go test ./internal/api/profile/`.

## 2. Code

- [x] 2.1 Add the address check to `route.Enforce` in `internal/api/route/enforce.go` and `internal/api/route/authorize.go`. Check: 1.1 passes, and the mutations listed in the pull request make it fail.
- [x] 2.2 Update the check order of the object context adapter test, and name the shared check in the comment of its own address check. Check: `go test ./internal/api/objectcontext/`.

## 3. Checks

- [x] 3.1 Run the checks of the pull request and paste their output in the pull request body.
