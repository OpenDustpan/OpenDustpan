# security-model-guide Specification

## Purpose
The security model guide tells an operator how the server protects access, and how to set up and keep the accounts that recover access.

## Requirements

### Requirement: guide-break-glass

Where the guide covers break-glass accounts, the documentation SHALL state the setup rule, the guard and the upgrade path.

#### Scenario: Operator reads the break-glass section
- **WHEN** an operator opens `docs/guides/break-glass-accounts.md`
- **THEN** the page states the two-account setup, the guard and the upgrade path, with glossary terms and no internal reference
