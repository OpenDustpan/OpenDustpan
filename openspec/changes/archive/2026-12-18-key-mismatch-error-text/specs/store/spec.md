## ADDED Requirements

### Requirement: A key mismatch error names the fix

The server SHALL refuse to start when the database holds keys that another key-encryption key wrapped. The error SHALL name `DUSTPAN_KEY_ENCRYPTION_KEY` and `DUSTPAN_KEY_ENCRYPTION_KEY_FILE`, and SHALL hold no internal reference.

#### Scenario: Another key wrapped the database
- **WHEN** the server starts with a key that did not wrap the keys of the database
- **THEN** the start fails and the error names the variables that set the key
