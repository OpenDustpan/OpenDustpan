## REMOVED Requirements

### Requirement: Groups are read and not applied

**Reason**: main applies the groups of an LDAP sign-in.
**Migration**: none; no tag shipped the rule.

## ADDED Requirements

### Requirement: Groups are applied with the source ldap

The server SHALL read the groups of a person and SHALL apply them through the one membership function with the membership source `ldap` and the provider ID, under the closed-group, protected-group and cover rules.

#### Scenario: Groups on
- **WHEN** `--ldap-groups` is `search` and a mapping of the source `ldap` names a group of the person
- **THEN** the sign-in succeeds and the person joins the mapped group with the source `ldap`
