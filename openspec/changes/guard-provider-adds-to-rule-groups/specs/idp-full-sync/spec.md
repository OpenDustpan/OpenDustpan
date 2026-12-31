## ADDED Requirements

### Requirement: Full sync counts as policy trust and its end fails closed

While full sync is on, the server SHALL count it as the trust of every provider-managed group for the policy-save rule, the mapping write rule, the provider-add rule and the policy decision rule. A policy save, a mapping write, a provider add and a policy decision SHALL succeed under full sync when the other existing rules allow them. When full sync goes off, each provider-managed group without its own trust SHALL follow the trust-loss rules: no new provider add, a review flag on existing provider memberships and fail-closed affected policy decisions. These rules SHALL NOT change the existing full-sync safeguards: only a site administrator changes full sync, the change needs a fresh authentication while the setting is on, the change writes an audit entry, only the database sets the value, a closed group still refuses an add, each removal is final, the last-site-administrator refusal stays and a break-glass account never changes.

#### Scenario: Full sync on
- **WHEN** full sync is on and a policy names a provider-managed group without its own trust
- **THEN** the policy save, the mapping write, the provider add and the policy decision pass this policy check

#### Scenario: Full sync off
- **WHEN** a site administrator turns full sync off while a policy names a provider-managed group without its own trust
- **THEN** the next provider add is refused, the existing provider memberships are flagged for review and the affected policy decisions fail closed

#### Scenario: Closed group with full sync
- **WHEN** full sync is on, a policy names the group, and the group is closed with the switch
- **THEN** the server still refuses the add with the existing closed-switch reason

#### Scenario: Fresh step required
- **WHEN** the fresh authentication setting is on and a site administrator changes full sync with a stale sign-in
- **THEN** the server answers 403 with the code `mfa.fresh-step-required` and the setting does not change

#### Scenario: Break-glass account
- **WHEN** full sync is on and the identity provider removes a member of a group who is a break-glass account
- **THEN** the break-glass membership stays

#### Scenario: Final removal under full sync
- **WHEN** full sync is on and the identity provider removes a member from a protected policy-named group
- **THEN** the membership ends at once under the existing full-sync rule
