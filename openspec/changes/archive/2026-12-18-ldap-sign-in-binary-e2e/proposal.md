---
version: 1
---

Issue: #2996.

## Why

**Persona: operator.** The operator starts the server binary with the LDAP flags and the password of the service account in a file. No test drives that path through a real process: the LDAP e2e steps run against the in-process server only, because the binary refuses a directory on the loopback, as a server in production does. The cmd tests cover the flags and the clear of the password variable, but not a real process.

## What Changes

- `ldaptest.StartOn` starts the test directory on one address that is not the loopback, with a certificate that names it. `CertificatePEM` gives the CA file of a server process.
- The e2e harness can give the server binary the LDAP provider `tls-ldap` of the flags: `--ldap-url`, `--ldap-ca-file`, `--ldap-allowed-ranges` with the one address of the directory, and `DUSTPAN_LDAP_BIND_PASSWORD_FILE`. `NewEnvWithLDAPBinary` always runs the binary.
- `TestLDAPSignInBinary` runs on each store: it starts the directory on a private address of the host (for example the network of the CI runner), checks that the start environment of the process does not hold the password, signs in with a good password, then with a wrong password, and checks the 401 text "The user name or the password is wrong.".

No server code changes.

Upgrade path: none.

## ADR check

- ADR 292 and the egress rules: the binary still refuses the loopback; the test allows one private address only.
- ADR 63 decision 4: the password comes from a `*_FILE` file.

## Open questions

none
