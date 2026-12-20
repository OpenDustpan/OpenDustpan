## ADDED Requirements

### Requirement: View of the namespace list

The server SHALL show the namespace list with the view `/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist`. The view SHALL add no rule.

#### Scenario: Same change, two paths
- **WHEN** a person sets the key through the view and another person sets it through the namespace settings
- **THEN** both changes give the same revision, `ETag` and audit entry

#### Scenario: Token caller
- **WHEN** a request to the view carries an access token and widens the list while the fresh step is on
- **THEN** the server answers 403 with error code mfa.fresh-step-required, as the namespace settings route does

#### Scenario: Key outside the view
- **WHEN** a change through the view names a setting whose key does not start with `ipAllowlist.`
- **THEN** the server answers 400 with error code settings.key-unknown and changes nothing

### Requirement: Actions of the namespace list

The settings actions and the action `namespace:manage-ip-allowlist` SHALL govern a read and a change of the namespace list.

#### Scenario: Action of the list
- **WHEN** a caller has `namespace:read-settings` but not `namespace:manage-ip-allowlist`
- **THEN** the server answers 403 for the read of the list
