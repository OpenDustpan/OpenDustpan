## 1. Test

- [x] 1.1 `ldaptest.StartOn` and `CertificatePEM` (`internal/ldaptest/ldaptest.go`).
- [x] 1.2 The LDAP flags and the password file of a binary backend (`e2e/ldap_binary.go`, `e2e/binary.go`, `e2e/signin.go`).
- [x] 1.3 `TestLDAPSignInBinary` (`e2e/ldap_binary_test.go`): start, environment check, good password, wrong password with the 401 text.

## 2. Check

- [x] 2.1 Lint of `./e2e` with the e2e build tags and of `./internal/ldaptest`.
- [x] 2.2 A local run reached the directory dial through the binary flags and the password file; the run in CI uses the private address of the runner.
