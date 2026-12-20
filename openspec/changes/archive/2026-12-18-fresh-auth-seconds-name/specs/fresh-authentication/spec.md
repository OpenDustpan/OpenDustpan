## ADDED Requirements

### Requirement: The session policy names the window freshAuthSeconds

The session policy API SHALL show and change the one fresh-authentication window with the field `freshAuthSeconds`, and SHALL show with `freshAuthDefault` whether the server default applies. The audit entry of a change SHALL use the change key `freshAuthSeconds`. The API SHALL refuse the field `tokenFreshnessSeconds` as an unknown field.

#### Scenario: Default window
- **WHEN** no administrator set the window
- **THEN** `GET /api/server/session-policy` answers `freshAuthSeconds` 900 and `freshAuthDefault` true

#### Scenario: Change of the window
- **WHEN** an administrator sends `PATCH /api/server/session-policy` with `{"freshAuthSeconds":0}`
- **THEN** the answer has `freshAuthSeconds` 0 and `freshAuthDefault` false, and the audit entry has one change of `freshAuthSeconds` to 0

#### Scenario: Old field name
- **WHEN** a request sends `PATCH /api/server/session-policy` with `{"tokenFreshnessSeconds":60}`
- **THEN** the answer is 400 and the policy does not change
