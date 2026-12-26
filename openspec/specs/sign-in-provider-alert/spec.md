# sign-in-provider-alert Specification

## Purpose
This capability covers the records of a change to a stored sign-in provider: an
audit entry and a line in the server log, or no change at all. Providers that
the operator sets with flags or the configuration file are not part of it.

## Requirements

### Requirement: sign-in-provider-alert

When a stored sign-in provider is created, changed or deleted, the claim mapping included, the server SHALL write an audit entry and a WARN line with the injected logger, and SHALL refuse the change with 500 and no state change when the audit write fails.

#### Scenario: Alert on change
- **WHEN** a holder of server:manage-sign-in creates, changes or deletes a stored sign-in provider
- **THEN** the server writes one audit entry and one WARN line with the provider ID and no secret.

#### Scenario: Failed audit ends change
- **WHEN** the audit write of a provider change fails
- **THEN** the server answers 500, writes no WARN line and changes no provider.
