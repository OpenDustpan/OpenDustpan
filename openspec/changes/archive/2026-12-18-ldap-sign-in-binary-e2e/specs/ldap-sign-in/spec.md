## ADDED Requirements

### Requirement: The binary sign-in has an end-to-end test

The e2e suite SHALL sign a person in through the LDAP provider of the flags of the server binary, with the directory on a private address that `--ldap-allowed-ranges` allows and the password of the service account in the file of `DUSTPAN_LDAP_BIND_PASSWORD_FILE`.

#### Scenario: Good and wrong password
- **WHEN** the binary starts with the LDAP flags and a person signs in with a good password, then with a wrong password
- **THEN** the first sign-in starts a session, the second answers 401 with "The user name or the password is wrong.", and the start environment of the process holds no password
