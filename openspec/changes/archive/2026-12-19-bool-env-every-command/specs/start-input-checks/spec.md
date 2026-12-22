## ADDED Requirements

### Requirement: Every command refuses a bad bool variable

Each command of the binary SHALL refuse a bool environment variable that its settings declare when the variable holds a value that is not a bool. The command SHALL stop before it sends a request or opens a store. The error SHALL wrap `cli.ErrBadBool` and name the variable, and SHALL NOT hold the value.

#### Scenario: Client command
- **WHEN** `DUSTPAN_ALLOW_TLS12` is `maybe` and an operator runs `opendustpan backup --server <url>`
- **THEN** the command fails with an error that names `DUSTPAN_ALLOW_TLS12`, and it sends no request

#### Scenario: Host command
- **WHEN** `DUSTPAN_DISABLE_HOST_RECOVERY` is `maybe` and an operator runs `opendustpan host create-temp-admin`
- **THEN** the command fails with an error that names the variable and not the value, and it opens no store
