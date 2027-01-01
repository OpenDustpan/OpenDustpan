## REMOVED Requirements

### Requirement: No built-in role breaks a gate in error

**Reason**: Two built-in roles hold the two actions now, so that a site administrator can give them.
**Migration**: Grant `gate-breaker` or `installation-gate-breaker` in place of a custom role.

## ADDED Requirements

### Requirement: An administrator has no pass without a grant of it

Of the built-in roles, only `gate-breaker` SHALL hold `namespace:break-gate-error`, and only `installation-gate-breaker` SHALL hold `installation:break-gate-error`. A caller without `namespace:break-gate-error` on the namespace SHALL get 403.

#### Scenario: Site administrator with no other role
- **WHEN** a site administrator with no other role asks for a pass
- **THEN** the server answers 403 and names the missing action
