## ADDED Requirements

### Requirement: A stored policy that names an untrusted provider-managed group fails closed

When a stored approval rule, approval default, gate or access limit names a provider-managed group that is not trusted and full sync is off, the server SHALL fail closed each policy decision that the object affects. A provider-managed group has the source `local`, and a group mapping names it or a current membership has the source `claim`, `ldap` or `scim`. An approval rule or an approval default SHALL accept no approval from the group, and the requirement cannot be met. A gate SHALL refuse the change that it would otherwise allow or deny. An access limit SHALL forbid the action. The server SHALL NOT delete, rewrite, skip or weaken the stored object. A deny gate and an access limit SHALL stay deny rules. The decision record SHALL name the group, the policy and the missing trust. The server SHALL fail closed when it cannot read the group state. A directory-managed group with a source other than `local` is not affected by this requirement.

#### Scenario: Stored approval rule names an untrusted provider-managed group
- **WHEN** a stored approval rule names a local provider-managed group that is not trusted and a person of the group approves a change
- **THEN** the server does not count the approval and refuses the approval requirement

#### Scenario: Stored rule from a legacy state
- **WHEN** a stored rule from before this change or from a restored backup names a provider-managed group that is not trusted
- **THEN** the stored rule stays unchanged and its decision fails closed until the group is trusted or the rule changes

#### Scenario: Deny gate stays
- **WHEN** a stored deny gate names an untrusted provider-managed group
- **THEN** the gate refuses the change, the gate stays stored and the decision record names the group and the missing trust

#### Scenario: Access limit stays
- **WHEN** a stored access limit names an untrusted provider-managed group
- **THEN** the limit forbids the action, the limit stays stored and the decision record names the group and the missing trust

#### Scenario: Directory-managed group
- **WHEN** a stored policy names a directory-managed group with a source other than `local`
- **THEN** the policy decision evaluates under the existing rules and does not fail closed for the policy trust rule

#### Scenario: Trust returns
- **WHEN** a site administrator trusts the group or a person changes the stored object to name no untrusted provider-managed group
- **THEN** the affected policy decisions evaluate normally

#### Scenario: State cannot be read during a decision
- **WHEN** the server cannot read the trust or the provider state of a group that a policy names during a decision
- **THEN** the decision fails closed and the server stores no policy change
