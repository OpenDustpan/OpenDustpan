## ADDED Requirements

### Requirement: Client command errors name the flag and the fix

A client command SHALL name the flag that is not valid and the valid values or the flag that fixes the error.

#### Scenario: A placement tool that is not valid
- **WHEN** an engineer runs `opendustpan placement add --tool tofu`
- **THEN** the error names `--tool` and the values pulumi and opentofu

#### Scenario: No backup target
- **WHEN** an engineer runs `opendustpan store check --target backup` on a server with no backup target
- **THEN** the error names `--backup-target`
